package controller_test

import (
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/status"
)

// used adds up the real VM hours of the last 24 hours.
func (f *fleet) used() float64 {
	var spans []policy.Span
	for _, m := range f.world.Google.All() {
		spans = append(spans, policy.Span{From: m.Created, Until: m.Gone})
	}
	return policy.Hours(spans, time.Now())
}

// twoVMs lets two VMs work for an hour and go, two days after the fleet began.
func twoVMs(t *testing.T) (f *fleet, stop func() error) {
	f = newFleet(t, nil)
	f.settings.Policy.MaxVMs = 2
	stop = f.start()
	f.queue(1, time.Minute)
	time.Sleep(48 * time.Hour)
	f.queue(4, time.Hour)
	time.Sleep(2 * time.Hour)
	if n := len(f.world.Google.VMs()); n > 0 || f.used() < 2 {
		t.Fatalf("%d VMs and %.1f hours", n, f.used())
	}
	return f, stop
}

func TestHoursAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, stop := twoVMs(t)
		before := f.status().VMHours
		_ = stop()
		f.settings.Policy.MaxVMHours = 2 // they are used up
		stop = f.start()
		time.Sleep(time.Minute)
		s := f.status()
		if math.Abs(s.VMHours-before) > 0.05 || s.AssumedHours != 0 || s.HoursProblem != "" {
			t.Errorf("%.2f hours after the restart and %.2f before, %.2f assumed: %s", s.VMHours, before, s.AssumedHours, s.HoursProblem)
		}
		f.queue(1, time.Minute)
		time.Sleep(time.Hour)
		if n := len(f.world.Google.VMs()); n > 0 {
			t.Errorf("%d VMs above the limit", n)
		}
		_ = stop() // once more, so that nothing depends on the controller before
		f.start()
		time.Sleep(20 * time.Hour)
		if n := len(f.world.Google.VMs()); n > 0 {
			t.Errorf("%d VMs above the limit after the second restart", n)
		}
		f.succeeded(f.check(6, 24*time.Hour))
	})
}

// TestVariantAfterRestart has VMs of two variants that are gone when the next controller starts.
func TestVariantAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		var active atomic.Value
		active.Store("cheap")
		f.variants(func() (string, bool) { return active.Load().(string), true })
		stop := f.start()
		var shares []status.Share
		work := func(d time.Duration) {
			for range int(d / time.Minute) {
				time.Sleep(time.Minute)
				for _, v := range f.status().VMs {
					shares = append(shares, status.Share{Start: time.Now().Add(-time.Minute), Profile: v.Profile, Variant: v.Variant, VMs: 1})
				}
			}
		}
		f.queue(2, time.Hour)
		work(2 * time.Hour)
		active.Store("fast")
		f.queue(1, 3*time.Hour)
		work(4 * time.Hour)
		both := func() (cheap, fast, neither, all float64) {
			s := f.status()
			return s.Profiles[0].Variants[0].VMHours, s.Profiles[0].Variants[1].VMHours, s.NoVariant, s.VMHours
		}
		cheap, fast, neither, all := both()
		if len(f.world.Google.VMs()) > 0 || cheap < 1 || fast < 3 || neither != 0 || math.Abs(cheap+fast-all) > 0.01 {
			t.Fatalf("before the restart: %.2f, %.2f and %.2f of %.2f", cheap, fast, neither, all)
		}

		_ = stop()
		f.start()
		time.Sleep(time.Minute)
		if c, q, n, a := both(); c != 0 || q != 0 || n != a || math.Abs(a-all) > 0.05 {
			t.Errorf("nobody knows the variants: %.2f, %.2f and %.2f of %.2f", c, q, n, a)
		}
		f.remember(shares)
		if c, q, n, a := both(); math.Abs(c-cheap) > 0.1 || math.Abs(q-fast) > 0.1 || n != 0 || c+q > a+0.001 {
			t.Errorf("all is remembered: %.2f, %.2f and %.2f of %.2f", c, q, n, a)
		}
		f.remember(slices.DeleteFunc(slices.Clone(shares), func(s status.Share) bool { return s.Variant == "fast" }))
		if c, q, n, a := both(); math.Abs(c-cheap) > 0.1 || q != 0 || math.Abs(c+n-a) > 0.001 {
			t.Errorf("a part is remembered: %.2f, %.2f and %.2f of %.2f", c, q, n, a)
		}

		// A VM that this controller knows counts once.
		f.remember(shares)
		f.queue(1, time.Hour)
		time.Sleep(2 * time.Hour)
		if c, q, _, a := both(); math.Abs(c-cheap) > 0.1 || q < fast+0.9 || math.Abs(c+q-a) > 0.1 {
			t.Errorf("one more VM: %.2f and %.2f of %.2f", c, q, a)
		}
		time.Sleep(26 * time.Hour)
		if c, q, n, a := both(); c != 0 || q != 0 || n != 0 || a != 0 {
			t.Errorf("a day later: %.2f, %.2f and %.2f of %.2f", c, q, n, a)
		}
	})
}

// TestVariantOfLivingVM has a VM that lives through a restart, so both the controller and somebody else know its hours.
func TestVariantOfLivingVM(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.variants(func() (string, bool) { return "cheap", true })
		stop := f.start()
		f.queue(1, 10*time.Minute)
		time.Sleep(time.Hour)
		f.queue(1, 5*time.Hour)
		time.Sleep(2 * time.Hour)
		var shares []status.Share
		for i := range 180 {
			shares = append(shares, status.Share{Start: time.Now().Add(-time.Duration(i+1) * time.Minute), Profile: "fleet", Variant: "cheap", VMs: 1})
		}
		_ = stop()
		f.start()
		time.Sleep(time.Hour)
		f.remember(shares) // too much, but the total is known better
		s := f.status()
		if v := s.Profiles[0].Variants[0]; len(s.VMs) != 1 || s.VMHours < 3 || math.Abs(v.VMHours-s.VMHours) > 0.001 || s.NoVariant != 0 {
			t.Errorf("%.2f hours and %.2f without a variant, of %.2f", v.VMHours, s.NoVariant, s.VMHours)
		}
	})
}

// TestHoursWithRestarts has a new controller every half an hour, and nearly always all VMs of the one before are gone.
func TestHoursWithRestarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.settings.Policy.MaxVMs, f.settings.Policy.MaxVMHours = 2, 5
		most := 0.0
		for range 48 {
			stop := f.start()
			f.queue(4, 10*time.Minute)
			time.Sleep(30 * time.Minute)
			_ = stop()
			most = max(most, f.used())
		}
		t.Logf("%.1f VM hours at the limit of 5", most)
		if most < 5 || most > 7 { // what exists at the limit goes on
			t.Errorf("%.1f VM hours in a day, the limit is 5", most)
		}
		f.settings.Policy.MaxVMHours = 100
		f.start()
		f.succeeded(f.check(4*48, 48*time.Hour))
	})
}

func TestHoursThatCannotBeRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, stop := twoVMs(t)
		_ = stop()
		f.world.Google.Lock()
		f.world.Google.Secretive = true
		f.world.Google.Unlock()
		f.start()
		f.queue(1, time.Minute)
		time.Sleep(9 * time.Minute)
		if s := f.status(); len(s.VMs) > 0 || s.HoursProblem == "" || len(s.Obstacles()) == 0 {
			t.Errorf("%d VMs before the pause is over: %q, %v", len(s.VMs), s.HoursProblem, s.Obstacles())
		}
		f.succeeded(f.check(6, time.Hour)) // it does not stop for good
		s := f.status()
		if s.AssumedHours < 90 || s.AssumedHours > 98 || !strings.Contains(s.HoursProblem, "does not say") {
			t.Errorf("%.1f hours assumed: %s", s.AssumedHours, s.HoursProblem)
		}
		f.world.Google.Lock()
		f.world.Google.Secretive = false
		f.world.Google.Unlock()
		time.Sleep(20 * time.Minute)
		if s := f.status(); s.AssumedHours != 0 || s.HoursProblem != "" || math.Abs(s.VMHours-f.used()) > 0.05 {
			t.Errorf("%.2f hours, really %.2f, %.1f assumed: %s", s.VMHours, f.used(), s.AssumedHours, s.HoursProblem)
		}
	})
}

func TestHoursThatTheCloudForgot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, stop := twoVMs(t)
		_ = stop()
		f.world.Google.Lock()
		f.world.Google.Forgets = 100 * time.Minute // the VMs were created earlier and deleted later
		f.world.Google.Unlock()
		f.start()
		time.Sleep(time.Minute)
		s := f.status()
		if !strings.Contains(s.HoursProblem, "does not remember") || s.AssumedHours < 80 || s.VMHours == 0 || s.VMHours > f.used() {
			t.Errorf("%.2f hours, %.1f assumed: %s", s.VMHours, s.AssumedHours, s.HoursProblem)
		}
		time.Sleep(23 * time.Hour)
		if s := f.status(); s.AssumedHours != 0 || s.HoursProblem != "" {
			t.Errorf("a day later: %.1f assumed: %s", s.AssumedHours, s.HoursProblem)
		}
	})
}
