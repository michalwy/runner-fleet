package elsewhere_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/config"
	"github.com/michalwy/runner-fleet/internal/elsewhere"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/pretend"
	"github.com/michalwy/runner-fleet/internal/status"
)

type bench struct {
	*pretend.World
	*elsewhere.Watcher
	log *strings.Builder
}

func set(t *testing.T) *bench {
	w := pretend.NewWorld(t, nil)
	b := &bench{World: w, log: &strings.Builder{}}
	b.Watcher = &elsewhere.Watcher{
		Fleet: "example", Web: "https://github.com", Leads: func() bool { return true }, Log: slog.New(slog.NewTextHandler(b.log, nil)),
		Config: config.Elsewhere{MaxCallsPerHour: 1000, Places: []config.Place{
			{Name: "Example", Labels: []string{"example-*"}, Prices: map[string]float64{"example-*": 0.001, "example-large": 0.002}},
			{Name: "GitHub", Prices: map[string]float64{"ubuntu-24.04": 0.006}},
		}},
		Repositories: []elsewhere.Repository{{Name: "example/app", Profiles: []string{"fleet"}, Open: func(ctx context.Context) (*github.Reader, error) {
			r, err := github.Open(ctx, github.Address{Web: w.URL, API: w.URL + "/api/v3"}, github.App{ID: 1, Key: pretend.AppKey()}, "example/app", w.Client, slog.New(slog.DiscardHandler))
			if err != nil {
				return nil, err
			}
			return r.Reader(), nil
		}}},
	}
	return b
}

// start returns what stops it.
func (b *bench) start(t *testing.T) (stop func()) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { b.Run(ctx); close(done) }()
	return func() { cancel(); <-done }
}

// asks returns how many calls counted in that time.
func (b *bench) asks(d time.Duration) int {
	b.GitHub.Lock()
	before := b.GitHub.Asks
	b.GitHub.Unlock()
	time.Sleep(d)
	b.GitHub.Lock()
	defer b.GitHub.Unlock()
	return b.GitHub.Asks - before
}

func (b *bench) begin(labels ...string) (jobs []*pretend.Job) {
	for _, l := range labels {
		jobs = append(jobs, &pretend.Job{Name: "on " + l, Label: l})
	}
	b.GitHub.Start("example/app", &pretend.WorkflowRun{Jobs: jobs})
	return jobs
}

const hosted = "GitHub Actions"

func TestPlaces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		jobs := b.begin("fleet", "example-large", "example-small", "ubuntu-24.04", "big-one", "my-machine", "never")
		defer b.start(t)()
		time.Sleep(90 * time.Second)
		s := b.Status()
		if !slices.Equal(s.Places, []string{"Example", "GitHub"}) {
			t.Errorf("places: %v", s.Places)
		}
		if len(s.Current) != 6 || s.Current[0].Place == "" || !s.Current[0].Started.IsZero() {
			t.Fatalf("waiting: %+v", s.Current)
		}
		b.GitHub.Take(jobs[0], "example-0123abcd-0123", "Default")
		b.GitHub.Take(jobs[1], "vm1", "Default")
		b.GitHub.Take(jobs[2], "vm2", "Default")
		b.GitHub.Take(jobs[3], hosted+" 1", hosted)
		b.GitHub.Take(jobs[4], hosted+" 2", hosted)
		b.GitHub.Take(jobs[5], "mine", "Default")
		time.Sleep(61 * time.Second)
		if s = b.Status(); len(s.Current) != 6 || s.Current[0].Name != "on never" || s.Current[1].Started.IsZero() || s.Current[1].URL != "https://github.com/example/app/actions/runs/1" {
			t.Errorf("running: %+v", s.Current)
		}
		for i, j := range jobs {
			b.GitHub.End(j, map[bool]string{true: "failed", false: "succeeded"}[i == 5])
		}
		time.Sleep(time.Minute)
		s = b.Status()
		if len(s.Current) != 0 || len(s.Ended) != 5 || s.Problem != "" || s.Unread != 0 { // one never ran, and one is of the fleet
			t.Fatalf("ended: %+v", s)
		}
		want := map[string]struct {
			place string
			cost  float64
		}{
			"on example-large": {"Example", 0.004}, "on example-small": {"Example", 0.002}, "on ubuntu-24.04": {"GitHub", 0.012}, "on big-one": {"GitHub", 0},
			"on my-machine": {"Other", 0},
		}
		for _, j := range s.Ended {
			if w := want[j.Name]; j.Place != w.place || math.Abs(j.Cost-w.cost) > 1e-9 || "on "+j.Machine != j.Name || j.Ran != 61*time.Second || j.Workflow != "CI" || j.ID == 0 {
				t.Errorf("%+v, want %+v", j, w)
			}
		}
		time.Sleep(25 * time.Hour)
		if s = b.Status(); len(s.Ended) != 0 {
			t.Errorf("after a day: %+v", s.Ended)
		}
	})
}

// A job that asks where others should run is no job of an unknown place, also one from before. It is nothing that every fleet has.
func TestAsks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		b.Asks = "ask-first"
		b.Recall = func(context.Context) (elsewhere.Past, error) {
			return elsewhere.Past{Jobs: []status.Job{{ID: 1001, Repository: "example/app", Ended: time.Now().Add(-time.Hour), Place: "Other", Machine: "ask-first"}}}, nil
		}
		b.begin("ask-first", "example-large", "my-machine")
		defer b.start(t)()
		time.Sleep(90 * time.Second)
		s := b.Status()
		if len(s.Current) != 3 || len(s.Ended) != 1 || s.Ended[0].Place != "Route" || slices.Contains(s.Places, "Route") {
			t.Fatalf("%+v", s)
		}
		for _, j := range s.Current {
			if want := map[string]string{"on ask-first": "Route", "on example-large": "Example", "on my-machine": "Other"}[j.Name]; j.Place != want {
				t.Errorf("%s is at %s, want %s", j.Name, j.Place, want)
			}
		}
	})
}

// A machine of one's own often has only general labels, so the name of its runner tells where a job ran.
func TestRunners(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		b.Config.Places = []config.Place{
			{Name: "Workshop", Labels: []string{"bench"}, Runners: []string{"Bench-*", "GitHub*", "example-*"}, Prices: map[string]float64{"*": 0}},
			{Name: "Lab", Runners: []string{"lab"}, Prices: map[string]float64{"arm64": 0.01}},
		}
		if b.Status().Priced != true {
			t.Error("a place has a price")
		}
		from := func(id int64, place, machine, runner string) status.Job {
			return status.Job{ID: id, Name: "old", Repository: "example/app", Ended: time.Now().Add(-time.Hour), Ran: 61 * time.Second, Place: place, Machine: machine, Runner: runner}
		}
		b.Recall = func(context.Context) (elsewhere.Past, error) {
			return elsewhere.Past{Jobs: []status.Job{
				from(1001, "Other", "linux", "bench-1"), from(1002, "Other", "arm64", "lab"), from(1003, "Other", "linux", "lab-2"), from(1004, "Gone", "linux", "bench-1"),
			}}, nil
		}
		jobs := b.begin("self-hosted", "linux", "arm64", "bench", "ubuntu-24.04", "fleet", "linux")
		defer b.start(t)()
		time.Sleep(90 * time.Second)
		for _, j := range b.Status().Current {
			if want := map[string]string{"on bench": "Workshop", "on ubuntu-24.04": "GitHub"}[j.Name]; j.Place != cmp.Or(want, "Other") {
				t.Errorf("waiting: %+v", j)
			}
		}
		for i, runner := range []string{"bench-1", "bench-2", "lab", "somebody", hosted + " 1", "example-0123abcd-0123", "nobody"} {
			b.GitHub.Take(jobs[i], runner, map[bool]string{true: hosted, false: "Default"}[i == 4])
		}
		time.Sleep(61 * time.Second)
		for _, j := range jobs {
			b.GitHub.End(j, "succeeded")
		}
		time.Sleep(time.Minute)
		type result struct {
			place string
			free  bool
			cost  float64
		}
		want := map[string]result{
			"bench-1": {"Workshop", true, 0}, "bench-2": {"Workshop", true, 0}, "lab": {"Lab", false, 0.02}, "somebody": {"Workshop", true, 0}, hosted + " 1": {"GitHub", false, 0},
			"nobody": {"Other", false, 0}, "lab-2": {"Other", false, 0},
		}
		s := b.Status()
		if len(s.Ended) != 10 {
			t.Errorf("%d ended", len(s.Ended))
		}
		for _, j := range s.Ended {
			w := want[j.Runner]
			if j.ID == 1004 {
				w = result{place: "Gone"} // it had a name of its own
			}
			if got := (result{j.Place, j.Free, j.Cost}); got != w {
				t.Errorf("%s: %+v, want %+v", j.Runner, got, w)
			}
		}
	})
}

// Jobs that were not repeated are in the answer about the next attempt again.
// It is known what a job ran for, also if GitHub does not say it any more or an earlier version has not saved it.
func TestTriggers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		start := func(run pretend.WorkflowRun) *pretend.WorkflowRun {
			run.Jobs = []*pretend.Job{{Name: run.Event, Label: "example-small"}}
			b.GitHub.Start("example/app", &run)
			return &run
		}
		old := start(pretend.WorkflowRun{Event: "schedule", Branch: "main"})
		b.GitHub.Take(old.Jobs[0], "vm0", "Default")
		b.GitHub.End(old.Jobs[0], "succeeded")
		b.Recall = func(context.Context) (elsewhere.Past, error) {
			saved := status.Job{ID: 7, Name: "schedule", Repository: "example/app", Ended: time.Now(), Ran: time.Minute, Place: "Example", URL: "https://github.com/example/app/actions/runs/1"}
			return elsewhere.Past{Jobs: []status.Job{saved}, Read: map[string]time.Time{"example/app": time.Now().Add(time.Second)}}, nil
		}
		pull := start(pretend.WorkflowRun{Event: "pull_request", Branch: "fix", PR: 12, StalePR: 13})
		defer b.start(t)()
		b.GitHub.Take(pull.Jobs[0], "vm1", "Default")
		time.Sleep(61 * time.Second)
		want := status.Trigger{Event: "pull_request", Branch: "fix", PR: 12}
		if s := b.Status(); len(s.Current) != 1 || s.Current[0].Trigger != want {
			t.Errorf("running: %+v", s.Current)
		}
		b.GitHub.End(pull.Jobs[0], "succeeded")
		b.GitHub.Lock()
		pull.PR = 0 // it was closed
		b.GitHub.Unlock()
		time.Sleep(61 * time.Second)
		s := b.Status()
		if len(s.Ended) != 2 {
			t.Fatalf("ended: %+v", s.Ended)
		}
		for _, j := range s.Ended {
			if j.Name == "schedule" && j.Trigger != (status.Trigger{Event: "schedule", Branch: "main"}) || j.Name == "pull_request" && j.Trigger != want {
				t.Errorf("ended: %+v", j)
			}
		}
	})
}

func TestRepeated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		jobs := b.begin("ubuntu-24.04", "example-large")
		defer b.start(t)()
		b.GitHub.Take(jobs[0], hosted+" 1", hosted)
		b.GitHub.Take(jobs[1], "vm1", "Default")
		time.Sleep(61 * time.Second)
		b.GitHub.End(jobs[0], "succeeded")
		b.GitHub.End(jobs[1], "failed")
		time.Sleep(3 * time.Hour)
		r, err := github.Open(t.Context(), github.Address{Web: b.URL, API: b.URL + "/api/v3"}, github.App{ID: 1, Key: pretend.AppKey()}, "example/app", b.Client, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		if err := r.RepeatFailed(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
		time.Sleep(61 * time.Second)
		if s := b.Status(); len(s.Current) != 1 || len(s.Ended) != 2 {
			t.Errorf("again: %+v", s)
		}
		b.GitHub.Take(jobs[1], "vm2", "Default")
		b.GitHub.End(jobs[1], "succeeded")
		time.Sleep(61 * time.Second)
		if s := b.Status(); len(s.Current) != 0 || len(s.Ended) != 3 {
			t.Errorf("after the second attempt: %+v", s)
		}
	})
}

func TestCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		b.Config.MaxCallsPerHour = 400
		for range 300 {
			j := b.begin("ubuntu-24.04")[0]
			b.GitHub.Take(j, hosted, hosted)
			b.GitHub.End(j, "succeeded")
			time.Sleep(time.Minute)
		}
		live := b.begin("ubuntu-24.04")[0]
		stop := b.start(t)
		if n := b.asks(time.Second); n > 110 {
			t.Errorf("%d calls at once", n)
		}
		if s := b.Status(); len(s.Current) != 1 || s.Unread == 0 || s.Problem != "" {
			t.Errorf("what goes on comes first: %+v", s.Current)
		}
		if n := b.asks(time.Hour); n > 400 || n < 100 {
			t.Errorf("%d calls in the first hour", n)
		}
		time.Sleep(time.Hour)
		if s := b.Status(); s.Unread != 0 || len(s.Ended) != 300 {
			t.Errorf("%d unread, %d ended", s.Unread, len(s.Ended))
		}
		first := b.Status().Calls[0]
		if n := b.asks(time.Hour); n > 0 {
			t.Errorf("%d calls in an hour without news", n)
		}
		if c := b.Status().Calls[0]; c.Repository != "example/app" || c.Changed != first.Changed || c.Same < first.Same+60 || !c.Until.IsZero() {
			t.Errorf("an hour without news: %+v, before %+v", c, first)
		}
		b.GitHub.Take(live, hosted, hosted)
		if n := b.asks(2 * time.Minute); n != 2 {
			t.Errorf("%d calls for one job that began", n)
		}
		s := b.Status()
		stop()

		// The next controller knows it from the history.
		next := set(t)
		next.World = b.World
		next.Repositories = b.Repositories
		next.Recall = func(context.Context) (elsewhere.Past, error) { return elsewhere.Past{Jobs: s.Ended, Read: s.Read}, nil }
		defer next.start(t)()
		if n := next.asks(time.Minute); n > 10 {
			t.Errorf("%d calls after a restart", n)
		}
		if s := next.Status(); len(s.Ended) != 300 || len(s.Current) != 1 || s.Unread != 0 {
			t.Errorf("after a restart: %d ended, %d now, %d unread", len(s.Ended), len(s.Current), s.Unread)
		}
	})
}

func TestFleetFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		leads := false
		b.Leads = func() bool { b.GitHub.Lock(); defer b.GitHub.Unlock(); return leads }
		b.Recall = func(context.Context) (elsewhere.Past, error) { return elsewhere.Past{}, errors.New("down") }
		b.begin("ubuntu-24.04")
		defer b.start(t)()
		if n := b.asks(time.Hour); n > 0 {
			t.Errorf("%d calls without leading", n)
		}
		b.GitHub.Lock()
		leads, b.GitHub.Left = true, 1500
		b.GitHub.Unlock()
		if n := b.asks(30 * time.Minute); n > 1 {
			t.Errorf("%d calls although the fleet needs them", n)
		}
		if s := b.Status(); !strings.Contains(s.Problem, "the fleet needs") {
			t.Errorf("problem: %q", s.Problem)
		}
		b.GitHub.Lock()
		b.GitHub.Left = 4000
		b.GitHub.Unlock()
		time.Sleep(time.Hour)
		s := b.Status()
		if s.Problem != "" || len(s.Current) != 1 {
			t.Errorf("later: %+v", s)
		}
		b.GitHub.Lock()
		asked := b.GitHub.Asks
		leads = false
		b.GitHub.Unlock()
		if c := s.Calls[0]; c.Left != 4000 || c.Changed != asked {
			t.Errorf("%+v after %d calls", c, asked)
		}
		time.Sleep(time.Hour)
		if c := b.Status().Calls[0]; !c.Until.IsZero() || c.Changed != asked {
			t.Errorf("in the next hour: %+v", c)
		}
	})
}

func TestOneRepositoryFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		b.Repositories = append(b.Repositories, elsewhere.Repository{Name: "example/api", Open: func(context.Context) (*github.Reader, error) { return nil, errors.New("down") }})
		b.begin("ubuntu-24.04")
		defer b.start(t)()
		time.Sleep(time.Hour)
		if n := strings.Count(b.log.String(), "cannot be read"); n != 1 {
			t.Errorf("%d lines about it: %s", n, b.log)
		}
		if s := b.Status(); len(s.Current) != 1 || !strings.Contains(s.Problem, "example/api") {
			t.Errorf("the other repository: %+v", s)
		}
	})
}

// GitHub's standard runners cost nothing in a public repository, larger ones and other providers do.
func TestPublic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		b.Config.Places[1].Prices = map[string]float64{"ubuntu-*": 0.006, "macos-*": 0.1}
		b.GitHub.SetPublic("example/app", true)
		from := func(id int64, machine string, unsure bool) status.Job {
			return status.Job{ID: id, Name: "old " + machine, Repository: "example/app", Ended: time.Now().Add(-time.Hour), Ran: time.Minute, Place: "GitHub", Machine: machine, Cost: 0.006, Unsure: unsure}
		}
		b.Recall = func(context.Context) (elsewhere.Past, error) {
			return elsewhere.Past{Jobs: []status.Job{from(1001, "ubuntu-24.04", true), from(1002, "ubuntu-22.04", false), from(1003, "macos-15-xlarge", true)}}, nil
		}
		jobs := b.begin("ubuntu-latest", "ubuntu-24.04-arm", "macos-latest-xlarge", "ubuntu-16-cores", "example-small", "ubuntu-slim")
		defer b.start(t)()
		for i, j := range jobs {
			group := hosted
			if i == 5 { // somebody gave a larger runner this name
				group = "Large"
			}
			b.GitHub.Take(j, fmt.Sprint(hosted, " ", i), group)
		}
		time.Sleep(61 * time.Second)
		for _, j := range b.Status().Current {
			if free := j.Name == "on ubuntu-latest" || j.Name == "on ubuntu-24.04-arm"; j.Free != free || (j.Cost == 0) != free {
				t.Errorf("running: %+v", j)
			}
		}
		for _, j := range jobs {
			b.GitHub.End(j, "succeeded")
		}
		time.Sleep(time.Minute)
		check := func(more ...string) {
			t.Helper()
			free := append([]string{"on ubuntu-latest", "on ubuntu-24.04-arm", "old ubuntu-24.04"}, more...)
			for _, j := range b.Status().Ended {
				if want := slices.Contains(free, j.Name); j.Free != want || (j.Cost == 0) != want || j.Unsure {
					t.Errorf("%+v, want free %v", j, want)
				}
			}
		}
		check()
		if !b.Status().Public["example/app"] {
			t.Error("nobody knows that it is public")
		}

		// What was free stays free when the repository becomes private.
		b.GitHub.SetPublic("example/app", false)
		later := b.begin("ubuntu-26.04")[0]
		b.GitHub.Take(later, hosted+" 9", hosted)
		time.Sleep(61 * time.Second)
		b.GitHub.End(later, "succeeded")
		time.Sleep(time.Minute)
		check()
		if s := b.Status(); len(s.Ended) != 10 || s.Public["example/app"] {
			t.Errorf("%d ended, public %v", len(s.Ended), s.Public)
		}
	})
}

// GitHub makes the jobs of a workflow run late now and then. Until then there is nothing that a runner could take.
func TestJobless(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		late := &pretend.WorkflowRun{Jobless: "queued", Event: "workflow_dispatch", Branch: "main"}
		b.GitHub.Start("example/app", late)
		b.GitHub.Start("example/app", &pretend.WorkflowRun{Jobless: "pending"}) // it waits for another run, as its workflow wants it
		began := time.Now()
		defer b.start(t)()
		time.Sleep(90 * time.Second)
		if s := b.Status(); len(s.Jobless) != 0 {
			t.Errorf("too early: %+v", s.Jobless)
		}
		time.Sleep(time.Minute)
		want := status.Run{Workflow: "CI", Repository: "example/app", URL: "https://github.com/example/app/actions/runs/1", Trigger: status.Trigger{Event: "workflow_dispatch", Branch: "main"}, Since: began}
		if s := b.Status(); len(s.Jobless) != 1 || !s.Jobless[0].Since.Equal(began) {
			t.Fatalf("late: %+v", s.Jobless)
		} else if s.Jobless[0].Since = began; s.Jobless[0] != want {
			t.Errorf("late: %+v, want %+v", s.Jobless[0], want)
		}
		if n := b.asks(10 * time.Minute); n != 0 {
			t.Errorf("%d calls count while nothing changes", n)
		}
		job := &pretend.Job{Name: "build", Label: "example-small"}
		b.GitHub.Make(late, job)
		time.Sleep(time.Minute)
		if s := b.Status(); len(s.Jobless) != 0 || len(s.Current) != 1 {
			t.Errorf("with its job: %+v", s)
		}
		b.GitHub.Take(job, "vm1", "Default")
		b.GitHub.End(job, "failed")
		time.Sleep(time.Hour)

		// The jobs of the attempt before are not those of this one.
		r, err := github.Open(t.Context(), github.Address{Web: b.URL, API: b.URL + "/api/v3"}, github.App{ID: 1, Key: pretend.AppKey()}, "example/app", b.Client, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		if err := r.RepeatFailed(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
		again := time.Now()
		b.GitHub.Lock()
		late.Jobless = "queued"
		b.GitHub.Unlock()
		time.Sleep(200 * time.Second)
		if s := b.Status(); len(s.Jobless) != 1 || !s.Jobless[0].Since.Equal(again) {
			t.Errorf("the second attempt: %+v", s.Jobless)
		}
	})
}
