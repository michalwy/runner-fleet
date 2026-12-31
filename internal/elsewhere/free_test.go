package elsewhere_test

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/config"
	"github.com/michalwy/runner-fleet/internal/elsewhere"
	"github.com/michalwy/runner-fleet/internal/pretend"
	"github.com/michalwy/runner-fleet/internal/status"
)

// free returns the names of the jobs on free minutes, and what they saved. Such a job has no cost.
func free(t *testing.T, s *status.Elsewhere) (names []string, saved float64) {
	t.Helper()
	add := func(name string, included bool, cost, usd float64) {
		if included != (usd > 0) || included && cost != 0 {
			t.Errorf("%s: included %v, cost %v, saved %v", name, included, cost, usd)
		}
		if included {
			names, saved = append(names, name), saved+usd
		}
	}
	for _, j := range s.Current {
		add(j.Name, j.Included, j.Cost, j.Saved)
	}
	for _, j := range s.Ended {
		add(j.Name, j.Included, j.Cost, j.Saved)
	}
	slices.Sort(names)
	return names, math.Round(saved*1e6) / 1e6
}

func TestFreeMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(10 * 24 * time.Hour) // the clock begins at the first day of a month
		b := set(t)
		b.Config.Places[0].FreeMinutes, b.Config.Places[0].CountsAs = 100, map[string]float64{"example-large": 2, "example-paid": 0}
		var broken atomic.Bool
		b.Minutes = func(_ context.Context, from, to time.Time) ([]status.Minutes, error) {
			if from.Day() != 1 || time.Since(to) != 12*time.Hour {
				t.Errorf("asks for %v to %v", from, to)
			}
			// 84 before the job of the recall, which has 6 more.
			return []status.Minutes{{Place: "Example", Machine: "example-small", Minutes: 50}, {Place: "Example", Machine: "example-large", Minutes: 20}, {Place: "GitHub", Machine: "ubuntu-24.04", Minutes: 5000}}, map[bool]error{true: errors.New("no answer")}[broken.Load()]
		}
		b.Recall = func(context.Context) (elsewhere.Past, error) {
			old := status.Job{ID: 9001, Name: "old", Repository: "example/app", Ended: time.Now().Add(-13 * time.Hour), Ran: 6 * time.Minute, Place: "Example", Machine: "example-small", Runner: "r", Cost: 0.006}
			return elsewhere.Past{Jobs: []status.Job{old}}, nil
		}
		jobs := b.begin("example-small", "example-large", "example-paid", "ubuntu-24.04")
		take := func(jobs ...*pretend.Job) {
			for _, j := range jobs {
				b.GitHub.Take(j, "vm-"+j.Name, "Default")
			}
		}
		take(jobs...)
		stop := b.start(t)
		check := func(what string, usd float64, want ...string) {
			t.Helper()
			if names, saved := free(t, b.Status()); !slices.Equal(names, want) || saved != usd {
				t.Errorf("%s: %v, %v USD, want %v, %v", what, names, saved, want, usd)
			}
		}
		time.Sleep(3*time.Minute + 30*time.Second)
		// 90 of the history, and up to now 3 or 4 minutes, once and twice.
		if names, _ := free(t, b.Status()); !slices.Equal(names, []string{"old", "on example-large", "on example-small"}) && !slices.Equal(names, []string{"old", "on example-large"}) && !slices.Equal(names, []string{"old", "on example-small"}) {
			t.Errorf("running: %v", names)
		}
		b.GitHub.End(jobs[0], "succeeded") // 4 minutes: 94
		b.GitHub.End(jobs[2], "succeeded")
		b.GitHub.End(jobs[3], "succeeded")
		time.Sleep(2 * time.Minute)
		b.GitHub.End(jobs[1], "succeeded") // 6 minutes, each of them twice: 106
		time.Sleep(time.Minute)
		check("passed", 0.010, "old", "on example-small")
		stop()

		// Without an answer of the history what was decided stays, and nothing new is free.
		broken.Store(true)
		past := b.Status()
		b.Watcher = &elsewhere.Watcher{
			Fleet: b.Fleet, Web: b.Web, Leads: b.Leads, Log: b.Log, Config: b.Config, Repositories: b.Repositories, Minutes: b.Minutes,
			Recall: func(context.Context) (elsewhere.Past, error) {
				return elsewhere.Past{Jobs: past.Ended, Read: past.Read}, nil
			},
		}
		stop = b.start(t)
		time.Sleep(2 * time.Minute)
		check("after a restart without the history", 0.010, "old", "on example-small")
		if !strings.Contains(b.log.String(), "no answer") {
			t.Error("the log does not say it")
		}
		broken.Store(false)
		time.Sleep(2 * time.Minute)
		check("and with it", 0.010, "old", "on example-small")
		stop()
	})
}

func TestNewMonth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(30*24*time.Hour + 23*time.Hour) // the last hour of January
		b := set(t)
		b.Config.Places[0].FreeMinutes = 100
		b.Minutes = func(context.Context, time.Time, time.Time) ([]status.Minutes, error) {
			return []status.Minutes{{Place: "Example", Machine: "example-small", Minutes: 99}}, nil
		}
		defer b.start(t)()
		job := func() {
			j := b.begin("example-small")[0]
			b.GitHub.Take(j, "vm-"+time.Now().String(), "Default")
			time.Sleep(90 * time.Second)
			b.GitHub.End(j, "succeeded")
			time.Sleep(time.Minute)
		}
		job()
		if names, _ := free(t, b.Status()); names != nil {
			t.Errorf("used up: %v", names)
		}
		time.Sleep(time.Hour)
		job()
		if names, saved := free(t, b.Status()); len(names) != 1 || saved != 0.002 {
			t.Errorf("a new month: %v, %v", names, saved)
		}
	})
}

func TestAlwaysFree(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := set(t)
		b.Config.Places[0].FreeMinutes = config.FreeMinutes(math.Inf(1)) // needs no history
		jobs := b.begin("example-small", "ubuntu-24.04")
		for _, j := range jobs {
			b.GitHub.Take(j, "vm-"+j.Name, "Default")
		}
		defer b.start(t)()
		time.Sleep(90 * time.Second)
		if names, saved := free(t, b.Status()); !slices.Equal(names, []string{"on example-small"}) || saved <= 0 {
			t.Errorf("running: %v, %v", names, saved)
		}
		for _, j := range jobs {
			b.GitHub.End(j, "succeeded")
		}
		time.Sleep(time.Minute)
		if names, saved := free(t, b.Status()); !slices.Equal(names, []string{"on example-small"}) || saved != 0.002 {
			t.Errorf("ended: %v, %v", names, saved)
		}
	})
}
