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
		if j := s.Current[0]; j.Name != "late" || s.Now.Sub(j.Queued) != 2*time.Minute || j.URL == "" || j.Workflow != "CI" {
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
				if r.Job == "" || r.URL == "" || r.Workflow != "CI" {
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

// GitHub names the job of a runner late. Until then it is in the list only once, and the numbers agree.
func TestJobWithoutAName(t *testing.T) {
	for _, jobs := range []int{1, 2, 3} {
		synctest.Test(t, func(t *testing.T) {
			var silent atomic.Bool
			f := newFleet(t, func(r *http.Request) pretend.Trouble {
				if silent.Load() && strings.Contains(r.URL.Path, "/actions/runs") {
					return pretend.Refused
				}
				return pretend.None
			})
			f.start()
			time.AfterFunc(30*time.Second, func() {
				silent.Store(true)
				f.world.GitHub.Lock()
				defer f.world.GitHub.Unlock()
				f.world.GitHub.Mute = true // the messages name nothing either
			})
			time.AfterFunc(80*time.Second, func() { silent.Store(false) })
			var all []string
			for i := range jobs {
				all = append(all, string(rune('a'+i)))
				f.world.GitHub.Queue(all[i], "fleet", 20*time.Minute)
				time.Sleep(2 * time.Second)
			}
			nameless, sure, early := 0, 0, 0
			for range 400 {
				time.Sleep(500 * time.Millisecond)
				s := f.status()
				busy, marked, named := 0, 0, 0
				for _, v := range s.VMs {
					for _, r := range v.Runners {
						if r.Busy {
							busy++
						}
						if r.Busy && r.Job != "" {
							named++
						}
					}
				}
				var got []string
				for _, j := range s.Current {
					if j.Name == "" && j.Started.IsZero() {
						early++
						if age := s.Now.Sub(j.Queued); age < 0 || age > 30*time.Second {
							t.Fatalf("a job without a name waits for %s", age)
						}
						continue
					}
					got = append(got, j.Name)
					if j.Starting {
						marked++
					}
				}
				slices.Sort(got)
				if marked > 0 {
					nameless++
				}
				if jobs == 1 && silent.Load() && named == 1 {
					sure++
				}
				if n := len(s.Current); n > 0 && n != jobs || !slices.Equal(got, slices.Compact(slices.Clone(got))) || slices.ContainsFunc(got, func(name string) bool { return !slices.Contains(all, name) }) {
					t.Fatalf("a job is missing or in the list twice: %+v", s.Current)
				}
				if marked != busy-named || len(names(s.Current, true)) != named {
					t.Fatalf("%d run, %d of them have a name, %d are marked: %+v", busy, named, marked, s.Current)
				}
			}
			if jobs == 1 && early == 0 { // with more of them the first look comes later
				t.Errorf("%d jobs: none was in the list before its name", jobs)
			}
			if (jobs == 1) != (nameless == 0) || (jobs == 1) != (sure > 0) {
				t.Errorf("%d jobs: %d times without a name, %d times with the only one that it can be", jobs, nameless, sure)
			}
			if got := names(f.status().Current, true); !slices.Equal(got, all) {
				t.Errorf("at the end %q run", got)
			}
		})
	}
}
