package simulate

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/policy"
)

var (
	noon     = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	fleet    = policy.Profile{Slots: 2, IdleTimeout: 5 * time.Minute, MaxAge: 12 * time.Hour}
	settings = policy.Settings{MaxVMs: 4, MaxVMHours: 100, Profiles: map[string]policy.Profile{"fleet": fleet}}
	queues   = []policy.Queue{{Repository: "example/app", Profile: "fleet"}}
)

func TestOneJob(t *testing.T) {
	r, err := Run(settings, nil, queues, DefaultDelays, []Job{{Queued: noon, Duration: 3 * time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	wait := DefaultDelays.Boot + DefaultDelays.Runner
	if r.VMs != 1 || r.Wait(1) != wait {
		t.Errorf("%d VMs, waited %s, want one and %s", r.VMs, r.Wait(1), wait)
	}
	// The end of the idle time is noticed at the next tick at the latest.
	least := wait + 3*time.Minute + fleet.IdleTimeout + DefaultDelays.Delete
	if r.VMTime < least || r.VMTime > least+tick {
		t.Errorf("the VM lived for %s, want %s and at most %s more", r.VMTime, least, tick)
	}
}

func TestReuseAndPacking(t *testing.T) {
	jobs := []Job{
		{Queued: noon, Duration: 5 * time.Minute}, {Queued: noon, Duration: 5 * time.Minute}, // one VM
		{Queued: noon.Add(8 * time.Minute), Duration: time.Minute}, // the same one, still warm
	}
	r, err := Run(settings, nil, queues, DefaultDelays, jobs)
	if err != nil {
		t.Fatal(err)
	}
	if r.VMs != 1 || r.Wait(0) != DefaultDelays.Runner {
		t.Errorf("%d VMs and a shortest wait of %s, want one and %s", r.VMs, r.Wait(0), DefaultDelays.Runner)
	}
}

func TestNoReuse(t *testing.T) {
	profile := fleet
	profile.Slots, profile.NoReuse = 1, true
	jobs := []Job{{Queued: noon, Duration: time.Minute}, {Queued: noon, Duration: time.Minute}, {Queued: noon.Add(4 * time.Minute), Duration: time.Minute}}
	r, err := Run(policy.Settings{MaxVMs: 4, MaxVMHours: 100, Profiles: map[string]policy.Profile{"fleet": profile}}, nil, queues, DefaultDelays, jobs)
	if err != nil {
		t.Fatal(err)
	}
	if r.VMs != 3 || r.Wait(0) != DefaultDelays.Boot+DefaultDelays.Runner {
		t.Errorf("%d VMs and a shortest wait of %s, want one for each of 3 jobs", r.VMs, r.Wait(0))
	}
}

// TestWaitForSlot has a short and a long job on one VM when another long one comes.
func TestWaitForSlot(t *testing.T) {
	jobs := []Job{
		{Queued: noon, Duration: 4 * time.Minute}, {Queued: noon, Duration: 30 * time.Minute},
		{Queued: noon.Add(2 * time.Minute), Duration: 30 * time.Minute},
	}
	for _, test := range []struct {
		wait    time.Duration
		vms     int
		longest time.Duration // about
	}{
		{0, 2, 72 * time.Second}, {time.Minute, 2, 132 * time.Second}, {10 * time.Minute, 1, 204 * time.Second}, {policy.Forever, 1, 204 * time.Second},
	} {
		profile := fleet
		profile.WaitForSlot = test.wait
		r, err := Run(policy.Settings{MaxVMs: 4, MaxVMHours: 100, Profiles: map[string]policy.Profile{"fleet": profile}}, nil, queues, DefaultDelays, jobs)
		if err != nil {
			t.Fatal(err)
		}
		if r.VMs != test.vms || r.Wait(1) < test.longest || r.Wait(1) > test.longest+tick {
			t.Errorf("wait %s: %d VMs and a longest wait of %s, want %d and about %s", test.wait, r.VMs, r.Wait(1), test.vms, test.longest)
		}
	}
}

// TestSizes has one tier with a small and a large VM: both come, and each gets as many jobs as it has slots.
func TestSizes(t *testing.T) {
	ways := []policy.Candidate{
		{ID: policy.CandidateID{Profile: "fleet", Index: 0}, Tier: 1}, {ID: policy.CandidateID{Profile: "fleet", Index: 1}, Tier: 1, Slots: 6},
	}
	var jobs []Job
	for i := range 40 {
		for range 6 {
			jobs = append(jobs, Job{Queued: noon.Add(time.Duration(i) * time.Hour), Duration: 10 * time.Minute})
		}
	}
	w := newWorld(settings, ways, queues, DefaultDelays, rand.New(rand.NewPCG(1, 2)))
	most := map[int]int{} // runners at once, by the slots of the VM
	w.check = func(state policy.State, d policy.Decision) error {
		for _, v := range state.VMs {
			most[v.Slots] = max(most[v.Slots], len(v.Runners))
		}
		return broken(settings, ways, state, d)
	}
	r, err := w.run(jobs)
	if err != nil {
		t.Fatal(err)
	}
	if len(most) != 2 || most[2] != 2 || most[6] != 6 || r.SlotTime <= 2*r.VMTime || r.SlotTime >= 6*r.VMTime {
		t.Errorf("runners at once %v, %s in VMs and %s in slots", most, r.VMTime, r.SlotTime)
	}
	if longest := DefaultDelays.Boot + DefaultDelays.Runner + tick; len(r.Waits) != len(jobs) || r.Wait(1) > longest {
		t.Errorf("%d jobs ran, and the longest wait was %s, want %s at most", len(r.Waits), r.Wait(1), longest)
	}
}

// TestByCost has a fast VM and a slow one that costs less, but not for each job.
func TestByCost(t *testing.T) {
	ways := []policy.Candidate{
		{ID: policy.CandidateID{Profile: "fleet", Index: 0}, Tier: 1, Price: 0.1, JobTime: 2}, {ID: policy.CandidateID{Profile: "fleet", Index: 1}, Tier: 2, Price: 0.15, JobTime: 0.5},
	}
	jobs := []Job{{Queued: noon, Duration: time.Hour}}
	profile := fleet
	var took [2]time.Duration
	for i, by := range []string{"", policy.ByCost} {
		profile.Choose.By = by
		r, err := Run(policy.Settings{MaxVMs: 1, MaxVMHours: 100, Profiles: map[string]policy.Profile{"fleet": profile}}, ways, queues, DefaultDelays, jobs)
		if err != nil {
			t.Fatal(err)
		}
		took[i] = r.JobTime
		if price := ways[i].Price; r.Cost < 0.999*price*r.VMTime.Hours() || r.Cost > 1.001*price*r.VMTime.Hours() {
			t.Errorf("%s in VMs cost %.3f, want %g for each hour", r.VMTime, r.Cost, price)
		}
	}
	if took != [2]time.Duration{2 * time.Hour, 30 * time.Minute} {
		t.Errorf("the job took %v", took)
	}
}

// TestRandom checks the promises of the design in many random worlds where a lot goes wrong.
func TestRandom(t *testing.T) {
	for seed := range uint64(300) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(seed, 0))
			s := policy.Settings{MaxVMs: 1 + random.IntN(5), MaxVMHours: 5 + 100*random.Float64(), Profiles: map[string]policy.Profile{}}
			if random.IntN(2) == 0 {
				s.SoftMaxVMs, s.SoftMaxWait = 1+random.IntN(s.MaxVMs), time.Duration(1+random.IntN(30))*time.Minute
			}
			var queues []policy.Queue
			var ways []policy.Candidate
			for i := range 1 + random.IntN(3) {
				name := fmt.Sprint("profile-", i)
				s.Profiles[name] = policy.Profile{
					Slots:       1 + random.IntN(4),
					IdleTimeout: time.Duration(1+random.IntN(10)) * time.Minute,
					MaxAge:      time.Duration(20+random.IntN(300)) * time.Minute,
					WaitForSlot: []time.Duration{0, 3 * time.Minute, 15 * time.Minute, policy.Forever}[random.IntN(4)],
					Choose:      policy.Choose{By: []string{"", policy.ByCost, policy.ByTime}[random.IntN(3)], Similar: 0.1},
				}
				for j := range 1 + random.IntN(4) { // similar VMs or not, of the same size or not
					ways = append(ways, policy.Candidate{ID: policy.CandidateID{Profile: name, Index: j}, Tier: 1 + j/2, Slots: random.IntN(5), Price: float64(random.IntN(4)) / 10})
				}
				for range 1 + random.IntN(3) {
					queues = append(queues, policy.Queue{Profile: name, Priority: random.IntN(3)})
				}
			}
			if seed%2 > 0 { // clouds with limits of their own
				s.MaxVMsIn = map[string]int{"a": 1 + random.IntN(s.MaxVMs), "b": 1 + random.IntN(s.MaxVMs)}
				for i := range ways {
					ways[i].Cloud = []string{"a", "b", "c"}[random.IntN(3)]
				}
			}
			w := newWorld(s, ways, queues, DefaultDelays, random)
			if seed%3 > 0 {
				w.faults = faults{noCapacity: 0.3, noBoot: 0.1, lost: 0.01, breaks: 0.01}
			}
			var jobs []Job
			at := noon
			for range 1 + random.IntN(150) {
				if random.IntN(4) == 0 {
					at = at.Add(time.Duration(random.IntN(3600)) * time.Second)
				}
				jobs = append(jobs, Job{at, time.Duration(1+random.IntN(900)) * time.Second, random.IntN(len(queues))})
			}
			w.check = func(state policy.State, d policy.Decision) error { return broken(s, ways, state, d) }
			r, err := w.run(jobs)
			if err != nil {
				t.Fatal(err)
			}
			if len(w.vms) > 0 {
				t.Errorf("%d VMs left at the end", len(w.vms))
			}
			for i, q := range w.queues {
				if len(q.jobs) > 0 || q.running > 0 || q.lost > 0 {
					t.Errorf("queue %d at the end: %d waiting, %d running and %d lost jobs", i, len(q.jobs), q.running, q.lost)
				}
			}
			if len(r.Waits) < len(jobs) {
				t.Errorf("%d of %d jobs got a runner", len(r.Waits), len(jobs))
			}
		})
	}
}

// broken says which promise a decision breaks.
func broken(s policy.Settings, ways []policy.Candidate, state policy.State, d policy.Decision) error {
	if n := len(state.VMs) + len(d.Create); n > s.MaxVMs {
		return fmt.Errorf("%d VMs, only %d are allowed", n, s.MaxVMs)
	}
	in := map[string]int{}
	for _, v := range state.VMs {
		in[v.Cloud]++
	}
	for _, a := range d.Create {
		in[ways[slices.IndexFunc(ways, func(c policy.Candidate) bool { return c.ID == a.Candidate })].Cloud]++
	}
	for cloud, most := range s.MaxVMsIn {
		if in[cloud] > most {
			return fmt.Errorf("%d VMs in cloud %s, only %d are allowed", in[cloud], cloud, most)
		}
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
		age, maxAge := state.Now.Sub(v.Created), s.Profiles[v.Profile].MaxAge
		for _, a := range d.Start {
			if a.VM == v.Name && (v.Phase != policy.Ready || age >= maxAge || state.Queues[a.Queue].Profile != v.Profile) {
				return fmt.Errorf("a runner for %s, which must not get one", v.Name)
			}
		}
		for _, a := range d.Delete {
			if a.VM == v.Name && busy > 0 {
				return fmt.Errorf("%s is deleted with %d jobs", v.Name, busy)
			}
		}
		// The longest job takes 15 minutes, and a runner without a job may still get one.
		if limit := maxAge + 40*time.Minute; age > limit {
			return fmt.Errorf("%s is %s old", v.Name, age)
		}
	}
	for _, a := range d.Start {
		runners[a.VM]++
		i := slices.IndexFunc(state.VMs, func(v policy.VM) bool { return v.Name == a.VM })
		if n := runners[a.VM]; n > state.VMs[i].Slots {
			return fmt.Errorf("%d runners on %s", n, a.VM)
		}
	}
	for _, a := range d.Stop {
		for _, v := range state.VMs {
			if slices.ContainsFunc(v.Runners, func(r policy.Runner) bool { return r.Name == a.Runner && r.Busy }) {
				return fmt.Errorf("runner %s is stopped with a job", a.Runner)
			}
		}
	}
	return nil
}

// TestSharing has two profiles that never have enough: 40 jobs of 10 minutes each, for one VM or for three.
func TestSharing(t *testing.T) {
	for _, test := range []struct {
		name     string
		vms      int
		priority int // of the first queue
		most     float64
		least    float64 // share of the first queue in the jobs of the first two hours
	}{
		{"one VM in turn", 1, 0, 0.7, 0.3},
		{"three VMs", 3, 0, 0.7, 0.3},
		{"priority", 1, 1, 1, 0.99},
		{"priority with three VMs", 3, 1, 1, 0.99},
	} {
		t.Run(test.name, func(t *testing.T) {
			profile := policy.Profile{Slots: 1, IdleTimeout: 5 * time.Minute, MaxAge: 12 * time.Hour}
			s := policy.Settings{MaxVMs: test.vms, MaxVMHours: 1000, Profiles: map[string]policy.Profile{"a": profile, "b": profile}}
			w := newWorld(s, nil, []policy.Queue{{Profile: "a", Priority: test.priority}, {Profile: "b"}}, DefaultDelays, rand.New(rand.NewPCG(1, 2)))
			var jobs []Job
			for i := range 80 {
				jobs = append(jobs, Job{noon, 10 * time.Minute, i % 2})
			}
			busy := [2]int{} // decisions
			w.check = func(state policy.State, _ policy.Decision) error {
				for _, v := range state.VMs {
					for _, r := range v.Runners {
						if r.Busy && r.Started.Before(noon.Add(2*time.Hour)) {
							busy[r.Queue]++
						}
					}
				}
				return nil
			}
			r, err := w.run(jobs)
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Waits) != 80 {
				t.Errorf("%d jobs ran", len(r.Waits))
			}
			share := float64(busy[0]) / float64(busy[0]+busy[1])
			if share > test.most || share < test.least {
				t.Errorf("the first queue had %.2f of the time, want %.2f to %.2f", share, test.least, test.most)
			}
			t.Logf("share %.2f, %d VMs", share, r.VMs)
		})
	}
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
