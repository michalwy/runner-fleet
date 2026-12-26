package policy

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

var (
	noon     = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	fleet    = Profile{Slots: 2, IdleTimeout: 5 * time.Minute, MaxAge: 12 * time.Hour}
	settings = Settings{MaxVMs: 4, MaxVMHours: 100, Profiles: map[string]Profile{"fleet": fleet, "release": {
		Slots: 1, IdleTimeout: 2 * time.Minute, MaxAge: 12 * time.Hour,
	}}}
)

func ago(d time.Duration) time.Time { return noon.Add(-d) }

func machine(name string, phase Phase, age time.Duration, runners ...Runner) VM {
	return VM{Name: name, Profile: "fleet", Slots: 2, Phase: phase, Created: ago(age), IdleSince: ago(time.Minute), Runners: runners}
}

func idleFor(d time.Duration, v VM) VM {
	v.IdleSince = ago(d)
	return v
}

var (
	busy  = Runner{Started: ago(time.Hour), Busy: true}
	fresh = Runner{Started: ago(10 * time.Second)}
	stuck = Runner{Started: ago(RunnerTimeout)}
)

// TestDecide has one repository and one profile.
func TestDecide(t *testing.T) {
	const hour = time.Hour
	type state struct {
		Wanted, Lost int
		VMs          []VM
		VMHours      float64
		Assumed      float64
		Blocked      []time.Time
	}
	type want struct {
		start    []string
		create   []int
		delete   []string
		capacity int
	}
	for _, test := range []struct {
		name  string
		state state
		want  want
	}{
		{"nothing to do", state{}, want{capacity: 8}},
		{"from zero", state{Wanted: 3}, want{create: []int{0, 0}, capacity: 8}},
		{"never above max_vms", state{Wanted: 30}, want{create: []int{0, 0, 0, 0}, capacity: 8}},
		{"VMs that go count for max_vms", state{Wanted: 30, VMs: []VM{
			machine("a", Deleting, hour), machine("b", Deleting, hour), machine("c", Starting, 0),
		}}, want{create: []int{0}, capacity: 8}},
		{"a starting VM serves two", state{Wanted: 2, VMs: []VM{machine("a", Starting, time.Minute)}}, want{capacity: 8}},
		{"the third needs one more", state{Wanted: 3, VMs: []VM{machine("a", Starting, time.Minute)}}, want{create: []int{0}, capacity: 8}},
		{"the fullest first", state{Wanted: 2, VMs: []VM{machine("a", Ready, hour), machine("b", Ready, hour, busy)}},
			want{start: []string{"b"}, capacity: 8}},
		{"then the next", state{Wanted: 4, VMs: []VM{machine("a", Ready, hour), machine("b", Ready, hour, busy)}},
			want{start: []string{"b", "a", "a"}, capacity: 8}},
		{"runners that already wait are enough", state{Wanted: 2, VMs: []VM{machine("a", Ready, hour, fresh, fresh)}}, want{capacity: 8}},
		{"an old VM gets nothing", state{Wanted: 2, VMs: []VM{machine("a", Ready, 12*hour, busy)}}, want{create: []int{0}, capacity: 8}},
		{"an old VM without a job goes at once", state{VMs: []VM{machine("a", Ready, 12*hour)}}, want{delete: []string{"a"}, capacity: 8}},
		{"idle, but not long enough", state{VMs: []VM{idleFor(4*time.Minute, machine("a", Ready, hour))}}, want{capacity: 8}},
		{"idle for too long", state{VMs: []VM{idleFor(5*time.Minute, machine("a", Ready, hour))}}, want{delete: []string{"a"}, capacity: 8}},
		{"idle for too long, with a runner that nobody needs", state{VMs: []VM{idleFor(5*time.Minute, machine("a", Ready, hour, fresh))}},
			want{delete: []string{"a"}, capacity: 8}},
		{"idle for too long, but a job comes", state{Wanted: 1, VMs: []VM{idleFor(9*time.Minute, machine("a", Ready, hour))}},
			want{start: []string{"a"}, capacity: 8}},
		{"idle for too long, but its runner is about to get a job",
			state{Wanted: 1, VMs: []VM{idleFor(9*time.Minute, machine("a", Ready, hour, fresh))}}, want{capacity: 8}},
		{"a runner that gets no job protects nothing",
			state{Wanted: 1, VMs: []VM{idleFor(9*time.Minute, machine("a", Ready, hour, stuck))}}, want{delete: []string{"a"}, capacity: 8}},
		{"a job protects its VM from everything", state{Wanted: 2, VMs: []VM{
			idleFor(hour, machine("a", Ready, 20*hour, busy)), idleFor(hour, machine("b", Broken, 20*hour, busy)),
		}}, want{capacity: 8}},
		{"did not start", state{Wanted: 1, VMs: []VM{machine("a", Starting, StartTimeout)}}, want{create: []int{0}, delete: []string{"a"}, capacity: 8}},
		{"broken", state{Wanted: 1, VMs: []VM{machine("a", Broken, hour)}}, want{create: []int{0}, delete: []string{"a"}, capacity: 8}},
		{"broken, so not the same candidate again", state{Wanted: 1, VMs: []VM{
			{Name: "a", Profile: "fleet", Candidate: CandidateID{Profile: "fleet"}, Slots: 2, Phase: Broken, Created: ago(hour)},
		}}, want{create: []int{1}, delete: []string{"a"}, capacity: 8}},
		{"next candidate", state{Wanted: 1, Blocked: []time.Time{noon.Add(time.Second), noon}}, want{create: []int{1}, capacity: 8}},
		{"no candidate", state{Wanted: 1, Blocked: []time.Time{noon.Add(time.Second)}}, want{capacity: 8}},
		{"a lost job needs no runner", state{Wanted: 2, Lost: 1, VMs: []VM{machine("a", Ready, hour, busy)}}, want{capacity: 9}},
		{"daily limit without a VM", state{Wanted: 3, VMHours: 100}, want{capacity: 0}},
		{"daily limit with assumed hours", state{Wanted: 3, VMHours: 40, Assumed: 60}, want{capacity: 0}},
		{"daily limit: what exists is used", state{Wanted: 9, VMHours: 100, VMs: []VM{
			machine("a", Ready, hour, busy), machine("b", Starting, 0), machine("c", Ready, 12*hour, busy), machine("d", Deleting, hour),
		}}, want{start: []string{"a"}, capacity: 5}},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := test.state
			if s.Blocked == nil {
				s.Blocked = make([]time.Time, 2)
			}
			now := State{Now: noon, VMHours: s.VMHours, AssumedHours: s.Assumed, VMs: s.VMs, Queues: []Queue{{Profile: "fleet", Wanted: s.Wanted, Lost: s.Lost}}}
			for i, until := range s.Blocked {
				now.Candidates = append(now.Candidates, Candidate{ID: CandidateID{Profile: "fleet", Index: i}, Tier: i + 1, Blocked: until})
			}
			d := Decide(settings, now)
			got := want{capacity: d.Capacity[0]}
			for _, a := range d.Start {
				got.start = append(got.start, a.VM)
			}
			for _, a := range d.Create {
				got.create = append(got.create, a.Candidate.Index)
			}
			for _, a := range d.Delete {
				got.delete = append(got.delete, a.VM)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("got %+v, want %+v", got, test.want)
			}
		})
	}
}

// TestShare has several repositories and profiles, which share max_vms. A runner of queue 1 is written q(1, busy).
func TestShare(t *testing.T) {
	q := func(queue int, r Runner) Runner { r.Queue = queue; return r }
	release := func(v VM) VM { v.Profile, v.Slots = "release", 1; return v }
	full := func(name string, queue int) VM {
		return machine(name, Ready, time.Hour, q(queue, busy), q(queue, busy))
	}
	surplus := Runner{Name: "s", Started: ago(time.Minute)}
	const hour = time.Hour
	for _, test := range []struct {
		name   string
		queues []Queue
		vms    []VM
		want   string // actions in the order of the decision
	}{
		{"the higher priority first", []Queue{{Profile: "fleet", Wanted: 2}, {Profile: "fleet", Wanted: 1, Priority: 5}},
			[]VM{machine("a", Ready, hour)}, "start 1 on a, start 0 on a, create fleet"},
		{"the same priority: in turn, the longest waiting first",
			[]Queue{{Profile: "fleet", Wanted: 9, Served: ago(time.Minute)}, {Profile: "fleet", Wanted: 9, Served: ago(hour)}},
			[]VM{machine("a", Ready, hour), machine("b", Ready, hour), full("c", 0), full("d", 0)}, "start 1 on a, start 0 on a, start 1 on b, start 0 on b"},
		{"both use one VM", []Queue{{Profile: "fleet", Wanted: 1}, {Profile: "fleet", Wanted: 1}}, nil, "create fleet"},
		{"profiles do not share VMs", []Queue{{Profile: "fleet", Wanted: 1}, {Profile: "release", Wanted: 1}},
			[]VM{machine("a", Ready, hour)}, "start 0 on a, create release"},
		{"max_vms is for all profiles", []Queue{{Profile: "fleet", Wanted: 5}, {Profile: "release", Wanted: 9, Priority: 1}},
			nil, "create release, create release, create release, create release"},
		{"a runner that nobody needs gives its slot away", []Queue{{Profile: "fleet"}, {Profile: "fleet", Wanted: 1}},
			[]VM{machine("a", Ready, hour, q(0, busy), q(0, surplus))}, "stop s"},
		{"but only if somebody needs it", []Queue{{Profile: "fleet"}, {Profile: "fleet"}},
			[]VM{machine("a", Ready, hour, q(0, busy), q(0, surplus))}, ""},
		{"a runner of a repository that left the configuration", []Queue{{Profile: "fleet", Wanted: 2}},
			[]VM{machine("a", Ready, hour, q(0, busy), q(NoQueue, surplus))}, "stop s"},
		{"a profile that left the configuration", nil,
			[]VM{{Name: "a", Profile: "old", Slots: 1, Phase: Ready, Created: ago(hour), IdleSince: noon}}, "delete a"},
		{"but not while a job runs", nil,
			[]VM{{Name: "a", Profile: "old", Slots: 1, Phase: Ready, Created: ago(hour), Runners: []Runner{q(NoQueue, busy)}}}, ""},
		{"an idle VM makes room for another profile", []Queue{{Profile: "fleet", Wanted: 6}, {Profile: "release", Wanted: 1}},
			[]VM{full("a", 0), full("b", 0), full("c", 0), machine("d", Ready, hour)}, "delete d"},
		{"one that goes is room enough", []Queue{{Profile: "fleet", Wanted: 4}, {Profile: "release", Wanted: 1}},
			[]VM{full("a", 0), full("b", 0), machine("c", Ready, hour), machine("d", Deleting, hour)}, ""},
		{"a higher priority empties a VM of another profile", []Queue{{Profile: "fleet", Wanted: 9}, {Profile: "release", Wanted: 9, Priority: 1}},
			[]VM{full("a", 0), machine("b", Ready, hour, q(0, busy)), release(machine("c", Ready, hour, q(1, busy))), release(machine("d", Ready, hour, q(1, busy)))}, ""},
		{"a lower one does not", []Queue{{Profile: "fleet", Wanted: 9, Priority: 1}, {Profile: "release", Wanted: 9}},
			[]VM{full("a", 0), machine("b", Ready, hour, q(0, busy)), full("c", 0), full("d", 0)}, "start 0 on b"},
		{"the same priority: a profile without a VM gets one", []Queue{{Profile: "fleet", Wanted: 9, Served: ago(time.Minute)}, {Profile: "release", Wanted: 9, Served: ago(hour)}},
			[]VM{full("a", 0), machine("b", Ready, hour, q(0, busy)), full("c", 0), full("d", 0)}, ""},
		{"max_vms 1, the same priority: the VM changes hands", []Queue{{Profile: "fleet", Wanted: 9, Served: ago(time.Minute)}, {Profile: "release", Wanted: 9, Served: ago(TurnTime)}},
			[]VM{machine("a", Ready, hour, q(0, busy))}, ""},
		{"max_vms 1, but not at once", []Queue{{Profile: "fleet", Wanted: 9, Served: ago(time.Minute)}, {Profile: "release", Wanted: 9, Served: ago(TurnTime - 1)}},
			[]VM{machine("a", Ready, hour, q(0, busy))}, "start 0 on a"},
		{"the same priority: two and two stay", []Queue{{Profile: "fleet", Wanted: 9, Served: ago(time.Minute)}, {Profile: "release", Wanted: 9, Served: ago(hour)}},
			[]VM{full("a", 0), machine("b", Ready, hour, q(0, busy)), release(machine("c", Ready, hour, q(1, busy))), release(machine("d", Ready, hour, q(1, busy)))}, "start 0 on b"},
	} {
		t.Run(test.name, func(t *testing.T) {
			now := State{Now: noon, Queues: test.queues, VMs: test.vms, Candidates: []Candidate{{ID: CandidateID{Profile: "fleet"}}, {ID: CandidateID{Profile: "release"}}}}
			settings := settings
			if strings.HasPrefix(test.name, "max_vms 1,") {
				settings.MaxVMs = 1
			}
			d := Decide(settings, now)
			var got []string
			for _, a := range d.Stop {
				got = append(got, "stop "+a.Runner)
			}
			for _, a := range d.Start {
				got = append(got, fmt.Sprintf("start %d on %s", a.Queue, a.VM))
			}
			for _, a := range d.Create {
				got = append(got, "create "+a.Candidate.Profile)
			}
			for _, a := range d.Delete {
				got = append(got, "delete "+a.VM)
			}
			if got := strings.Join(got, ", "); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}

// A queue with an unlucky job asks for a VM that nobody takes back.
func TestOrdinary(t *testing.T) {
	candidates := []Candidate{
		{ID: CandidateID{Profile: "fleet", Index: 0}, Tier: 1, Spot: true, Blocked: noon.Add(time.Minute)}, {ID: CandidateID{Profile: "fleet", Index: 1}, Tier: 2, Spot: true},
		{ID: CandidateID{Profile: "release", Index: 0}, Tier: 1}, {ID: CandidateID{Profile: "fleet", Index: 2}, Tier: 3},
	}
	for _, test := range []struct {
		name       string
		ordinary   bool
		candidates []Candidate
		want       int
	}{
		{"nobody asks", false, candidates, 1},
		{"the first that is ordinary", true, candidates, 2},
		{"better Spot than none", true, candidates[:3], 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := Decide(settings, State{
				Now: noon, Queues: []Queue{{Profile: "fleet", Wanted: 1, Ordinary: test.ordinary}}, Candidates: test.candidates,
			})
			if len(d.Create) != 1 || d.Create[0].Candidate != (CandidateID{Profile: "fleet", Index: test.want}) {
				t.Errorf("got %+v, want candidate %d", d.Create, test.want)
			}
		})
	}
}

func TestHours(t *testing.T) {
	spans := []Span{
		{From: ago(30 * time.Hour), Until: ago(25 * time.Hour)},   // too long ago
		{From: ago(30 * time.Hour), Until: ago(22 * time.Hour)},   // 2 hours of it count
		{From: ago(3 * time.Hour), Until: ago(150 * time.Minute)}, // half an hour
		{From: ago(time.Hour)}, // lives
	}
	if got := Hours(spans, noon); got != 3.5 {
		t.Errorf("got %v hours, want 3.5", got)
	}
}

func TestAssumed(t *testing.T) {
	s := Settings{MaxVMHours: 48}
	for _, test := range []struct {
		name        string
		from, until time.Time
		want        float64
	}{
		{"nothing is known", time.Time{}, noon, 48},
		{"six hours later", time.Time{}, noon.Add(-6 * time.Hour), 36},
		{"a day later", time.Time{}, noon.Add(-24 * time.Hour), 0},
		{"a new fleet", noon.Add(-3 * time.Hour), noon.Add(-time.Hour), 4},
	} {
		if got := Assumed(s, test.from, test.until, noon); got != test.want {
			t.Errorf("%s: %g hours, want %g", test.name, got, test.want)
		}
	}
}
