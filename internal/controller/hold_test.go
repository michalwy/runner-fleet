package controller_test

import (
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/policy"
)

// TestWaitForSlot: two jobs fill a VM, and a third one comes. The wait is longer than GitHub leaves a job assigned.
func TestWaitForSlot(t *testing.T) {
	for _, test := range []struct {
		name        string
		limit       time.Duration
		vms         int
		least, most time.Duration // of the third job
	}{
		{"until a slot is free", policy.Forever, 1, 17 * time.Minute, 20 * time.Minute},
		{"not longer than the limit", 12 * time.Minute, 2, 12 * time.Minute, 15 * time.Minute},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t, nil)
				f.profile("fleet", func(p *policy.Profile) { p.WaitForSlot = test.limit })
				f.start()
				f.queueIn("example/app", "fleet", 2, 20*time.Minute)
				time.Sleep(3 * time.Minute)
				third := f.queueIn("example/app", "fleet", 1, 5*time.Minute)[0]
				time.Sleep(time.Minute)
				s := f.status()
				if len(s.VMs) != 1 || s.Queues[0].ForSlot != 1 {
					t.Errorf("%d VMs, and %d jobs wait for a slot", len(s.VMs), s.Queues[0].ForSlot)
				}
				if !slices.ContainsFunc(s.Obstacles(), func(o string) bool { return strings.Contains(o, "wait for a slot of the others") }) {
					t.Errorf("the obstacles do not say it: %q", s.Obstacles())
				}
				f.succeeded(f.check(3, 2*time.Hour))
				if n := len(f.world.Google.All()); n != test.vms {
					t.Errorf("%d VMs, want %d", n, test.vms)
				}
				if waited := third.Started.Sub(third.Queued); waited < test.least || waited > test.most {
					t.Errorf("the third job waited %s, want %s to %s", waited, test.least, test.most)
				}
				if n := f.status().Queues[0].ForSlot; n != 0 {
					t.Errorf("%d jobs wait for a slot at the end", n)
				}
			})
		})
	}
}

// TestSoftLimit has more jobs than the soft limit and max_vms have room for. Those that GitHub would keep back at max_vms wait no longer than
// the others.
func TestSoftLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.settings.Policy.SoftMaxVMs, f.settings.Policy.SoftMaxWait = 1, 15*time.Minute
		f.start()
		f.queueIn("example/app", "fleet", 12, 20*time.Minute)
		time.Sleep(10 * time.Minute)
		s := f.status()
		if len(s.VMs) != 1 || s.Queues[0].AtSoftLimit != 10 {
			t.Errorf("%d VMs, and %d jobs wait at the soft limit", len(s.VMs), s.Queues[0].AtSoftLimit)
		}
		if !slices.ContainsFunc(s.Obstacles(), func(o string) bool { return strings.Contains(o, "soft_max_vms is 1") }) {
			t.Errorf("the obstacles do not say it: %q", s.Obstacles())
		}
		time.Sleep(8 * time.Minute)
		if n := len(f.status().VMs); n != 4 {
			t.Errorf("%d VMs after the wait, want 4", n)
		}
		jobs := f.check(12, 3*time.Hour)
		f.succeeded(jobs)
		if all := waits(jobs, "example/app"); all[11] > 45*time.Minute {
			t.Errorf("the jobs waited %v", all)
		}
	})
}

// TestRestartDuringWait restarts the controller again and again, more often than the wait is long. The jobs wait no longer because of that.
func TestRestartDuringWait(t *testing.T) {
	for name, set := range map[string]func(*fleet){
		"soft limit": func(f *fleet) { f.settings.Policy.SoftMaxVMs, f.settings.Policy.SoftMaxWait = 1, 15*time.Minute },
		"slot":       func(f *fleet) { f.profile("fleet", func(p *policy.Profile) { p.WaitForSlot = 15 * time.Minute }) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t, nil)
				set(f)
				stop := f.start()
				f.queueIn("example/app", "fleet", 2, 2*time.Hour)
				time.Sleep(3 * time.Minute)
				third := f.queueIn("example/app", "fleet", 1, 5*time.Minute)[0]
				for range 4 {
					time.Sleep(6 * time.Minute)
					_ = stop()
					stop = f.start()
				}
				f.succeeded(f.check(3, 4*time.Hour))
				if waited := third.Started.Sub(third.Queued); waited < 15*time.Minute || waited > 19*time.Minute {
					t.Errorf("the third job waited %s, want a little more than 15m", waited)
				}
			})
		})
	}
}

// TestSoftLimitOfOtherProfile: the VMs that use up the soft limit cannot take the job, so waiting for them would save nothing.
func TestSoftLimitOfOtherProfile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.serve("example/api", 0, "release")
		f.settings.Policy.SoftMaxVMs, f.settings.Policy.SoftMaxWait = 1, 15*time.Minute
		f.start()
		f.queueIn("example/app", "fleet", 2, time.Hour)
		time.Sleep(3 * time.Minute)
		job := f.queueIn("example/api", "release", 1, 5*time.Minute)[0]
		f.succeeded(f.check(3, 3*time.Hour))
		if waited := job.Started.Sub(job.Queued); waited > 3*time.Minute {
			t.Errorf("the job of the other profile waited %s", waited)
		}
	})
}
