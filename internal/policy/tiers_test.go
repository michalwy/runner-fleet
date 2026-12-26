package policy

import (
	"reflect"
	"testing"
	"time"
)

// TestTiers draws again and again and compares which candidates come at all, and what the log says about them.
func TestTiers(t *testing.T) {
	const draws = 400
	soon := noon.Add(time.Minute)
	tiers := func(blocked ...int) []Candidate {
		all := []Candidate{
			{Tier: 1, Spot: true}, {Tier: 1, Spot: true}, {Tier: 1}, // 0 to 2
			{Tier: 2, Spot: true}, {Tier: 2, Spot: true}, // 3 and 4
			{Tier: 3}, // 5
		}
		for i := range all {
			all[i].ID = CandidateID{Profile: "fleet", Index: i}
		}
		for _, i := range blocked {
			all[i].Blocked = soon
		}
		return all
	}
	for _, test := range []struct {
		name       string
		candidates []Candidate
		ordinary   bool
		want       []int
		choice     string
	}{
		{"any of the first tier", tiers(), false, []int{0, 1, 2}, "drawn from 3 of the 3 in tier 1"},
		{"without the one that has no room", tiers(1), false, []int{0, 2}, "drawn from 2 of the 3 in tier 1"},
		{"down to the last one", tiers(0, 1), false, []int{2}, "drawn from 1 of the 3 in tier 1"},
		{"then the next tier", tiers(0, 1, 2), false, []int{3, 4}, "drawn from 2 of the 2 in tier 2"},
		{"and the next", tiers(0, 1, 2, 3, 4), false, []int{5}, "the only one of tier 3"},
		{"none is left", tiers(0, 1, 2, 3, 4, 5), false, nil, ""},
		{"an ordinary one of the first tier", tiers(), true, []int{2}, "drawn from 1 of the 3 in tier 1"},
		{"an ordinary one of a later tier", tiers(2), true, []int{5}, "the only one of tier 3"},
		{"Spot if there is nothing else", tiers(2, 5), true, []int{0, 1}, "drawn from 2 of the 3 in tier 1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			count := make([]int, len(test.candidates))
			for seed := range uint64(draws) {
				now := State{
					Now: noon, Queues: []Queue{{Profile: "fleet", Wanted: 1, Ordinary: test.ordinary}}, Candidates: test.candidates, Seed: seed,
				}
				d := Decide(settings, now)
				if !reflect.DeepEqual(d, Decide(settings, now)) {
					t.Fatal("the same seed gave another decision")
				}
				for _, a := range d.Create {
					count[a.Candidate.Index]++
					if a.Choice != test.choice {
						t.Fatalf("the choice is %q, want %q", a.Choice, test.choice)
					}
				}
			}
			var got []int
			for i, n := range count {
				if n == 0 {
					continue
				}
				got = append(got, i)
				if even := draws / len(test.want); n < even/2 {
					t.Errorf("candidate %d came %d times, want about %d", i, n, even)
				}
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("got the candidates %v, want %v", got, test.want)
			}
		})
	}
}

// VMs that are created at the same moment are drawn one by one.
func TestTierSpreads(t *testing.T) {
	now := State{Now: noon, Queues: []Queue{{Profile: "fleet", Wanted: 8}}, Candidates: []Candidate{
		{ID: CandidateID{Profile: "fleet", Index: 0}, Tier: 1}, {ID: CandidateID{Profile: "fleet", Index: 1}, Tier: 1},
	}}
	mixed := 0
	for now.Seed = range 100 {
		d := Decide(settings, now)
		if len(d.Create) != 4 {
			t.Fatalf("%d VMs, want 4", len(d.Create))
		}
		for _, a := range d.Create {
			if a.Candidate != d.Create[0].Candidate {
				mixed++
				break
			}
		}
	}
	if mixed < 70 { // 7 of 8 on average
		t.Errorf("only %d of 100 decisions used both candidates", mixed)
	}
}
