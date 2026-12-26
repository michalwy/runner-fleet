package controller_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

func TestStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		stop := f.start()
		f.queue(3, 10*time.Minute)
		time.Sleep(30 * time.Second)
		s := f.status()
		if q := s.Queues[0]; q.Waiting != 3 || q.Running != 0 || !q.Listening || q.Repository != "example/app" || q.Profile != "fleet" {
			t.Errorf("at the start: %+v", q)
		}
		if len(s.VMs) != 2 || s.VMs[0].State != status.Starting || len(s.Obstacles()) != 1 {
			t.Errorf("at the start: %+v, %q", s.VMs, s.Obstacles())
		}

		time.Sleep(3 * time.Minute)
		s = f.status()
		if q := s.Queues[0]; q.Waiting != 0 || q.Running != 3 || time.Since(q.Answered) > time.Minute || time.Since(s.CloudAnswered) > time.Minute {
			t.Errorf("while the jobs run: %+v", q)
		}
		jobs := map[string]bool{}
		for _, v := range s.VMs {
			if v.State != status.Ready || v.Type != "n4d-standard-4" || !v.Spot || !v.IdleSince.IsZero() {
				t.Errorf("while the jobs run: %+v", v)
			}
			for _, r := range v.Runners {
				jobs[r.Job] = r.Busy && r.URL == "https://github.com/example/app/actions/runs/1"
			}
		}
		if len(jobs) != 3 || !jobs["job-0"] || !jobs["job-1"] || !jobs["job-2"] {
			t.Errorf("jobs %v", jobs)
		}

		_ = stop()
		f.start()
		time.Sleep(time.Minute)
		if s = f.status(); s.Queues[0].Running != 3 || s.VMs[0].Type != "n4d-standard-4" || !s.VMs[0].Spot {
			t.Errorf("after a restart: %+v", s)
		}

		f.world.Google.All()[0].Vanish()
		time.Sleep(2 * time.Minute)
		if q := f.status().Queues[0]; q.Totals.Lost == 0 || q.Missing != q.Totals.Lost {
			t.Errorf("after a loss: %+v", q)
		}
		f.check(3, time.Hour)
		s = f.status()
		if q := s.Queues[0]; q.Totals.Finished["succeeded"]+q.Totals.Finished["failed"] != 3 || q.Missing != 0 || len(s.VMs) != 0 || s.VMHours == 0 {
			t.Errorf("at the end: %+v", s)
		}
	})
}
