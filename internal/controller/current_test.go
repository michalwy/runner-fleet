package controller_test

import (
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/pretend"
	"github.com/michalwy/runner-fleet/internal/status"
)

func names(jobs []status.Current, running bool) (names []string) {
	for _, j := range jobs {
		if j.Started.IsZero() != running {
			names = append(names, j.Name)
		}
	}
	slices.Sort(names)
	return names
}

// The status names the jobs that wait, those too that GitHub keeps back for lack of room, and those that run, also after a restart.
func TestCurrentJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int64
		f := newFleet(t, func(r *http.Request) pretend.Trouble {
			if strings.Contains(r.URL.Path, "/actions/runs") {
				calls.Add(1)
			}
			return pretend.None
		})
		stop := f.start()
		f.world.GitHub.Queue("elsewhere", "ubuntu", time.Hour)
		var first []string
		for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} { // as many as fit
			f.world.GitHub.Queue(name, "fleet", 20*time.Minute)
			first = append(first, name)
		}
		time.Sleep(25 * time.Second)
		if s := f.status(); !slices.Equal(names(s.Current, false), first) || len(names(s.Current, true)) != 0 || s.Queues[0].Waiting != 8 || s.Queues[0].Held != 0 {
			t.Errorf("at first: %+v", s.Current)
		}
		time.Sleep(5 * time.Minute)
		f.world.GitHub.Queue("late", "fleet", 10*time.Minute)
		time.Sleep(2 * time.Minute)
		s := f.status()
		if !slices.Equal(names(s.Current, true), first) || !slices.Equal(names(s.Current, false), []string{"late"}) || s.Queues[0].Held != 1 || len(s.Obstacles()) == 0 {
			t.Errorf("at the limit: %+v, %+v", s.Queues[0], s.Current)
		}
		if j := s.Current[0]; j.Name != "late" || s.Now.Sub(j.Queued) != 2*time.Minute || j.URL == "" {
			t.Errorf("the job that waits: %+v", j)
		}
		before := s.Current[1:]

		_ = stop()
		f.start()
		time.Sleep(time.Minute)
		s = f.status()
		if len(s.Current) != 9 || !slices.Equal(s.Current[1:], before) {
			t.Errorf("after a restart: %+v\nbefore: %+v", s.Current, before)
		}
		for _, v := range s.VMs {
			for _, r := range v.Runners {
				if r.Job == "" || r.URL == "" {
					t.Errorf("after a restart: %+v", r)
				}
			}
		}

		time.Sleep(time.Hour)
		if s := f.status(); len(s.Current) != 0 || len(s.Ended) != 9 {
			t.Errorf("at the end: %+v", s.Current)
		}
		// Nothing waits, so nobody asks.
		asked := calls.Load()
		time.Sleep(6 * time.Hour)
		if n := calls.Load() - asked; n > 50 {
			t.Errorf("%d calls for nothing", n)
		}
	})
}
