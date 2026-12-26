package policy

import (
	"reflect"
	"testing"
	"time"
)

var (
	noon     = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	settings = Settings{Slots: 2, MaxVMs: 4, MaxVMHours: 100, IdleTimeout: 5 * time.Minute, MaxAge: 12 * time.Hour}
)

func ago(d time.Duration) time.Time { return noon.Add(-d) }

func machine(name string, phase Phase, age time.Duration, runners ...Runner) VM {
	return VM{Name: name, Phase: phase, Created: ago(age), IdleSince: ago(time.Minute), Runners: runners}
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

func TestDecide(t *testing.T) {
	const hour = time.Hour
	type want struct {
		start    []string
		create   []int
		delete   []string
		capacity int
	}
	for _, test := range []struct {
		name  string
		state State
		want  want
	}{
		{"nothing to do", State{}, want{capacity: 8}},
		{"from zero", State{Wanted: 3}, want{create: []int{0, 0}, capacity: 8}},
		{"never above max_vms", State{Wanted: 30}, want{create: []int{0, 0, 0, 0}, capacity: 8}},
		{"VMs that go count for max_vms", State{Wanted: 30, VMs: []VM{
			machine("a", Deleting, hour), machine("b", Deleting, hour), machine("c", Starting, 0),
		}}, want{create: []int{0}, capacity: 8}},
		{"a starting VM serves two", State{Wanted: 2, VMs: []VM{machine("a", Starting, time.Minute)}}, want{capacity: 8}},
		{"the third needs one more", State{Wanted: 3, VMs: []VM{machine("a", Starting, time.Minute)}}, want{create: []int{0}, capacity: 8}},
		{"the fullest first", State{Wanted: 2, VMs: []VM{machine("a", Ready, hour), machine("b", Ready, hour, busy)}},
			want{start: []string{"b"}, capacity: 8}},
		{"then the next", State{Wanted: 4, VMs: []VM{machine("a", Ready, hour), machine("b", Ready, hour, busy)}},
			want{start: []string{"b", "a", "a"}, capacity: 8}},
		{"runners that already wait are enough", State{Wanted: 2, VMs: []VM{machine("a", Ready, hour, fresh, fresh)}}, want{capacity: 8}},
		{"an old VM gets nothing", State{Wanted: 2, VMs: []VM{machine("a", Ready, 12*hour, busy)}}, want{create: []int{0}, capacity: 8}},
		{"an old VM without a job goes at once", State{VMs: []VM{machine("a", Ready, 12*hour)}}, want{delete: []string{"a"}, capacity: 8}},
		{"idle, but not long enough", State{VMs: []VM{idleFor(4*time.Minute, machine("a", Ready, hour))}}, want{capacity: 8}},
		{"idle for too long", State{VMs: []VM{idleFor(5*time.Minute, machine("a", Ready, hour))}}, want{delete: []string{"a"}, capacity: 8}},
		{"idle for too long, with a runner that nobody needs", State{VMs: []VM{idleFor(5*time.Minute, machine("a", Ready, hour, fresh))}},
			want{delete: []string{"a"}, capacity: 8}},
		{"idle for too long, but a job comes", State{Wanted: 1, VMs: []VM{idleFor(9*time.Minute, machine("a", Ready, hour))}},
			want{start: []string{"a"}, capacity: 8}},
		{"idle for too long, but its runner is about to get a job",
			State{Wanted: 1, VMs: []VM{idleFor(9*time.Minute, machine("a", Ready, hour, fresh))}}, want{capacity: 8}},
		{"a runner that gets no job protects nothing",
			State{Wanted: 1, VMs: []VM{idleFor(9*time.Minute, machine("a", Ready, hour, stuck))}}, want{delete: []string{"a"}, capacity: 8}},
		{"a job protects its VM from everything", State{Wanted: 2, VMs: []VM{
			idleFor(hour, machine("a", Ready, 20*hour, busy)), idleFor(hour, machine("b", Broken, 20*hour, busy)),
		}}, want{capacity: 8}},
		{"did not start", State{Wanted: 1, VMs: []VM{machine("a", Starting, StartTimeout)}}, want{create: []int{0}, delete: []string{"a"}, capacity: 8}},
		{"broken", State{Wanted: 1, VMs: []VM{machine("a", Broken, hour)}}, want{create: []int{0}, delete: []string{"a"}, capacity: 8}},
		{"next candidate", State{Wanted: 1, Blocked: []time.Time{noon.Add(time.Second), noon}}, want{create: []int{1}, capacity: 8}},
		{"no candidate", State{Wanted: 1, Blocked: []time.Time{noon.Add(time.Second)}}, want{capacity: 8}},
		{"a lost job needs no runner", State{Wanted: 2, Lost: 1, VMs: []VM{machine("a", Ready, hour, busy)}}, want{capacity: 9}},
		{"daily limit without a VM", State{Wanted: 3, VMHours: 100}, want{capacity: 0}},
		{"daily limit: what exists is used", State{Wanted: 9, VMHours: 100, VMs: []VM{
			machine("a", Ready, hour, busy), machine("b", Starting, 0), machine("c", Ready, 12*hour, busy), machine("d", Deleting, hour),
		}}, want{start: []string{"a"}, capacity: 5}},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.state.Now = noon
			if test.state.Blocked == nil {
				test.state.Blocked = make([]time.Time, 2)
			}
			d := Decide(settings, test.state)
			got := want{capacity: d.Capacity}
			for _, a := range d.Start {
				got.start = append(got.start, a.VM)
			}
			for _, a := range d.Create {
				got.create = append(got.create, a.Candidate)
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

func TestHours(t *testing.T) {
	spans := []Span{
		{ago(30 * time.Hour), ago(25 * time.Hour)},   // too long ago
		{ago(30 * time.Hour), ago(22 * time.Hour)},   // 2 hours of it count
		{ago(3 * time.Hour), ago(150 * time.Minute)}, // half an hour
		{From: ago(time.Hour)},                       // lives
	}
	if got := Hours(spans, noon); got != 3.5 {
		t.Errorf("got %v hours, want 3.5", got)
	}
}
