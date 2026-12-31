package route_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/config"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/pretend"
	"github.com/michalwy/runner-fleet/internal/route"
	"github.com/michalwy/runner-fleet/internal/status"
)

const settings = `
elsewhere:
  places:
    - { name: Example, labels: ["example-*"], prices: { "*": 0 } }
route:
  label: fleet-route
  limits:
    - { place: GitHub, max_minutes_per_month: 100 }
    - { place: Example, max_jobs: 2 }
  kinds:
    test:
      - { place: GitHub, runs_on: ubuntu-24.04 }
      - { place: Example, runs_on: example-2 }
      - { profile: fleet }
history: { postgres: { url_file: /run/secrets/database-url } }
`

type bench struct {
	*pretend.World
	*route.Router
	log     strings.Builder
	trouble func(*http.Request) pretend.Trouble

	mu      sync.Mutex
	fleet   status.Fleet
	minutes []status.Minutes
	broken  bool
	asked   []time.Time // the beginnings of the months
}

func (b *bench) change(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f()
}

// set makes a bench. Of the changes each has what is there and what to have instead.
func set(t *testing.T, changes ...string) *bench {
	text := `
fleet: example
github: { app_id: 1, private_key_file: key }
provider: { google: { project: my-ci-project, subnet: ci, image: projects/my-ci-project/global/images/family/runner-fleet } }
limits: { max_vms: 8, max_vm_hours_per_day: 100 }
profiles: { fleet: { slots: 2, job_memory: 6g, vms: [{ type: e2-standard-4, zone: europe-west1-b }] } }
repositories: [{ name: example/app, profiles: [fleet], route: true }]
` + strings.NewReplacer(changes...).Replace(settings)
	c, err := config.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	b := &bench{}
	b.World = pretend.NewWorld(t, func(r *http.Request) pretend.Trouble {
		if b.trouble != nil {
			return b.trouble(r)
		}
		return pretend.None
	})
	b.Router = route.New(c)
	b.Web, b.Log = "https://github.com", slog.New(slog.NewTextHandler(&b.log, nil))
	b.Repositories = []route.Repository{{Name: "example/app", Open: func(ctx context.Context) (route.Source, error) {
		return github.Open(ctx, github.Address{Web: b.URL, API: b.URL + "/api/v3"}, github.App{ID: 1, Key: pretend.AppKey()}, "example/app", b.Client, b.Log)
	}}}
	b.fleet = status.Fleet{Active: true, Elsewhere: &status.Elsewhere{}}
	b.State = func() status.Fleet {
		b.mu.Lock()
		defer b.mu.Unlock()
		f := b.fleet
		if f.Elsewhere != nil {
			e := *f.Elsewhere
			if e.Read == nil {
				e.Read = map[string]time.Time{"example/app": time.Now()}
			}
			f.Elsewhere = &e
		}
		return f
	}
	b.Minutes = func(_ context.Context, from, _ time.Time) ([]status.Minutes, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.asked = append(b.asked, from)
		if b.broken {
			return nil, errors.New("no database")
		}
		return b.minutes, nil
	}
	return b
}

// start returns what stops it.
func (b *bench) start(t *testing.T) (stop func()) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { b.Run(ctx); close(done) }()
	time.Sleep(time.Minute)
	return func() { cancel(); <-done }
}

func (b *bench) ask(jobs string) (*pretend.Job, map[string]any) {
	j := &pretend.Job{Name: "route", Label: "fleet-route", Inputs: map[string]string{"jobs": jobs}}
	b.GitHub.Start("example/app", &pretend.WorkflowRun{Jobs: []*pretend.Job{j}})
	time.Sleep(5 * time.Second)
	b.GitHub.Lock()
	defer b.GitHub.Unlock()
	var labels map[string]any
	_ = json.Unmarshal([]byte(j.Outputs["runs-on"]), &labels)
	now := *j
	return &now, labels
}

func TestAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		stop := b.start(t)
		if n := b.GitHub.Runners(); n != 2 {
			t.Errorf("%d runners wait, want 2", n)
		}
		time.Sleep(3 * time.Hour) // longer than a token holds
		j, labels := b.ask("build: test\ne2e: test * 2")
		if j.Result != "succeeded" || labels["build"] != "ubuntu-24.04" || fmt.Sprint(labels["e2e"]) != "[ubuntu-24.04 ubuntu-24.04]" || j.Note != "Jobs sent to GitHub: 3" {
			t.Errorf("%s with %v, %q", j.Result, labels, j.Note)
		}
		if took := j.Started.Sub(j.Queued); took > time.Second {
			t.Errorf("it waited for %s", took)
		}
		if j, _ := b.ask("build: big"); j.Result != "failed" || !strings.Contains(j.Note, `no kind "big"`) {
			t.Errorf("an unknown kind: %s, %q", j.Result, j.Note)
		}
		if j, _ := b.ask(""); j.Result != "failed" || j.Note == "" {
			t.Errorf("no jobs: %s, %q", j.Result, j.Note)
		}
		var many []*pretend.Job
		for range 20 {
			j := &pretend.Job{Name: "route", Label: "fleet-route", Inputs: map[string]string{"jobs": "a: test"}}
			many = append(many, j)
			b.GitHub.Start("example/app", &pretend.WorkflowRun{Jobs: []*pretend.Job{j}})
		}
		time.Sleep(10 * time.Second)
		b.GitHub.Lock()
		for i, j := range many {
			if j.Result != "succeeded" {
				t.Errorf("number %d of many at once: %s", i, j.Status)
			}
		}
		b.GitHub.Unlock()
		if n := b.GitHub.Runners(); n != 2 {
			t.Errorf("%d runners wait later, want 2", n)
		}
		if s := b.Status(b.State()); s.Failed != 2 || s.Label != "fleet-route" || len(s.Places) != 3 {
			t.Errorf("status: %+v", s)
		}
		stop()
		if n := b.GitHub.Runners(); n != 0 {
			t.Errorf("%d runners are left", n)
		}
		if strings.Contains(b.log.String(), "level=ERROR") {
			t.Error(b.log.String())
		}
	})
}

func place(s *status.Route, name string) status.RoutePlace {
	for _, p := range s.Places {
		if p.Name == name {
			return p
		}
	}
	return status.RoutePlace{}
}

func TestAnswersAreRemembered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t, "      - { place: GitHub, runs_on: ubuntu-24.04 }\n", "")
		before := status.Answer{URL: "https://github.com/example/app/actions/runs/7", At: time.Now().Add(-time.Hour)}
		asked := 0
		b.Recall = func(_ context.Context, since time.Time) ([]status.Answer, error) {
			if asked++; asked == 1 {
				return nil, errors.New("no database")
			}
			if ago := time.Since(since); ago != status.AnswersFor {
				t.Errorf("asked for the last %s", ago)
			}
			return []status.Answer{before}, nil
		}
		stop := b.start(t)
		defer stop()
		time.Sleep(time.Minute)
		if j, _ := b.ask("build: test\ne2e: test * 2"); j.Result != "succeeded" {
			t.Fatalf("%+v", j)
		}
		all := b.Status(b.State()).Answers
		if asked != 3 || strings.Count(b.log.String(), "lacks their flow") != 1 {
			t.Errorf("asked %d times, want once more after the failure and once later:\n%s", asked, &b.log)
		}
		if len(all) != 2 || all[0].URL != before.URL || !strings.HasPrefix(all[1].URL, "https://github.com/example/app/actions/runs/") {
			t.Fatalf("answers: %+v", all)
		}
		want := []status.Sent{
			{Name: "build", Kind: "test", Place: "Example", Label: "example-2", Jobs: 1}, {Name: "e2e", Kind: "test", Place: "Example", Label: "example-2", Jobs: 1},
			{Name: "e2e", Kind: "test", Place: "fleet", Fleet: true, Label: "fleet", Jobs: 1},
		}
		if fmt.Sprint(all[1].Jobs) != fmt.Sprint(want) {
			t.Errorf("sent: %+v, want %+v", all[1].Jobs, want)
		}
		time.Sleep(status.AnswersFor)
		b.ask("build: test")
		if all := b.Answers(); len(all) != 1 {
			t.Errorf("%d answers are left, want the new one", len(all))
		}
	})
}

func TestLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(29 * 24 * time.Hour) // the clock begins at the first day of a month
		b := set(t)
		b.minutes = []status.Minutes{{Place: "GitHub", Machine: "ubuntu-24.04", Minutes: 60}, {Place: "GitHub", Machine: "ubuntu-24.04", Free: true, Minutes: 500}, {Place: "Example", Machine: "example-2", Minutes: 900}}
		b.fleet.Elsewhere.Ended = []status.Job{
			{Place: "GitHub", Machine: "ubuntu-24.04", Ended: time.Now().Add(-time.Minute), Ran: 61 * time.Second},
			{Place: "GitHub", Machine: "ubuntu-24.04", Ended: time.Now().Add(-13 * time.Hour), Ran: 5 * time.Hour}, // the history has it
		}
		defer b.start(t)()
		if !b.Status(b.State()).Starting {
			t.Error("it has just started and does not say so")
		}
		if p := place(b.Status(b.State()), "GitHub"); p.Minutes != 62 || p.MaxMinutes != 100 || p.Unknown != "" {
			t.Errorf("minutes: %+v", p)
		}
		goes := func(want string, full status.Full) {
			t.Helper()
			s := b.Status(b.State())
			if k := s.Kinds[0]; k.Name != "test" || k.GoesTo != want || k.Ways[k.Now].Name != want || place(s, "GitHub").Full != full {
				t.Errorf("the next job goes to %+v, and GitHub: %q, want %s and %q", k, place(s, "GitHub").Full, want, full)
			}
		}
		goes("GitHub", "")
		_, labels := b.ask("a: test * 6")
		if got := fmt.Sprint(labels["a"]); got != "[ubuntu-24.04 ubuntu-24.04 ubuntu-24.04 example-2 example-2 fleet]" {
			t.Errorf("first: %s", got)
		}
		goes("fleet", status.FullMinutes)
		if p := place(b.Status(b.State()), "Example"); p.Full != status.FullJobs {
			t.Errorf("Example has all its jobs: %+v", p)
		}
		if _, labels := b.ask("a: test"); labels["a"] != "fleet" {
			t.Errorf("those that nobody has seen yet do not count: %v", labels)
		}
		// Two of them are seen, and one of these has ended. The run goes on.
		url := "https://github.com/example/app/actions/runs/1"
		b.change(func() {
			b.fleet.Elsewhere.Open = map[string]bool{url: true}
			b.fleet.Elsewhere.Current = []status.Current{{URL: url, Place: "GitHub", Machine: "ubuntu-24.04", Started: time.Now().Add(-12*time.Minute + time.Second)}}
			b.fleet.Elsewhere.Ended = append(b.fleet.Elsewhere.Ended[:1:1],
				status.Job{URL: url, Place: "GitHub", Machine: "ubuntu-24.04", Ended: time.Now(), Ran: 3 * time.Minute},
				status.Job{URL: url, Place: "Example", Machine: "example-2", Ended: time.Now(), Ran: 3 * time.Minute})
		})
		s := b.Status(b.State())
		if p := place(s, "GitHub"); p.Minutes != 60+2+12+3+10 || p.Jobs != 2 || p.Sent != 3 {
			t.Errorf("GitHub in between: %+v", p)
		}
		if p := place(s, "Example"); p.Jobs != 1 || p.MaxJobs != 2 {
			t.Errorf("Example in between: %+v", p)
		}
		time.Sleep(5 * time.Minute)
		b.change(func() { b.fleet.Elsewhere.Open, b.fleet.Elsewhere.Current = nil, nil }) // it has ended, and one job was skipped
		if p := place(b.Status(b.State()), "GitHub"); p.Minutes != 65 || p.Jobs != 0 {
			t.Errorf("GitHub at the end: %+v", p)
		}

		b.change(func() { b.fleet.Elsewhere.Read = map[string]time.Time{"example/app": time.Now().Add(-time.Hour)} })
		if _, labels := b.ask("a: test"); labels["a"] != "fleet" {
			t.Errorf("nobody knows the use, and still: %v", labels)
		}
		goes("fleet", status.FullUnknown)
		b.change(func() { b.fleet.Elsewhere.Read, b.broken = nil, true })
		time.Sleep(6 * time.Hour)
		if b.Status(b.State()).Starting {
			t.Error("it started long ago")
		}
		if p := place(b.Status(b.State()), "GitHub"); p.Unknown != "" || p.Minutes != 65 {
			t.Errorf("a short time without the history: %+v", p)
		}
		time.Sleep(3 * time.Hour)
		if p := place(b.Status(b.State()), "GitHub"); p.Unknown == "" {
			t.Errorf("a long time without the history: %+v", p)
		}
		if _, labels := b.ask("a: test"); labels["a"] != "example-2" {
			t.Errorf("the other limit needs no history: %v", labels)
		}
		// A new month needs no history on its first day.
		b.change(func() { b.fleet.Elsewhere.Ended = nil })
		next := time.Date(time.Now().Year(), time.Now().Month()+1, 1, 0, 0, 1, 0, time.UTC)
		time.Sleep(time.Until(next))
		if p := place(b.Status(b.State()), "GitHub"); p.Unknown != "" || p.Minutes != 0 {
			t.Errorf("a new month: %+v", p)
		}
		b.change(func() { b.broken, b.minutes = false, []status.Minutes{{Place: "GitHub", Machine: "x", Minutes: 7}} })
		time.Sleep(14 * time.Hour)
		if p := place(b.Status(b.State()), "GitHub"); p.Unknown != "" || p.Minutes != 7 {
			t.Errorf("later on that day: %+v", p)
		}
	})
}

// A minute on a large machine counts twice wherever it is counted: in the history, just ended, running, waiting, and sent but not seen.
func TestCountsAs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(20 * 24 * time.Hour)
		b := set(t, "prices: { \"*\": 0 } }", "prices: { \"*\": 0 }, counts_as: { \"example-*\": 3, example-4: 2, example-9: 0 } }",
			"{ place: Example, max_jobs: 2 }", "{ place: Example, max_minutes_per_month: 200 }",
			"  kinds:\n", "  kinds:\n    large: [{ place: Example, runs_on: example-4 }, { profile: fleet }]\n    small: [{ place: Example, runs_on: example-9 }, { profile: fleet }]\n")
		b.minutes = []status.Minutes{{Place: "Example", Machine: "example-4", Minutes: 20}, {Place: "Example", Machine: "example-9", Minutes: 900}, {Place: "Example", Machine: "example-1", Minutes: 5}}
		url := "https://github.com/example/app/actions/runs/1"
		b.fleet.Elsewhere.Ended = []status.Job{{Place: "Example", Machine: "example-4", Ended: time.Now(), Ran: 5 * time.Minute}}
		b.fleet.Elsewhere.Current = []status.Current{{Place: "Example", Machine: "example-4", Started: time.Now().Add(-14*time.Minute + 30*time.Second)}, {Place: "Example", Machine: "example-4"}}
		defer b.start(t)()
		minutes := func(want float64) {
			t.Helper()
			if p := place(b.Status(b.State()), "Example"); p.Minutes != want || !p.Weighted {
				t.Errorf("%+v, want %v minutes", p, want)
			}
		}
		now := 2.0*20 + 3*5 + 2*5 + 2*15 + 2*10
		minutes(now)
		_, labels := b.ask("a: large * 5\nb: small") // 85 minutes are left, so there is room for four with 20 each
		if fmt.Sprint(labels) != "map[a:[example-4 example-4 example-4 example-4 fleet] b:example-9]" {
			t.Errorf("sent: %v", labels)
		}
		minutes(now + 4*20)
		s := b.Status(b.State())
		for _, k := range s.Kinds {
			if want := map[string]status.Full{"large": status.FullMinutes, "small": ""}; k.Name != "test" && k.Ways[0].Full != want[k.Name] {
				t.Errorf("%s: %+v", k.Name, k)
			}
		}
		if p := place(s, "Example"); p.Full != "" {
			t.Errorf("a small one still has room: %+v", p)
		}
		b.change(func() { // one of them is seen, and must not count again
			b.fleet.Elsewhere.Open = map[string]bool{url: true}
			b.fleet.Elsewhere.Current = append(b.fleet.Elsewhere.Current, status.Current{URL: url, Place: "Example", Machine: "example-4"})
		})
		minutes(now + 4*20)
	})
}

func TestTrouble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		broken := true
		b.trouble = func(r *http.Request) pretend.Trouble {
			b.mu.Lock()
			defer b.mu.Unlock()
			if broken && strings.Contains(r.URL.Path, "/actions/runners/generate-jitconfig") {
				return pretend.Refused
			}
			return pretend.None
		}
		b.fleet.Active = false
		defer b.start(t)()
		if b.log.Len() != 0 {
			t.Errorf("it began before the fleet: %s", b.log.String())
		}
		b.change(func() { b.fleet.Active = true })
		time.Sleep(time.Hour)
		if n := strings.Count(b.log.String(), "level=ERROR"); n != 1 {
			t.Errorf("%d errors in the log, want 1:\n%s", n, b.log.String())
		}
		b.change(func() { broken = false })
		time.Sleep(2 * time.Minute)
		if j, _ := b.ask("a: test"); j.Result != "succeeded" {
			t.Errorf("it does not work again: %+v", j)
		}

		b.GitHub.SetPublic("example/app", true)
		time.Sleep(20 * time.Minute)
		b.ask("a: test")
		b.ask("a: test")
		if j, _ := b.ask("a: test"); j.Status != "queued" {
			t.Errorf("a public repository gets answers: %+v", j)
		}
	})
}

// A question with a kind that is not for the repository fails as a whole, and nothing of it counts.
func TestKindForSome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t, "  kinds:\n", "  kinds:\n    own: { repositories: [example/app], places: [{ profile: fleet }] }\n    big: [{ profile: fleet }]\n")
		b.Only["big"] = []string{"example/other"} // the configuration above has no second repository
		defer b.start(t)()
		if j, labels := b.ask("build: own\ne2e: test"); j.Result != "succeeded" || labels["build"] != "fleet" {
			t.Errorf("its own kind: %s with %v, %q", j.Result, labels, j.Note)
		}
		before := place(b.Status(b.State()), "GitHub").Minutes
		j, labels := b.ask("e2e: test\nbuild: big")
		if j.Result != "failed" || labels != nil || j.Note != `job "build": example/app may not use the kind "big", only own, test` {
			t.Errorf("a kind of others: %s with %v, %q", j.Result, labels, j.Note)
		}
		if j, _ := b.ask("build: huge"); j.Result != "failed" || !strings.HasSuffix(j.Note, `there is no kind "huge", only own, test`) {
			t.Errorf("an unknown kind: %s, %q", j.Result, j.Note)
		}
		s := b.Status(b.State())
		if after := place(s, "GitHub").Minutes; after != before || s.Failed != 2 {
			t.Errorf("%g minutes at GitHub after %g, %d failed", after, before, s.Failed)
		}
		for _, k := range s.Kinds {
			if want := map[string]string{"own": "[example/app]", "big": "[example/other]", "test": "[]"}[k.Name]; fmt.Sprint(k.Repositories) != want {
				t.Errorf("%s is for %v, want %s", k.Name, k.Repositories, want)
			}
		}
	})
}

func TestPaid(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t, "{ place: GitHub, max_minutes_per_month: 100 }", "{ place: GitHub, max_minutes_per_month: 100, max_jobs: 1 }",
			"{ place: Example, max_jobs: 2 }", "{ place: Example, max_minutes_per_month: 50 }", "      - { profile: fleet }\n", "      - { profile: fleet }\n    keys:\n      - { place: GitHub, runs_on: ubuntu-24.04 }\n      - { place: Example, runs_on: example-2, paid: true }\n")
		b.Minutes = nil
		now := func(github, example float64, jobs int) status.RouteKind {
			t.Helper()
			e := &status.Elsewhere{Read: map[string]time.Time{"example/app": time.Now()}}
			for place, minutes := range map[string]float64{"GitHub": github, "Example": example} {
				e.Ended = append(e.Ended, status.Job{Place: place, Ended: time.Now(), Ran: time.Duration(minutes) * time.Minute})
			}
			for range jobs {
				e.Current = append(e.Current, status.Current{Place: "GitHub", Machine: "ubuntu-24.04", Started: time.Now()})
			}
			b.change(func() { b.fleet.Elsewhere = e })
			s := b.Status(b.State())
			if k := s.Kinds[1]; k.Name != "test" || k.Ways[1].Paid || k.Ways[1].Past != "" {
				t.Errorf("the other kind: %+v", k)
			}
			return s.Kinds[0]
		}
		if k := now(0, 50, 0); k.GoesTo != "GitHub" || !k.Ways[1].Paid || k.Ways[1].Past != status.FullMinutes || k.Ways[1].Full != "" {
			t.Errorf("free minutes at GitHub only: %+v", k)
		}
		if k := now(0, 50, 1); k.GoesTo != "GitHub" || k.Ways[0].Past != status.FullJobs || k.Ways[0].Full != "" {
			t.Errorf("too many jobs at GitHub: %+v", k)
		}
		if k := now(100, 0, 0); k.GoesTo != "Example" || k.Ways[1].Past != "" || k.Ways[0].Full != status.FullMinutes {
			t.Errorf("free minutes at the other place: %+v", k)
		}
		if k := now(100, 50, 0); k.GoesTo != "Example" || k.Ways[1].Past != status.FullMinutes {
			t.Errorf("none are left: %+v", k)
		}
	})
}
