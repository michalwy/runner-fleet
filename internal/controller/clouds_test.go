package controller_test

import (
	"testing"
	"testing/synctest"
	"time"
)

// TestFallBackToTheOtherCloud: Google has no room, so the VM comes from AWS, and is used and counted like any other.
func TestFallBackToTheOtherCloud(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.useAWS()
		f.world.Google.Full = func(string, string, bool) bool { return true }
		stop := f.start()
		f.queue(2, 10*time.Minute)
		time.Sleep(5 * time.Minute)
		if s := f.status(); len(s.VMs) != 1 || s.VMs[0].Cloud != "aws" || len(s.Current) != 2 || s.Current[0].Cloud != "aws" {
			t.Errorf("VMs %+v, jobs %+v", s.VMs, s.Current)
		}
		_ = stop()
		f.start()
		f.succeeded(f.check(2, 40*time.Minute))
		s := f.status()
		if all := f.machines(); len(all) != 1 || s.VMHours < all[0].Gone.Sub(all[0].Created).Hours()-0.02 {
			t.Errorf("%d VMs, %.2f hours", len(all), s.VMHours)
		}
		if s.HoursProblem != "" || len(s.Ended) != 2 || s.Ended[0].Cloud != "aws" {
			t.Errorf("%q, jobs %+v", s.HoursProblem, s.Ended)
		}
	})
}

// TestSilentCloud: at the start every cloud has to answer once, because its VMs count too. Later the others go on without it.
func TestSilentCloud(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.useAWS()
		silent := func(region string) {
			f.world.AWS.Lock()
			defer f.world.AWS.Unlock()
			f.world.AWS.Silent = region
		}
		silent("eu-west-1")
		f.start()
		f.queue(1, 5*time.Minute)
		time.Sleep(20 * time.Minute)
		if n := len(f.machines()); n > 0 || f.status().Active {
			t.Errorf("%d VMs, although nobody knows how many there are", n)
		}
		silent("")
		f.succeeded(f.check(1, time.Hour))
		silent("eu-central-1")
		time.Sleep(10 * time.Minute)
		f.queue(1, 5*time.Minute)
		f.succeeded(f.check(2, time.Hour))
		silent("")
	})
}

// TestTakenAtAWS: a job is repeated that was lost at AWS while no controller ran.
func TestTakenAtAWS(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.useAWS()
		f.world.Google.Full = func(string, string, bool) bool { return true }
		stop := f.start()
		j := f.world.GitHub.Queue("test", "fleet", 10*time.Minute)
		time.Sleep(5 * time.Minute)
		_ = stop()
		f.machines()[0].Vanish()
		time.Sleep(30 * time.Minute)
		f.start()
		f.succeeded(f.check(1, 2*time.Hour))
		if j.Attempts != 2 {
			t.Errorf("%d attempts", j.Attempts)
		}
		if n := len(f.status().Taken); n != 1 {
			t.Errorf("%d VMs taken", n)
		}
	})
}
