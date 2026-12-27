package elsewhere_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/elsewhere"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/pretend"
	"github.com/michalwy/runner-fleet/internal/status"
)

// watch adds the repositories of an account that cannot use the fleet.
func (b *bench) watch(patterns ...string) {
	b.Config.Repositories = patterns
	b.Accounts = []elsewhere.Account{{Owner: "example", Open: func() (*github.Account, error) {
		return github.OpenAccount(github.Address{Web: b.URL, API: b.URL + "/api/v3"}, github.App{ID: 2, Key: pretend.AppKey()}, "example", b.Client)
	}}}
}

func (b *bench) runIn(repository string) {
	j := &pretend.Job{Name: "in " + repository, Label: "ubuntu-24.04"}
	b.GitHub.Start(repository, &pretend.WorkflowRun{Jobs: []*pretend.Job{j}})
	b.GitHub.Take(j, hosted, hosted)
}

func names(s *status.Elsewhere) (all []string) {
	for _, j := range s.Current {
		all = append(all, j.Repository)
	}
	slices.Sort(all)
	return all
}

func TestWatched(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		b.watch("Example/*")
		b.GitHub.More = []string{"example/tool", "example/tool-old"}
		for _, r := range []string{"example/app", "example/web", "example/tool", "example/tool-old"} {
			b.runIn(r)
		}
		defer b.start(t)()
		time.Sleep(time.Second)
		s := b.Status()
		if want := []string{"example/api", "example/web", "example/tool"}; !slices.Equal(s.Watched, want) { // example/app uses the fleet
			t.Errorf("watched: %v, want %v", s.Watched, want)
		}
		if want := []string{"example/app", "example/tool", "example/web"}; !slices.Equal(names(s), want) || s.Problem != "" {
			t.Errorf("jobs in %v, want %v, problem %q", names(s), want, s.Problem)
		}

		// A repository in which nothing runs is looked at less often.
		time.Sleep(time.Minute)
		b.runIn("example/api")
		time.Sleep(6 * time.Minute)
		if got := names(b.Status()); !slices.Contains(got, "example/api") {
			t.Errorf("jobs in %v", got)
		}

		// One comes, another one goes.
		b.GitHub.Lock()
		b.GitHub.More = []string{"example/new"}
		b.GitHub.Unlock()
		b.runIn("example/new")
		time.Sleep(17 * time.Minute)
		if got := names(b.Status()); !slices.Contains(got, "example/new") || slices.Contains(got, "example/tool") {
			t.Errorf("later jobs in %v", got)
		}
	})
}

func TestWatchedByName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		b.watch("example/web", "example/app", "example/gone")
		b.Recall = func(context.Context) (elsewhere.Past, error) {
			return elsewhere.Past{Jobs: []status.Job{{ID: 5, Repository: "example/web", Ended: time.Now().Add(-time.Hour)}}, Read: map[string]time.Time{"example/web": time.Now()}}, nil
		}
		defer b.start(t)()
		time.Sleep(time.Hour)
		if s := b.Status(); !slices.Equal(s.Watched, []string{"example/web"}) || len(s.Ended) != 1 {
			t.Errorf("watched %v, ended %v", s.Watched, s.Ended)
		}
		if n := strings.Count(b.log.String(), "example/gone"); n != 1 || strings.Contains(b.log.String(), "repository=example/app") {
			t.Errorf("want one warning about the one that is not there: %s", b.log)
		}
	})
}

// Without the account the repositories of the fleet are still looked at, and nothing stops.
func TestAccountFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		b.watch("example/*")
		open, down := b.Accounts[0].Open, true
		b.Accounts[0].Open = func() (*github.Account, error) {
			b.GitHub.Lock()
			defer b.GitHub.Unlock()
			if down {
				return nil, errors.New("no key")
			}
			return open()
		}
		b.begin("ubuntu-24.04")
		b.runIn("example/web")
		defer b.start(t)()
		time.Sleep(10 * time.Minute)
		if s := b.Status(); len(s.Current) != 1 || !strings.Contains(s.Problem, "example/*") || s.Watched == nil || strings.Count(b.log.String(), "cannot be read") != 1 {
			t.Errorf("%+v, log %s", s, b.log)
		}
		b.GitHub.Lock()
		down = false
		b.GitHub.Unlock()
		time.Sleep(2 * time.Minute)
		if s := b.Status(); len(s.Current) != 2 || s.Problem != "" {
			t.Errorf("later %+v", s)
		}
	})
}

// The calls that the fleet has left are asked for each minute, and that is no call itself.
func TestFleetCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		b.watch("example/*")
		b.Fleets = []elsewhere.Account{{Owner: "broken", Open: func() (*github.Account, error) { return nil, errors.New("no key") }}, b.Accounts[0]}
		b.GitHub.Left = 4321
		stop := b.start(t)
		time.Sleep(time.Second)
		if s := b.Status(); len(s.Left) != 1 || s.Left[0].Owner != "example" || s.Left[0].Calls != 4321 || s.Problem != "" {
			t.Errorf("%+v, problem %q", s.Left, s.Problem)
		}
		stop()
		time.Sleep(time.Hour)
		if s := b.Status(); len(s.Left) != 0 {
			t.Errorf("an hour later: %+v", s.Left)
		}
	})
}

// Many quiet repositories take hardly any call, and those of another App are not kept for the fleet.
func TestManyWatched(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		b.Own = true
		b.watch("example/*")
		for i := range 150 {
			b.GitHub.More = append(b.GitHub.More, fmt.Sprintf("example/quiet-%03d", i))
		}
		b.GitHub.Left = 1500
		b.begin("ubuntu-24.04")
		defer b.start(t)()
		time.Sleep(time.Minute)
		if s := b.Status(); len(s.Watched) != 152 || len(s.Current) != 1 || s.Problem != "" {
			t.Errorf("%d watched, %d jobs, problem %q", len(s.Watched), len(s.Current), s.Problem)
		}
		if n := b.asks(time.Hour); n > 0 {
			t.Errorf("%d calls in a quiet hour", n)
		}
		b.GitHub.Lock()
		b.GitHub.Left = 50
		b.GitHub.Unlock()
		time.Sleep(6 * time.Minute)
		if s := b.Status(); !strings.Contains(s.Problem, "only few") {
			t.Errorf("problem %q", s.Problem)
		}
	})
}
