package controller_test

import (
	"slices"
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
		const run = "https://github.com/example/app/actions/runs/"
		runs := []string{run + "1", run + "2", run + "3"}
		if h := s.History; len(h) != 4 || h[0].VMs != 2 || h[0].Waiting != 3 || h[3].Running != 3 || h[3].Waiting != 0 || len(s.Starts) != 3 || s.LongestWait < 30*time.Second {
			t.Errorf("history: %+v, starts %+v, the longest wait: %s", h, s.Starts, s.LongestWait)
		}
		jobs := map[string]bool{}
		for _, v := range s.VMs {
			if v.State != status.Ready || v.Cloud != "google" || v.Type != "n4d-standard-4" || !v.Spot || !v.IdleSince.IsZero() {
				t.Errorf("while the jobs run: %+v", v)
			}
			for _, r := range v.Runners {
				jobs[r.Job] = r.Busy && slices.Contains(runs, r.URL)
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
		if q := s.Queues[0]; q.Totals.Finished["succeeded"] != 3 || q.Totals.Repeated != q.Totals.Lost || q.Missing != 0 || len(s.VMs) != 0 || s.VMHours == 0 {
			t.Errorf("at the end: %+v", s)
		}
	})
}

// A VM that goes says why, and is gone from the status soon after the cloud has deleted it.
func TestDeletingVM(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.start()
		f.queue(1, time.Minute)
		var going []status.VM
		for range 15 * 60 {
			time.Sleep(time.Second)
			for _, v := range f.status().VMs {
				if v.State == status.Deleting {
					going = append(going, v)
				} else if v.Reason != "" || !v.Since.IsZero() {
					t.Fatalf("a VM that stays: %+v", v)
				}
			}
		}
		// Google needs 45 seconds.
		if n := len(going); n < 45 || n > 60 {
			t.Fatalf("shown for %d seconds", n)
		}
		if v := going[len(going)-1]; v.Reason != "no job for 5m0s" || !v.Ordered || time.Since(v.Since) < time.Minute {
			t.Errorf("%+v", v)
		}
	})
}
