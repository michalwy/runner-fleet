package controller_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/policy"
)

// TestSizes gives one kind of VM more slots and other memory than the profile. A VM keeps what it was created with, also when the next
// controller has another configuration.
func TestSizes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		own := f.settings.Profiles["fleet"][""].Candidates
		own[0].Slots, own[0].Limits = 5, &cloud.JobLimits{Memory: 3 << 30}
		stop := f.start()
		f.queue(4, 30*time.Minute)
		time.Sleep(4 * time.Minute)
		see := func(when string, slots, runners int) {
			t.Helper()
			s := f.status()
			if len(s.VMs) != 1 || s.VMs[0].Slots != slots || s.VMs[0].Busy() != runners {
				t.Errorf("%s: VMs %+v", when, s.VMs)
			}
		}
		see("one VM for all", 5, 4)
		v := f.status().Profiles[0].Variants[0]
		if !v.Mixed() || v.Of(v.Candidates[0]).Slots != 5 || v.Of(v.Candidates[0]).JobMemory != 3<<30 || v.Of(v.Candidates[1]) != v.Sharing || v.Slots != 2 {
			t.Errorf("variant %+v", v)
		}

		_ = stop()
		own[0].Slots, own[0].Limits = 0, nil
		f.profile("fleet", func(p *policy.Profile) { p.Slots = 1 })
		f.start()
		f.queue(1, 5*time.Minute)
		time.Sleep(3 * time.Minute)
		see("after a restart with other settings", 5, 5)
		f.succeeded(f.check(5, time.Hour))
	})
}
