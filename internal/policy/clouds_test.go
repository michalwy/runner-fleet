package policy

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestClouds: clouds with limits of their own, and one that has not said which VMs it has.
func TestClouds(t *testing.T) {
	const hour = time.Hour
	in := func(cloud string, v VM) VM { v.Cloud = cloud; return v }
	release := func(v VM) VM { v.Profile, v.Slots = "release", 1; return v }
	used := func(queue int) Runner { r := busy; r.Queue = queue; return r }
	of := func(profile, cloud string, tier int) Candidate {
		return Candidate{ID: CandidateID{Profile: profile, Index: tier}, Cloud: cloud, Tier: tier}
	}
	both := []Candidate{of("fleet", "google", 1), of("fleet", "aws", 2), of("release", "aws", 1)}
	silent := slices.Clone(both)
	silent[1].Silent, silent[2].Silent = true, true
	fleet := func(n int) []Queue { return []Queue{{Profile: "fleet", Wanted: n}} }
	for _, test := range []struct {
		name       string
		limits     map[string]int
		unknown    int
		queues     []Queue
		vms        []VM
		candidates []Candidate
		want       string
	}{
		{"no limits of their own", nil, 0, fleet(20), nil, both, "google google google google"},
		{"the next cloud when one is full", map[string]int{"google": 1}, 0, fleet(20), nil, both, "google aws aws aws"},
		{"both full", map[string]int{"google": 1, "aws": 1}, 0, fleet(20), nil, both, "google aws"},
		{"VMs that go count", map[string]int{"google": 1, "aws": 1}, 0, fleet(20), []VM{in("google", machine("a", Deleting, hour))}, both, "aws"},
		{"unknown VMs count for max_vms", map[string]int{"aws": 3}, 3, fleet(20), nil, silent, "google"},
		{"nothing in a cloud that does not answer", map[string]int{"aws": 3}, 3, []Queue{{Profile: "release", Wanted: 2}}, nil, silent, ""},
		{"too many with those that are unknown", map[string]int{"aws": 3}, 3, append(fleet(20), Queue{Profile: "release", Wanted: 1}), []VM{
			in("google", machine("a", Ready, hour, used(0), used(0))), in("google", release(machine("b", Ready, hour))),
		}, silent, ""},
		{"in a full cloud a profile takes the VM of another one", map[string]int{"aws": 1}, 0, []Queue{{Profile: "fleet"}, {Profile: "release", Wanted: 1, Priority: 1}},
			[]VM{in("google", machine("a", Ready, hour)), in("aws", machine("b", Ready, hour))}, both, "delete b"},
		{"but not while one goes there", map[string]int{"aws": 2}, 0, []Queue{{Profile: "fleet"}, {Profile: "release", Wanted: 1, Priority: 1}},
			[]VM{in("aws", machine("a", Deleting, hour)), in("aws", machine("b", Ready, hour))}, both, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			settings := settings
			settings.MaxVMsIn = test.limits
			d := Decide(settings, State{Now: noon, Queues: test.queues, VMs: test.vms, Candidates: test.candidates, Unknown: test.unknown})
			var got []string
			for _, a := range d.Create {
				i := slices.IndexFunc(both, func(c Candidate) bool { return c.ID == a.Candidate })
				got = append(got, both[i].Cloud)
			}
			for _, a := range d.Delete {
				got = append(got, fmt.Sprint("delete ", a.VM))
			}
			if got := strings.Join(got, " "); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}
