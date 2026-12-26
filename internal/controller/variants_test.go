package controller_test

import (
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/controller"
	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/status"
)

// variants gives the profile fleet two variants: what it had is cheap, the default, and fast has one slot on a larger VM.
func (f *fleet) variants(chosen func() (variant string, known bool)) {
	f.profile("fleet", func(p *policy.Profile) {
		p.Variants, p.Default = map[string]policy.Variant{"cheap": {Slots: p.Slots}, "fast": {Slots: 1}}, "cheap"
	})
	own := f.settings.Profiles["fleet"]
	f.settings.Profiles["fleet"] = controller.Profile{"cheap": own[""], "fast": {
		Limits:     cloud.JobLimits{Memory: 24 << 30},
		Candidates: []controller.Candidate{{Tier: 1, Machine: cloud.Machine{Cloud: "google", Type: "c4d-standard-8", Zone: "europe-west1-c", DiskType: "hyperdisk-balanced"}}},
	}}
	f.settings.Choices = func() (map[string]policy.Choice, bool) {
		variant, known := chosen()
		if !known {
			return nil, false
		}
		return map[string]policy.Choice{"fleet": {Variant: variant}}, known
	}
}

func (f *fleet) tell() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.last.Tell()
}

func TestSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		var active atomic.Value
		active.Store("")
		f.variants(func() (string, bool) { return active.Load().(string), true })
		choose := func(variant string) { active.Store(variant); f.tell() }
		living := func() (all [2]int) { // cheap, fast; they are in different zones
			for _, vm := range f.world.Google.VMs() {
				if strings.HasPrefix(vm, "europe-west1-c/") {
					all[1]++
				} else {
					all[0]++
				}
			}
			return all
		}
		stop := f.start()
		f.queue(3, 20*time.Minute) // on two VMs, so one slot is free
		time.Sleep(4 * time.Minute)
		if got := living(); got != [2]int{2, 0} {
			t.Fatalf("before the switch: %v", got)
		}

		choose("fast")
		f.queue(1, 10*time.Minute)
		time.Sleep(4 * time.Minute)
		if got := living(); got != [2]int{2, 1} {
			t.Errorf("the new job needs a fast VM, though an old one has room: %v", got)
		}
		s := f.status()
		if p := s.Profiles[0]; p.Name != "fleet" || p.Active != "fast" || p.Default != "cheap" || len(p.Variants) != 2 ||
			p.Variants[0].VMHours <= p.Variants[1].VMHours || p.Variants[1].VMHours == 0 || p.Problem != "" {
			t.Errorf("profile %+v", p)
		}
		for _, v := range s.VMs {
			if v.State != status.Ready || (v.Variant == "cheap") != (v.Drained == "variant fast is active") {
				t.Errorf("VM %+v", v)
			}
		}

		// Another controller learns from the labels what is what.
		_ = stop()
		f.start()
		time.Sleep(2 * time.Minute)
		if got := living(); got != [2]int{2, 1} {
			t.Errorf("after a restart: %v", got)
		}
		if p := f.status().Profiles[0]; p.Active != "fast" || p.Variants[0].VMHours == 0 {
			t.Errorf("after a restart: %+v", p)
		}

		// Back: the old VMs work again.
		choose("cheap")
		f.queue(1, 5*time.Minute)
		time.Sleep(3 * time.Minute)
		if got := living(); got != [2]int{2, 1} {
			t.Errorf("after the switch back: %v", got)
		}
		if n := f.status().Queues[0].Waiting; n != 0 {
			t.Errorf("%d jobs wait, but an old VM has room", n)
		}
		time.Sleep(8 * time.Minute)
		if got := living(); got[1] != 0 {
			t.Errorf("the fast VM is still there after its job: %v", got)
		}
		f.succeeded(f.check(5, time.Hour))
	})
}

// TestChoiceNotKnown has a store that does not answer at the start of a controller.
func TestChoiceNotKnown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(t, nil)
		var known atomic.Bool
		known.Store(true)
		f.variants(func() (string, bool) { return "fast", known.Load() })
		stop := f.start()
		f.queue(1, 20*time.Minute)
		time.Sleep(4 * time.Minute)
		_ = stop()
		known.Store(false)
		f.start()
		time.Sleep(time.Minute)
		s := f.status()
		if len(s.VMs) != 1 || s.VMs[0].Variant != "fast" || s.VMs[0].Drained != "" || s.Profiles[0].Active != "cheap" || s.Profiles[0].Problem == "" {
			t.Errorf("status %+v", s)
		}
		f.queue(1, time.Minute)
		time.Sleep(4 * time.Minute)
		if all := f.world.Google.All(); len(all) != 2 || all[1].Type != "n4d-standard-4" {
			t.Errorf("a job must not wait for the store: %d VMs", len(all))
		}
		f.succeeded(f.check(2, time.Hour))
	})
}
