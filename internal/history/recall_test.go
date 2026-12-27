package history_test

import (
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
)

// What the page about now shows of the last day can be worked out again from the tables.
func TestDay(t *testing.T) {
	file := database(t)
	p, other := open(t, "example", file), open(t, "other", file)
	if past, err := p.Day(t.Context(), now); err != nil || !reflect.DeepEqual(past, status.Past{}) {
		t.Errorf("without tables: %+v, %v", past, err)
	}
	migrate(t, p)
	if past, err := p.Day(t.Context(), now); err != nil || !reflect.DeepEqual(past, status.Past{}) {
		t.Errorf("without a VM: %+v, %v", past, err)
	}

	at := func(minutes int) time.Time { return now.Add(time.Duration(minutes) * time.Minute) }
	vms := []history.VM{
		{Name: "example-old", Profile: "fleet", Machine: machine("google", "slow-8"), Slots: 2, Price: 3, Created: at(-26 * 60), Seen: at(-25 * 60)},
		{Name: "example-1", Profile: "fleet", Variant: "cheap", Machine: machine("google", "slow-8"), Slots: 2, Price: 0.5, JobTime: 1, Created: at(-120), Seen: at(-60)},
		{Name: "example-2", Profile: "fleet", Variant: "fast", Machine: machine("aws", "fast-8"), Slots: 4, Created: at(-90).Add(30 * time.Second), Seen: at(-30)},
	}
	job := status.Job{
		Name: "test", Workflow: "CI", Repository: "example/app", Profile: "fleet", Runner: "example-1-ab", URL: "https://github.com/example/app/actions/runs/1", Result: "failed",
		Ended: at(-70), Waited: 2 * time.Minute, Ran: 40 * time.Minute, Lost: true, Repeated: true,
		Trigger: status.Trigger{Event: "pull_request", Branch: "fix", PR: 12},
	}
	next := job // in the same slot, right after it
	next.Trigger = status.Trigger{}
	next.Name, next.Runner, next.Result, next.Lost, next.Repeated, next.Ended, next.Ran = "lint", "example-1-cd", "succeeded", false, false, at(-65), 5*time.Minute
	old := job
	old.Runner, old.Ended = "example-old-ab", at(-25*60)
	if err := p.Save(t.Context(), []status.Job{job, next, old}, vms); err != nil {
		t.Fatal(err)
	}

	past, err := p.Day(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	job.Cloud, next.Cloud = "google", "google"
	if len(past.Jobs) == 2 && past.Jobs[0].Runner != job.Runner {
		past.Jobs[0], past.Jobs[1] = past.Jobs[1], past.Jobs[0]
	}
	for i := range past.Jobs {
		past.Jobs[i].Ended = past.Jobs[i].Ended.UTC()
	}
	if want := []status.Job{job, next}; !reflect.DeepEqual(past.Jobs, want) {
		t.Errorf("jobs: %+v\nwant %+v", past.Jobs, want)
	}
	if want := []status.VMPrice{{VM: "example-1", USD: 0.5, Slots: 2}}; !reflect.DeepEqual(past.Prices, want) {
		t.Errorf("prices: %+v", past.Prices)
	}
	points := map[int]status.Point{}
	for _, one := range past.Points {
		points[int(one.Start.Sub(now)/time.Minute)] = one
	}
	if len(points) != 24*60-30 {
		t.Errorf("%d points", len(points))
	}
	for minute, want := range map[int][3]int{-1440: {0, 0, 0}, -121: {0, 0, 0}, -120: {1, 0, 0}, -112: {1, 1, 0}, -111: {1, 1, 0}, -110: {1, 0, 1}, -91: {1, 0, 1}, -90: {2, 0, 1}, -72: {2, 1, 1}, -70: {2, 0, 1}, -66: {2, 0, 1}, -65: {2, 0, 0}, -31: {1, 0, 0}} {
		if p := points[minute]; [3]int{p.VMs, p.Waiting, p.Running} != want {
			t.Errorf("at %d: %+v, want %v", minute, p, want)
		}
	}
	near(t, "hours at first", points[-1440].VMHours, 1)
	near(t, "hours in the middle", points[-91].VMHours, 0.5+0.5) // of the old one and of the first one
	near(t, "hours at the end", points[-31].VMHours, 1+59.5/60)
	shares := map[string]float64{}
	for _, s := range past.Shares {
		if s.Start.Equal(at(-90)) {
			shares[s.Profile+" "+s.Variant] = s.VMs
		}
	}
	if want := map[string]float64{"fleet cheap": 1, "fleet fast": 0.5}; !reflect.DeepEqual(shares, want) {
		t.Errorf("shares: %v", shares)
	}
	if past, err := other.Day(t.Context(), now); err != nil || !reflect.DeepEqual(past, status.Past{}) {
		t.Errorf("the other fleet has %+v, %v", past, err)
	}
}

func (m *memory) Day(ctx context.Context, _ time.Time) (status.Past, error) {
	if err := m.Migrate(ctx); err != nil {
		return status.Past{}, err
	}
	return status.Past{Jobs: []status.Job{{Name: "test"}}}, nil
}

// While the database is down, the fleet asks again, and says so once.
func TestRecall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &memory{down: true}
		var said strings.Builder
		var got []status.Past
		begin := time.Now()
		time.AfterFunc(time.Minute+time.Second, func() {
			m.Lock()
			defer m.Unlock()
			m.down = false
		})
		history.Recall(t.Context(), m, func(p status.Past) { got = append(got, p) }, slog.New(slog.NewTextHandler(&said, nil)))
		if len(got) != 1 || len(got[0].Jobs) != 1 || time.Since(begin) != 70*time.Second || strings.Count(said.String(), "level=WARN") != 1 {
			t.Errorf("after %s: %+v\n%s", time.Since(begin), got, said.String())
		}

		m.down = true
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		history.Recall(ctx, m, func(status.Past) { t.Error("nothing is known") }, slog.New(slog.DiscardHandler))
	})
}
