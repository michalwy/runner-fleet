package controller_test

import (
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/policy"
)

// known counts the VMs that exist now, in one cloud.
func (f *fleet) alive(in string) (n int) {
	for _, m := range f.machines() {
		if m.Cloud == in && m.Gone.IsZero() {
			n++
		}
	}
	return n
}

// TestStartWithoutACloud: the key of one cloud is missing at the start and comes later, as when something else in the pod writes it. The other
// cloud is served at once, with room for the VMs that may exist in the silent one, and nothing has to be started again.
func TestStartWithoutACloud(t *testing.T) {
	for _, test := range []struct {
		silent, other string
		label         string
		most          int
	}{{"aws", "google", "fleet", 3}, {"google", "aws", "release", 2}} {
		t.Run(test.silent, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t, nil)
				f.useAWS()
				f.settings.Repositories = nil
				f.serve("example/app", 0, "fleet", "release")
				f.profile("fleet", func(p *policy.Profile) { p.Slots = 1 })
				f.settings.Policy.MaxVMs, f.settings.Policy.MaxVMsIn = 5, map[string]int{"google": 3, "aws": 2}
				f.takeKey(test.silent, true)
				f.start()
				for i := range 6 {
					f.world.GitHub.Queue(fmt.Sprintf("job-%d", i), test.label, 20*time.Minute)
				}
				time.Sleep(20 * time.Second)
				if n := f.alive(test.other); n != test.most {
					t.Errorf("%d VMs in %s after 20 seconds, want %d", n, test.other, test.most)
				}
				time.Sleep(10 * time.Minute)
				s := f.status()
				if !s.Active || len(s.VMs) != test.most || s.AssumedHours == 0 || s.AssumedHours >= s.MaxVMHours {
					t.Errorf("active %v, %d VMs, %.1f hours assumed", s.Active, len(s.VMs), s.AssumedHours)
				}
				all := strings.Join(s.Obstacles(), "\n")
				for _, want := range []string{test.silent + " does not answer: ", "no such file", fmt.Sprintf("%d are counted for max_vms", 5-test.most), "has not said since the start"} {
					if !strings.Contains(all+s.HoursProblem, want) {
						t.Errorf("people are not told %q: %s", want, all)
					}
				}
				f.takeKey(test.silent, false)
				time.Sleep(3 * time.Minute)
				s = f.status()
				if s.AssumedHours != 0 || s.HoursProblem != "" || s.Clouds[0].Problem+s.Clouds[1].Problem != "" {
					t.Errorf("%.1f hours assumed: %s, clouds %+v", s.AssumedHours, s.HoursProblem, s.Clouds)
				}
				if test.silent == "aws" && f.alive("aws") != 2 {
					t.Errorf("%d VMs in the cloud that has come back, and jobs wait", f.alive("aws"))
				}
				f.succeeded(f.check(6, 3*time.Hour))
			})
		})
	}
}

// TestUnknownVMs: a controller starts while VMs work in a cloud that does not answer. They count for the limit, their jobs need no other VM, and
// they are taken over later.
func TestUnknownVMs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.useAWS()
		f.settings.Policy.MaxVMs, f.settings.Policy.MaxVMsIn = 4, map[string]int{"google": 3, "aws": 2}
		f.world.Google.Full = func(string, string, bool) bool { return true }
		stop := f.start()
		f.queue(4, 40*time.Minute)
		time.Sleep(5 * time.Minute)
		_ = stop()
		if n := f.alive("aws"); n != 2 {
			t.Fatalf("%d VMs at AWS", n)
		}
		f.world.Google.Lock()
		f.world.Google.Full = nil
		f.world.Google.Unlock()
		f.takeKey("aws", true)
		f.start()
		time.Sleep(5 * time.Minute)
		if n := f.alive("google"); n != 0 {
			t.Errorf("%d more VMs for jobs that run already", n)
		}
		f.queue(6, 10*time.Minute)
		time.Sleep(5 * time.Minute)
		if n := f.alive("google"); n != 2 {
			t.Errorf("%d VMs beside the 2 that nobody knows, want 2", n)
		}
		f.takeKey("aws", false)
		f.succeeded(f.check(10, 3*time.Hour))
	})
}

// TestKeyMissingLater: the key of a cloud is not valid for a while. No VM that could not even be asked for takes a place.
func TestKeyMissingLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.useAWS()
		f.alike()
		f.start()
		f.queue(2, 5*time.Minute)
		time.Sleep(time.Hour)
		for range 4 {
			f.takeKey("aws", true)
			f.queue(8, 10*time.Minute)
			time.Sleep(10 * time.Minute)
			s := f.status()
			if len(s.VMs) != f.alive("google")+f.alive("aws") || f.alive("google") == 0 {
				t.Errorf("%d VMs are counted, %d and %d exist", len(s.VMs), f.alive("google"), f.alive("aws"))
			}
			if !strings.Contains(strings.Join(s.Obstacles(), " "), "aws does not answer") {
				t.Errorf("nobody is told: %v", s.Obstacles())
			}
			f.takeKey("aws", false)
			time.Sleep(time.Hour)
		}
		f.succeeded(f.check(34, time.Hour))
	})
}

// TestTakenWhileSilent: a cloud takes a VM back while the controller cannot reach it, and answers again only after GitHub has called the job failed
// and the VM looks idle for long. The job is repeated all the same.
func TestTakenWhileSilent(t *testing.T) {
	for _, in := range []string{"google", "aws", "verda"} {
		t.Run(in, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t, nil)
				switch in {
				case "aws":
					f.useAWS()
					f.world.Google.Full = func(string, string, bool) bool { return true }
				case "verda":
					f.useVerda()
				}
				f.start()
				j := f.world.GitHub.Queue("test", "fleet", 30*time.Minute)
				time.Sleep(10 * time.Minute)
				f.takeKey(in, true)
				for _, m := range f.machines() {
					if m.Cloud == in && m.Gone.IsZero() {
						m.Vanish()
					}
				}
				time.Sleep(20 * time.Minute)
				f.takeKey(in, false)
				f.succeeded(f.check(1, 3*time.Hour))
				if j.Attempts != 2 {
					t.Errorf("%d attempts", j.Attempts)
				}
			})
		})
	}
}
