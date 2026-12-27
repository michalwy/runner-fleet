package controller_test

import (
	"cmp"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/pretend"
	"github.com/michalwy/runner-fleet/internal/status"
)

// What a controller knows about the jobs that ended is known to the next one too, and no job counts twice.
func TestEndedJobsAfterARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		stop := f.start()
		good := &pretend.Job{Name: "good", Label: "fleet", Duration: 5 * time.Minute}
		broken := &pretend.Job{Name: "broken", Label: "fleet", Duration: 7 * time.Minute, Fails: true}
		elsewhere := &pretend.Job{Name: "elsewhere", Label: "ubuntu", Duration: time.Minute}
		f.world.GitHub.Start("example/app", &pretend.WorkflowRun{Jobs: []*pretend.Job{good, broken, elsewhere}})
		time.Sleep(15 * time.Minute)
		lost := f.world.GitHub.Queue("lost", "fleet", 20*time.Minute)
		time.Sleep(10 * time.Minute)
		f.machine(lost).Vanish()
		time.Sleep(2 * time.Hour)

		before := f.status()
		q := before.Queues[0].Day
		if !reflect.DeepEqual(q.Finished, map[string]int{"succeeded": 2, "failed": 2}) || q.Lost != 1 || q.Repeated != 1 || q.GivenUp != 0 {
			t.Errorf("before: %+v", q)
		}
		if q.Waited < 5 || q.Waited > 180 || q.Ran < 400 || q.Ran > 900 {
			t.Errorf("before: waited %.0f s, ran %.0f s", q.Waited, q.Ran)
		}
		if len(before.Ended) != 4 || before.Ended[0].Name != "lost" || before.Ended[0].Lost || !before.Ended[1].Repeated ||
			before.Ended[3].URL != "https://github.com/example/app/actions/runs/1" {
			t.Errorf("before: %+v", before.Ended)
		}

		for _, j := range before.Ended {
			if j.Workflow != "CI" {
				t.Errorf("before: the workflow of %s is %q", j.Name, j.Workflow)
			}
		}

		// One job ends while nobody listens, and one afterwards.
		f.world.GitHub.Queue("alone", "fleet", 5*time.Minute)
		f.world.GitHub.Queue("later", "fleet", 30*time.Minute)
		time.Sleep(4 * time.Minute)
		_ = stop()
		time.Sleep(10 * time.Minute)
		f.start()
		time.Sleep(time.Minute)
		s := f.status()
		if len(s.Ended) != 5 || s.Ended[0].Name != "alone" || !reflect.DeepEqual(s.Ended[1:], before.Ended) {
			t.Errorf("after: %+v\nbefore: %+v", s.Ended, before.Ended)
		}
		if s.EndedProblem != "" || s.Now.Sub(s.EndedFrom) < 23*time.Hour {
			t.Errorf("after: known since %s: %s", s.EndedFrom, s.EndedProblem)
		}
		time.Sleep(time.Hour)
		if q := f.status().Queues[0].Day; q.Finished["succeeded"] != 4 || q.Ended() != 6 || q.Lost != 1 || q.Repeated != 1 {
			t.Errorf("at the end: %+v", q)
		}
		time.Sleep(24 * time.Hour)
		if s := f.status(); len(s.Ended) != 0 {
			t.Errorf("a day later: %+v", s.Ended)
		}
	})
}

// With the history of a database the jobs are there at once. GitHub adds only those that it lacks, and no job is there twice.
func TestEndedJobsFromTheHistory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var silent atomic.Bool
		f := newFleet(t, func(r *http.Request) pretend.Trouble {
			if silent.Load() && strings.HasSuffix(r.URL.Path, "/actions/runs") {
				return pretend.Refused
			}
			return pretend.None
		})
		stop := f.start()
		f.queue(3, 5*time.Minute)
		time.Sleep(20 * time.Minute)
		lost := f.world.GitHub.Queue("lost", "fleet", 20*time.Minute)
		time.Sleep(10 * time.Minute)
		f.machine(lost).Vanish()
		time.Sleep(time.Hour)
		before := f.status()
		if len(before.Ended) != 5 || before.Starting {
			t.Fatalf("before: %+v", before.Ended)
		}
		_ = stop()

		silent.Store(true)
		f.start()
		saved := slices.Clone(before.Ended[1:]) // the newest one was not saved any more
		for i := range saved {
			saved[i].Cost = 0
		}
		time.Sleep(time.Second)
		if s := f.status(); !s.Starting {
			t.Error("at the start nothing is known yet")
		}
		f.last.Remember(status.Past{Jobs: saved})
		time.Sleep(time.Minute)
		s := f.status()
		if len(s.Ended) != 4 || !s.EndedAsked || s.Starting || len(s.Starts) != 4 {
			t.Errorf("from the history: %d jobs, %d starts, GitHub is asked: %t, starting: %t", len(s.Ended), len(s.Starts), s.EndedAsked, s.Starting)
		}
		silent.Store(false)
		time.Sleep(5 * time.Minute)
		s = f.status()
		if !reflect.DeepEqual(s.Ended, before.Ended) || s.EndedAsked || len(s.Starts) != len(before.Starts) || !reflect.DeepEqual(s.Queues[0].Day, before.Queues[0].Day) {
			t.Errorf("with those from GitHub: %+v\nbefore: %+v\n%d starts, before %d", s.Ended, before.Ended, len(s.Starts), len(before.Starts))
		}
	})
}

// If GitHub does not tell what was before, the status says so and the rest works.
func TestEndedJobsNotKnown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, func(r *http.Request) pretend.Trouble {
			if strings.HasSuffix(r.URL.Path, "/actions/runs") {
				return pretend.Refused
			}
			return pretend.None
		})
		f.start()
		f.queue(1, 5*time.Minute)
		time.Sleep(3 * time.Minute)
		if s := f.status(); !strings.Contains(s.EndedProblem, "is being asked") {
			t.Errorf("at first: %q", s.EndedProblem)
		}
		time.Sleep(3 * time.Hour)
		s := f.status()
		if !strings.Contains(s.EndedProblem, "did not say") || s.EndedFrom.IsZero() || len(s.Ended) != 1 || s.Ended[0].Result != "succeeded" {
			t.Errorf("later: %+v, known since %s: %s", s.Ended, s.EndedFrom, s.EndedProblem)
		}
		if s.Ended[0].Lost || status.CountJobs(s.Ended).Lost != 0 {
			t.Error("lost")
		}
	})
}

// GitHub's messages do not say when a job was queued, so a wait for room at the limit is only known from its REST API.
func TestWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var silent atomic.Bool
		f := newFleet(t, func(r *http.Request) pretend.Trouble {
			if silent.Load() && strings.HasSuffix(r.URL.Path, "/jobs") {
				return pretend.Refused
			}
			return pretend.None
		})
		stop := f.start()
		const slots = 8 // of 4 VMs
		f.queue(slots, 20*time.Minute)
		late := f.world.GitHub.Queue("late", "fleet", 10*time.Minute)
		queued := time.Now()
		time.Sleep(28 * time.Minute)
		s := f.status()
		want := late.Started.Sub(queued)
		if len(s.Starts) != slots+1 || want < 20*time.Minute || s.LongestWait != want || total(s.Queues[0].Totals.Waits) != slots+1 {
			t.Errorf("%d starts, the longest wait %s, want %s", len(s.Starts), s.LongestWait, want)
		}

		// The next controller knows the same, once each, also of a job that goes on meanwhile.
		time.Sleep(time.Hour)
		f.world.GitHub.Queue("across", "fleet", 30*time.Minute)
		time.Sleep(5 * time.Minute)
		before := f.status()
		_ = stop()
		f.start()
		time.Sleep(time.Hour)
		after := f.status()
		if !reflect.DeepEqual(sorted(before.Starts), sorted(after.Starts)) {
			t.Errorf("before %+v, after %+v", sorted(before.Starts), sorted(after.Starts))
		}
		if j := after.Ended[0]; j.Name != "across" || j.Waited < 10*time.Second {
			t.Errorf("the job across the restart: %+v", j)
		}

		// Without an answer it is at least the time that the message says.
		silent.Store(true)
		f.queue(1, 5*time.Minute)
		time.Sleep(20 * time.Minute)
		s = f.status()
		if j := s.Ended[0]; len(s.Starts) != len(after.Starts)+1 || j.Waited < 10*time.Second {
			t.Errorf("without an answer: %d starts, %+v", len(s.Starts), j)
		}
	})
}

func total(w status.Waits) (n int) {
	for _, m := range w.Counts {
		n += m
	}
	return n
}

func sorted(starts []status.Start) []status.Start {
	return slices.SortedFunc(slices.Values(starts), func(a, b status.Start) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Waited, b.Waited)) })
}
