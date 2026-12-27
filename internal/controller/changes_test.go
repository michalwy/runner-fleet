package controller_test

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/status"
)

// TestChanges has a person who changes settings while the fleet runs.
func TestChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.profile("fleet", func(p *policy.Profile) { p.IdleTimeout = time.Hour })
		var changes atomic.Value
		changes.Store(map[string]string{})
		f.settings.Changes = func() map[string]string { return changes.Load().(map[string]string) }
		f.start()
		f.queue(1, time.Minute)
		time.Sleep(30 * time.Minute)
		if n := len(f.world.Google.VMs()); n != 1 {
			t.Fatalf("%d VMs before the change", n)
		}
		const idle = "profiles.fleet.idle_timeout"
		changes.Store(map[string]string{idle: "10m", "profiles.fleet.wait_for_slot": "soon", "profiles.gone.idle_timeout": "1m", "limits.soft_max_vms": "1", "profiles.release.soft_max_vms": "3"})
		f.tell()
		time.Sleep(3 * time.Minute)
		if n := len(f.world.Google.VMs()); n != 0 {
			t.Errorf("%d VMs, but the new timeout is over", n)
		}
		found := map[string]status.Setting{}
		s := f.status()
		for _, one := range s.Settings {
			found[one.Name] = one
		}
		if one := found[idle]; one.Value != "10m" || one.Configuration != "1h" || !one.Changed() || one.Problem != "" {
			t.Errorf("%+v", one)
		}
		if one := found["profiles.fleet.wait_for_slot"]; one.Changed() || one.Problem == "" {
			t.Errorf("%+v", one)
		}
		if one := found["profiles.gone.idle_timeout"]; one.Problem == "" {
			t.Errorf("%+v", one)
		}
		if p := s.Profiles[0]; p.Name != "fleet" || p.IdleTimeout != 10*time.Minute {
			t.Errorf("%+v", p)
		}
		if a, b := s.Profiles[0].Variants[0].SoftMaxVMs, s.Profiles[1].Variants[0].SoftMaxVMs; s.SoftMaxVMs != 1 || a != 1 || b != 3 {
			t.Errorf("the soft limits are %d, %d and %d", s.SoftMaxVMs, a, b)
		}

		changes.Store(map[string]string{})
		f.queue(1, time.Minute)
		time.Sleep(30 * time.Minute)
		if n := len(f.world.Google.VMs()); n != 1 {
			t.Errorf("%d VMs, but the timeout is that of the configuration again", n)
		}
	})
}
