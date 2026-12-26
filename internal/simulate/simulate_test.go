package simulate

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/policy"
)

var (
	noon     = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	settings = policy.Settings{Slots: 2, MaxVMs: 4, MaxVMHours: 100, IdleTimeout: 5 * time.Minute, MaxAge: 12 * time.Hour}
)

func TestOneJob(t *testing.T) {
	r, err := Run(settings, DefaultDelays, []Job{{noon, 3 * time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	wait := DefaultDelays.Boot + DefaultDelays.Runner
	if r.VMs != 1 || r.Wait(1) != wait {
		t.Errorf("%d VMs, waited %s, want one and %s", r.VMs, r.Wait(1), wait)
	}
	// The end of the idle time is noticed at the next tick at the latest.
	least := wait + 3*time.Minute + settings.IdleTimeout + DefaultDelays.Delete
	if r.VMTime < least || r.VMTime > least+tick {
		t.Errorf("the VM lived for %s, want %s and at most %s more", r.VMTime, least, tick)
	}
}

func TestReuseAndPacking(t *testing.T) {
	jobs := []Job{
		{noon, 5 * time.Minute}, {noon, 5 * time.Minute}, // one VM
		{noon.Add(8 * time.Minute), time.Minute}, // the same one, still warm
	}
	r, err := Run(settings, DefaultDelays, jobs)
	if err != nil {
		t.Fatal(err)
	}
	if r.VMs != 1 || r.Wait(0) != DefaultDelays.Runner {
		t.Errorf("%d VMs and a shortest wait of %s, want one and %s", r.VMs, r.Wait(0), DefaultDelays.Runner)
	}
}

// TestRandom checks the promises of the design in many random worlds where a lot goes wrong.
func TestRandom(t *testing.T) {
	for seed := range uint64(300) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(seed, 0))
			s := policy.Settings{
				Slots: 1 + random.IntN(4), MaxVMs: 1 + random.IntN(5), MaxVMHours: 5 + 100*random.Float64(),
				IdleTimeout: time.Duration(1+random.IntN(10)) * time.Minute,
				MaxAge:      time.Duration(20+random.IntN(300)) * time.Minute,
			}
			w := &world{settings: s, delays: DefaultDelays, random: random, blocked: make([]time.Time, 1)}
			if seed%3 > 0 {
				w.faults = faults{noCapacity: 0.3, noBoot: 0.1, lost: 0.01, breaks: 0.01}
			}
			var jobs []Job
			at := noon
			for range 1 + random.IntN(150) {
				if random.IntN(4) == 0 {
					at = at.Add(time.Duration(random.IntN(3600)) * time.Second)
				}
				jobs = append(jobs, Job{at, time.Duration(1+random.IntN(900)) * time.Second})
			}
			w.check = func(state policy.State, d policy.Decision) error { return broken(s, state, d) }
			r, err := w.run(jobs)
			if err != nil {
				t.Fatal(err)
			}
			if len(w.vms) > 0 || len(w.queue) > 0 || w.running > 0 || w.lost > 0 {
				t.Errorf("left at the end: %d VMs, %d waiting and %d running jobs", len(w.vms), len(w.queue), w.running)
			}
			if len(r.Waits) < len(jobs) {
				t.Errorf("%d of %d jobs got a runner", len(r.Waits), len(jobs))
			}
		})
	}
}

// broken says which promise a decision breaks.
func broken(s policy.Settings, state policy.State, d policy.Decision) error {
	if n := len(state.VMs) + len(d.Create); n > s.MaxVMs {
		return fmt.Errorf("%d VMs, only %d are allowed", n, s.MaxVMs)
	}
	if len(d.Create) > 0 && state.VMHours >= s.MaxVMHours {
		return fmt.Errorf("a new VM after %.1f VM hours, only %.1f are allowed", state.VMHours, s.MaxVMHours)
	}
	runners := map[string]int{}
	for _, v := range state.VMs {
		busy := 0
		for _, r := range v.Runners {
			if r.Busy {
				busy++
			}
		}
		runners[v.Name] = len(v.Runners)
		age := state.Now.Sub(v.Created)
		for _, a := range d.Start {
			if a.VM == v.Name && (v.Phase != policy.Ready || age >= s.MaxAge) {
				return fmt.Errorf("a runner for %s, which must not get one", v.Name)
			}
		}
		for _, a := range d.Delete {
			if a.VM == v.Name && busy > 0 {
				return fmt.Errorf("%s is deleted with %d jobs", v.Name, busy)
			}
		}
		// The longest job takes 15 minutes, and a runner without a job may still get one.
		if limit := s.MaxAge + 40*time.Minute; age > limit {
			return fmt.Errorf("%s is %s old", v.Name, age)
		}
	}
	for _, a := range d.Start {
		if runners[a.VM]++; runners[a.VM] > s.Slots {
			return fmt.Errorf("%d runners on %s", runners[a.VM], a.VM)
		}
	}
	return nil
}

func TestReadJobs(t *testing.T) {
	jobs, err := ReadJobs(strings.NewReader("queued,seconds\n2026-12-01T12:05:00Z,60\n2026-12-01T12:00:00Z,90.5\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 || !jobs[0].Queued.Equal(noon) || jobs[0].Duration != 90500*time.Millisecond {
		t.Errorf("read wrongly: %v", jobs)
	}
	for _, text := range []string{"", "a,b\n", "queued,seconds\nyesterday,60\n", "queued,seconds\n2026-12-01T12:05:00Z,-1\n"} {
		if _, err := ReadJobs(strings.NewReader(text)); err == nil {
			t.Errorf("no error for %q", text)
		}
	}
}
