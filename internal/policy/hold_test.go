package policy

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// TestWaitForSlot has jobs that would not fill a new VM. They wait for a slot only while there is a VM that will have one.
func TestWaitForSlot(t *testing.T) {
	const hour = time.Hour
	other := func(v VM) VM { v.Profile = "release"; return v }
	full := machine("a", Ready, hour, busy, busy)
	for _, test := range []struct {
		name    string
		limit   time.Duration
		waited  time.Duration
		queues  []int // jobs without a runner; queue 0 also has those that run
		vms     []VM
		created int
		held    []int
	}{
		{"the first VM comes at once", Forever, 0, []int{1}, nil, 1, []int{0}},
		{"one job waits", Forever, 0, []int{1}, []VM{full}, 0, []int{1}},
		{"without the setting it does not", 0, 0, []int{1}, []VM{full}, 1, []int{0}},
		{"two fill a VM", Forever, 0, []int{2}, []VM{full}, 1, []int{0}},
		{"two of different repositories too", Forever, 0, []int{1, 1}, []VM{full}, 1, []int{0, 0}},
		{"the third waits", Forever, 0, []int{3}, []VM{full}, 1, []int{1}},
		{"the third waits for the first VM", Forever, 0, []int{3}, nil, 1, []int{1}},
		{"not long enough", 10 * time.Minute, 10*time.Minute - 1, []int{1}, []VM{full}, 0, []int{1}},
		{"long enough", 10 * time.Minute, 10 * time.Minute, []int{1}, []VM{full}, 1, []int{0}},
		{"forever is long", Forever, 1000 * hour, []int{1}, []VM{full}, 0, []int{1}},
		{"a VM that starts will have room", Forever, 0, []int{3}, []VM{machine("a", Starting, 0)}, 0, []int{1}},
		{"a VM that does not start will not", Forever, 0, []int{1}, []VM{machine("a", Starting, StartTimeout)}, 1, []int{0}},
		{"nor one that is too old", Forever, 0, []int{1}, []VM{machine("a", Ready, 12*hour, busy, busy)}, 1, []int{0}},
		{"nor a broken one", Forever, 0, []int{1}, []VM{machine("a", Broken, hour, busy, busy)}, 1, []int{0}},
		{"nor one that is being deleted", Forever, 0, []int{1}, []VM{machine("a", Deleting, hour)}, 1, []int{0}},
		{"nor one of another variant", Forever, 0, []int{1}, []VM{func() VM { v := full; v.Variant = "old"; return v }()}, 1, []int{0}},
		{"nor one of another profile", Forever, 0, []int{1}, []VM{other(full)}, 1, []int{0}},
	} {
		t.Run(test.name, func(t *testing.T) {
			profile := fleet
			profile.WaitForSlot = test.limit
			s := Settings{MaxVMs: 4, MaxVMHours: 100, Profiles: map[string]Profile{"fleet": profile, "release": fleet}}
			now := State{Now: noon, VMs: test.vms, Candidates: []Candidate{{ID: CandidateID{Profile: "fleet"}}}}
			for i, n := range test.queues {
				q := Queue{Profile: "fleet", Wanted: n, Backlog: Backlog{Since: slices.Repeat([]time.Time{ago(test.waited)}, n)}}
				for _, v := range test.vms {
					if i == 0 && v.Phase != Deleting {
						q.Wanted += len(v.Runners)
					}
				}
				now.Queues = append(now.Queues, q)
			}
			d := Decide(s, now)
			if len(d.Create) != test.created || !slices.Equal(d.Held, test.held) {
				t.Errorf("created %d and held %v, want %d and %v", len(d.Create), d.Held, test.created, test.held)
			}
		})
	}
}

// TestSoftLimit has a soft limit of 2 VMs and 15 minutes, below max_vms of 4.
func TestSoftLimit(t *testing.T) {
	const hour = time.Hour
	full := func(name string) VM { return machine(name, Ready, hour, busy, busy) }
	other := func(v VM) VM { v.Profile = "release"; return v }
	old := func(v VM) VM { v.Variant = "old"; return v }
	for _, test := range []struct {
		name    string
		waited  []time.Duration // of each job without a runner
		vms     []VM
		created int
		soft    int
	}{
		{"below it as ever", []time.Duration{0, 0, 0, 0}, nil, 2, 0},
		{"at the limit the others wait", []time.Duration{0, 0, 0, 0, 0}, nil, 2, 1},
		{"not long enough", []time.Duration{14 * time.Minute, 0}, []VM{full("a"), full("b")}, 0, 2},
		{"one for a job that waited, and the next one fits too", []time.Duration{15 * time.Minute, 0}, []VM{full("a"), full("b")}, 1, 0},
		{"but not for the third", []time.Duration{15 * time.Minute, 0, 0}, []VM{full("a"), full("b")}, 1, 1},
		{"many that waited", slices.Repeat([]time.Duration{hour}, 9), []VM{full("a"), full("b")}, 2, 0},
		{"VMs that go count", []time.Duration{0}, []VM{full("a"), machine("b", Deleting, hour)}, 0, 1},
		{"VMs of another profile do not count", []time.Duration{0, 0, 0, 0, 0}, []VM{other(full("a")), other(full("b"))}, 2, 1},
		{"those that are too old are no reason to wait", []time.Duration{0}, []VM{machine("a", Ready, 12*hour, busy, busy), machine("b", Ready, 12*hour, busy, busy)}, 1, 0},
		{"nor do those of another variant", []time.Duration{0, 0}, []VM{old(full("a")), old(full("b"))}, 1, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			q := Queue{Profile: "fleet", Wanted: len(test.waited)}
			for _, w := range test.waited {
				q.Backlog.Since = append(q.Backlog.Since, ago(w))
			}
			for _, v := range test.vms {
				q.Wanted += len(v.Runners)
			}
			s := settings
			s.SoftMaxVMs, s.SoftMaxWait = 2, 15*time.Minute
			d := Decide(s, State{Now: noon, VMs: test.vms, Queues: []Queue{q}, Candidates: []Candidate{{ID: CandidateID{Profile: "fleet"}}}})
			if len(d.Create) != test.created || d.Soft[0] != test.soft {
				t.Errorf("created %d, and %d wait, want %d and %d", len(d.Create), d.Soft[0], test.created, test.soft)
			}
			if d.Capacity[0] < everyJob {
				t.Errorf("GitHub keeps jobs back above %d", d.Capacity[0])
			}
		})
	}
}

// TestSoftLimitOfVariants has a fleet whose variants have limits of their own.
func TestSoftLimitOfVariants(t *testing.T) {
	s := Settings{MaxVMs: 8, MaxVMHours: 100, SoftMaxVMs: 1, SoftMaxWait: 15 * time.Minute, Profiles: map[string]Profile{"fleet": {
		IdleTimeout: 5 * time.Minute, MaxAge: 12 * time.Hour, Default: "cheap", Variants: map[string]Variant{
			"cheap": {Slots: 2}, "fast": {Slots: 2, Soft: SoftLimit{MaxVMs: new(3), MaxWait: new(5 * time.Minute)}}, "free": {Slots: 2, Soft: SoftLimit{MaxVMs: new(0)}},
		},
	}}}
	ways := []Candidate{{ID: CandidateID{"fleet", "cheap", 0}}, {ID: CandidateID{"fleet", "fast", 0}}, {ID: CandidateID{"fleet", "free", 0}}}
	of := func(variant string, n int) (vms []VM) {
		for i := range n {
			v := machine(fmt.Sprint(variant, i), Ready, time.Hour, busy, busy)
			v.Variant = variant
			vms = append(vms, v)
		}
		return vms
	}
	for _, test := range []struct {
		name, chosen string
		unknown      bool
		waited       time.Duration
		vms          []VM
		created      int
	}{
		{"the limit for all", "", false, 0, of("cheap", 1), 0},
		{"and its wait", "", false, 15 * time.Minute, of("cheap", 1), 1},
		{"its own is higher", "fast", false, 0, of("fast", 2), 1},
		{"at its own", "fast", false, 0, of("fast", 3), 0},
		{"its own wait", "fast", false, 5 * time.Minute, of("fast", 3), 1},
		{"after a switch the VMs of before do not count", "fast", false, 0, slices.Concat(of("cheap", 3), of("fast", 2)), 1},
		{"none of its own", "free", false, 0, of("free", 5), 1},
		{"nobody knows yet what was chosen", "", true, 0, of("fast", 1), 0},
	} {
		q := Queue{Profile: "fleet", Wanted: 2*len(test.vms) + 1, Backlog: Backlog{Since: []time.Time{ago(test.waited)}}}
		d := Decide(s, State{
			Now: noon, VMs: test.vms, Queues: []Queue{q}, Candidates: ways, Choices: map[string]Choice{"fleet": {Variant: test.chosen}}, ChoicesUnknown: test.unknown,
		})
		if len(d.Create) != test.created || d.Soft[0] != 1-test.created {
			t.Errorf("%s: created %d, and %d wait", test.name, len(d.Create), d.Soft[0])
		}
	}
}

func TestBacklog(t *testing.T) {
	at := func(b Backlog) string {
		var all []string
		for _, s := range b.Since {
			all = append(all, fmt.Sprint(noon.Sub(s).Minutes()))
		}
		return fmt.Sprint(all)
	}
	old := Backlog{Since: []time.Time{ago(9 * time.Minute), ago(4 * time.Minute)}}
	if got := at(old.grow(3, noon)); got != "[9 4 0]" {
		t.Errorf("one more job: %s", got)
	}
	none := old.grow(0, noon.Add(-30*time.Second))
	if got := at(none.grow(1, noon)); got != "[9]" {
		t.Errorf("GitHub withdrew the jobs and assigned one again: %s", got)
	}
	if got := at(none.grow(2, noon.Add(time.Hour))); got != "[-60 -60]" {
		t.Errorf("new jobs much later: %s", got)
	}

	// A new controller hears from GitHub how long the jobs have waited. Two of four have a runner, and a fifth is not assigned yet.
	minutes := func(all ...int) (since []time.Time) {
		for _, m := range all {
			since = append(since, ago(time.Duration(m)*time.Minute))
		}
		return since
	}
	for _, test := range []struct {
		queued  []time.Time
		waiting int
		want    string
	}{
		{nil, 4, "[9 4]"},
		{minutes(30, 20, 12, 11, 2), 4, "[12 11]"},
		{minutes(30, 20, 5, 3), 4, "[9 4]"},
		{minutes(30), 4, "[9 4]"},
		{minutes(30, 20, 12), 4, "[12 4]"},
		{minutes(30, 20), 2, "[30 20]"},
	} {
		if got := at(old.grow(2, noon).queued(test.queued, test.waiting)); got != test.want {
			t.Errorf("%v of %d: %s, want %s", test.queued, test.waiting, got, test.want)
		}
	}

	// The job that gets the free slot is the oldest one, and only the other goes on waiting.
	profile := fleet
	profile.WaitForSlot = 10 * time.Minute
	d := Decide(Settings{MaxVMs: 4, MaxVMHours: 100, Profiles: map[string]Profile{"fleet": profile}}, State{
		Now: noon, VMs: []VM{machine("a", Ready, time.Hour, busy)}, Candidates: []Candidate{{ID: CandidateID{Profile: "fleet"}}},
		Queues: []Queue{{Profile: "fleet", Wanted: 3, Backlog: Backlog{Since: []time.Time{ago(15 * time.Minute), ago(4 * time.Minute)}}}},
	})
	if len(d.Start) != 1 || len(d.Create) != 0 || at(d.Backlog[0]) != "[4]" {
		t.Errorf("got %+v", d)
	}
}
