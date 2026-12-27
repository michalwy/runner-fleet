package controller_test

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/controller"
	"github.com/michalwy/runner-fleet/internal/policy"
)

// TestSizesAtVerda has a kind of VM at Verda for 4 jobs and one at Google for 2.
func TestSizesAtVerda(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.useVerda()
		own := f.settings.Profiles["fleet"][""].Candidates
		own[0].Slots, own[0].Limits = 4, &cloud.JobLimits{Memory: 7 << 30, DockerMemory: 4 << 30}
		f.settings.Policy.MaxVMsIn = map[string]int{"verda": 1}
		f.start()
		f.queue(6, 20*time.Minute)
		time.Sleep(5 * time.Minute)
		slots := map[string]int{}
		for _, v := range f.status().VMs {
			slots[v.Cloud] += v.Slots
			if v.Busy() != v.Slots {
				t.Errorf("%s has %d jobs in %d slots", v.Name, v.Busy(), v.Slots)
			}
		}
		if len(f.machines()) != 2 || slots["verda"] != 4 || slots["google"] != 2 {
			t.Errorf("slots %v on %d VMs", slots, len(f.machines()))
		}
		f.succeeded(f.check(6, time.Hour))
	})
}

// TestTakenAtVerda: Verda takes VMs back without a word, once while the controller looks and once while none runs. Both times the jobs are repeated.
func TestTakenAtVerda(t *testing.T) {
	for _, watched := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			f := newFleet(t, nil)
			f.useVerda()
			stop := f.start()
			j := f.world.GitHub.Queue("test", "fleet", 10*time.Minute)
			time.Sleep(5 * time.Minute)
			if !watched {
				_ = stop()
			}
			f.world.Verda.All()[0].Vanish()
			if !watched {
				time.Sleep(30 * time.Minute)
				f.start()
			}
			f.succeeded(f.check(1, 2*time.Hour))
			if j.Attempts != 2 {
				t.Errorf("watched %v: %d attempts", watched, j.Attempts)
			}
			if s := f.status(); s.HoursProblem != "" || s.VMHours == 0 {
				t.Errorf("watched %v: %.2f hours, %s", watched, s.VMHours, s.HoursProblem)
			}
		})
	}
}

// TestVerdaDoesNotBlock: Verda does not answer, has no money, no guard, no stock or no bundle. The jobs run elsewhere, and people are told why.
func TestVerdaDoesNotBlock(t *testing.T) {
	for name, trouble := range map[string]func(f *fleet){
		"silent":    func(f *fleet) { f.world.Verda.Silent = true },
		"no key":    func(f *fleet) { f.takeKey("verda", true) },
		"poor":      func(f *fleet) { f.world.Verda.Balance = 9 },
		"unguarded": func(f *fleet) { f.verda.GuardWithin = time.Hour },
		"no room":   func(f *fleet) { f.world.Verda.Full = func(string, string, bool) bool { return true } },
		"too late":  func(f *fleet) { f.world.Verda.Taken = func(string, string, bool) bool { return true } },
		"no bundle": func(f *fleet) { f.world.Verda.RemoveObject("runner-fleet/bundle/tools.tar") },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFleet(t, nil)
				f.useVerda()
				f.settings.Policy.MaxVMsIn = map[string]int{"google": 3, "verda": 1}
				trouble(f)
				f.start()
				f.queue(2, 5*time.Minute)
				time.Sleep(6 * time.Minute)
				if name == "silent" && !strings.Contains(strings.Join(f.status().Obstacles(), " "), "verda does not answer") {
					t.Errorf("people are not told: %v", f.status().Obstacles())
				}
				f.world.Verda.Lock()
				f.world.Verda.Silent = false
				f.world.Verda.Unlock()
				f.succeeded(f.check(2, time.Hour))
				if n := len(f.world.Verda.All()); n > 0 {
					t.Errorf("%d VMs at Verda", n)
				}
			})
		})
	}
}

// TestSlowStart: a VM at Verda installs itself first, and has more time for it than those with an image.
func TestSlowStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.useVerda()
		own := f.settings.Profiles["fleet"][""]
		own.Candidates = own.Candidates[:1]
		f.settings.Profiles["fleet"] = controller.Profile{"": own}
		f.noBoot = func() bool { return true }
		f.start()
		f.queue(1, time.Minute)
		time.Sleep(9 * time.Minute)
		if n := len(f.world.Verda.All()); n != 1 || f.alive("verda") != 1 {
			t.Errorf("%d VMs after 9 minutes, %d exist", n, f.alive("verda"))
		}
		f.mu.Lock()
		f.noBoot = nil
		f.mu.Unlock()
		time.Sleep(3 * time.Minute)
		if f.world.Verda.All()[0].Gone.IsZero() {
			t.Error("the VM that never started is still there after 12 minutes")
		}
		f.succeeded(f.check(1, time.Hour))
	})
}

// TestOldVMAtVerda: the controller ends a VM that is too old there like anywhere else.
func TestOldVMAtVerda(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		f.useVerda()
		f.profile("fleet", func(p *policy.Profile) { p.MaxAge = 30 * time.Minute })
		f.start()
		for range 8 {
			f.queue(1, 9*time.Minute)
			time.Sleep(10 * time.Minute)
		}
		f.succeeded(f.check(8, time.Hour))
		if n := len(f.world.Verda.All()); n < 2 {
			t.Errorf("only %d VMs in 80 minutes", n)
		}
	})
}
