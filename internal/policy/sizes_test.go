package policy

import (
	"slices"
	"testing"
	"time"
)

// TestSizes has kinds of VMs with 1, 2 (as the profile says) and 4 slots, in this order.
func TestSizes(t *testing.T) {
	full := machine("a", Ready, time.Hour, busy, busy)
	way := func(i, tier, slots int) Candidate {
		return Candidate{ID: CandidateID{Profile: "fleet", Index: i}, Tier: tier, Slots: slots}
	}
	order := []Candidate{way(0, 1, 1), way(1, 2, 0), way(2, 3, 4)}
	for _, test := range []struct {
		name       string
		candidates []Candidate
		wait       time.Duration
		jobs       int
		vms        []VM
		slots      []int // of the new VMs
		held       int
	}{
		{"each small VM serves one", order, 0, 3, nil, []int{1, 1, 1}, 0},
		{"a large one serves four", order[2:], 0, 5, nil, []int{4, 4}, 0},
		{"without a number of its own it is that of the profile", order[1:], 0, 5, nil, []int{2, 2, 2}, 0},
		{"three do not fill the large one", order[2:], Forever, 3, []VM{full}, nil, 3},
		{"four do", order[2:], Forever, 4, []VM{full}, []int{4}, 0},
		{"one fills the small one", order, Forever, 1, []VM{full}, []int{1}, 0},
		{"of one tier only those come that are filled", []Candidate{way(0, 1, 4), way(1, 1, 2)}, Forever, 3, []VM{full}, []int{2}, 1},
		{"a later tier does not come because it is smaller", []Candidate{way(0, 1, 4), way(1, 2, 1)}, Forever, 1, []VM{full}, nil, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			profile := fleet
			profile.WaitForSlot = test.wait
			s := Settings{MaxVMs: 5, MaxVMHours: 100, Profiles: map[string]Profile{"fleet": profile}}
			now := State{Now: noon, VMs: test.vms, Candidates: test.candidates, Queues: []Queue{{Profile: "fleet", Wanted: test.jobs}}}
			largest := 2
			for _, c := range test.candidates {
				largest = max(largest, c.Slots)
			}
			for _, v := range test.vms {
				now.Queues[0].Wanted += len(v.Runners)
			}
			for now.Seed = range 20 {
				d := Decide(s, now)
				var got []int
				for _, a := range d.Create {
					got = append(got, a.Slots)
				}
				if !slices.Equal(got, test.slots) || d.Held[0] != test.held {
					t.Fatalf("new VMs with %v slots, %d held, want %v and %d", got, d.Held[0], test.slots, test.held)
				}
				if d.Capacity[0] != 5*largest {
					t.Fatalf("GitHub may assign %d jobs, want %d", d.Capacity[0], 5*largest)
				}
			}
		})
	}
}
