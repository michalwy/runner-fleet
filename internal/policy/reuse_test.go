package policy

import (
	"testing"
	"time"
)

func TestNoReuse(t *testing.T) {
	s := settings
	s.SoftMaxVMs, s.SoftMaxWait = 1, time.Hour
	s.Profiles = map[string]Profile{"fleet": {Slots: 1, IdleTimeout: 5 * time.Minute, MaxAge: 12 * time.Hour, WaitForSlot: Forever, NoReuse: true}}
	vm := func(name string, used bool, runners ...Runner) VM {
		v := machine(name, Ready, time.Hour, runners...)
		v.Slots, v.Used = 1, used
		return v
	}
	for _, test := range []struct {
		name                          string
		wanted                        int
		vms                           []VM
		start, create, stop, gone, in int
	}{
		{"every job gets a VM, whatever the soft limit says", 3, []VM{vm("a", false, busy)}, 0, 2, 0, 0, 4},
		{"a VM that had no job yet gets one", 1, []VM{vm("a", false)}, 1, 0, 0, 0, 4},
		{"one that had its job goes at once", 0, []VM{vm("a", true)}, 0, 0, 0, 1, 4},
		{"also when a job waits", 1, []VM{vm("a", true)}, 0, 1, 0, 1, 4},
		{"at max_vms the new one comes later", 4, []VM{vm("a", true), vm("b", false, busy), vm("c", false, busy), vm("d", false, busy)}, 0, 0, 0, 1, 4},
		{"a runner that nobody needs is not replaced by another", 1, []VM{vm("a", false, Runner{Queue: NoQueue, Started: ago(time.Minute)})}, 0, 1, 0, 0, 4},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := Decide(s, State{Now: noon, VMs: test.vms, Queues: []Queue{{Repository: "example/app", Profile: "fleet", Wanted: test.wanted}}, Candidates: []Candidate{{ID: CandidateID{Profile: "fleet"}}}})
			if len(d.Start) != test.start || len(d.Create) != test.create || len(d.Stop) != test.stop || len(d.Delete) != test.gone || d.Capacity[0] != test.in {
				t.Errorf("%+v", d)
			}
		})
	}
}
