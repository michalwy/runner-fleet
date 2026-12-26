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
