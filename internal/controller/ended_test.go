package controller_test

import (
	"net/http"
	"reflect"
	"strings"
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
