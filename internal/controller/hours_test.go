package controller_test

import (
	"math"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/policy"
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
