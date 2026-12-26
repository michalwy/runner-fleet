package policy

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestChoose draws again and again and compares which candidates come.
func TestChoose(t *testing.T) {
	soon := noon.Add(time.Minute)
	base := []Candidate{ // cost of a job
		{Tier: 1, Spot: true, Price: 0.10, JobTime: 1, Slots: 2},             // 0: 0.05
		{Tier: 2, Spot: true, Price: 0.12, JobTime: 0.7, Slots: 2},           // 1: 0.042
		{Tier: 3, Spot: true, Price: 0.20, JobTime: 0.88, Slots: 4},          // 2: 0.044
		{Tier: 3, Spot: true, Price: 0.30, JobTime: 0.68, Slots: 2},          // 3: 0.102, the fastest
		{Tier: 4, Price: 0.40, JobTime: 1, Slots: 4},                         // 4: 0.1, ordinary
		{Tier: 5, Spot: true, JobTime: 0.5, Slots: 2}, {Tier: 6, Spot: true}, // 5 and 6: not known
	}
	with := func(change func([]Candidate)) []Candidate {
		all := append([]Candidate{}, base...)
		for i := range all {
			all[i].ID = CandidateID{Profile: "fleet", Index: i}
		}
		if change != nil {
			change(all)
		}
		return all
	}
	block := func(which ...int) []Candidate {
		return with(func(all []Candidate) {
			for _, i := range which {
				all[i].Blocked = soon
			}
		})
	}
	noPrices := with(func(all []Candidate) {
		for i := range all {
			all[i].Price = 0
		}
	})
	for _, test := range []struct {
		name       string
		choose     Choose
		candidates []Candidate
		ordinary   bool
		want       []int
		choice     string // a part of it
	}{
		{"the order without the setting", Choose{}, with(nil), false, []int{0}, "the only one of tier 1"},
		{"the lowest cost", Choose{By: ByCost}, with(nil), false, []int{1}, "the lowest cost: 0.1200 USD an hour x job time 0.7 / 2 jobs = 0.0420"},
		{"those that cost about the same", Choose{By: ByCost, Similar: 0.1}, with(nil), false, []int{1, 2}, "drawn from 2 with about the lowest cost: "},
		{"no capacity: the next ones", Choose{By: ByCost, Similar: 0.1}, block(1, 2), false, []int{0}, "the lowest cost: "},
		{"at last those without a price, in their order", Choose{By: ByCost}, block(0, 1, 2, 3, 4), false, []int{5}, "without a price, the only one of tier 5"},
		{"no price at all: the order", Choose{By: ByCost, MaxPrice: 0.01}, noPrices, false, []int{0}, "without a price, the only one of tier 1"},
		{"the shortest time", Choose{By: ByTime}, with(nil), false, []int{3}, "the shortest time: "},
		{"about as fast, and then the cheaper one", Choose{By: ByTime, Similar: 0.1}, with(nil), false, []int{1}, "the shortest time: "},
		{"the shortest time below a price", Choose{By: ByTime, MaxPrice: 0.11}, with(nil), false, []int{0}, "the shortest time: "},
		{"all are too dear", Choose{By: ByCost, MaxPrice: 0.05}, with(func(all []Candidate) { all[5].Price, all[6].Price = 1, 1 }), false, nil, ""},
		{"an ordinary one", Choose{By: ByCost}, with(nil), true, []int{4}, "the lowest cost: "},
		{"Spot if the ordinary one is too dear", Choose{By: ByCost, MaxPrice: 0.3}, with(nil), true, []int{1}, "the lowest cost: "},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, profile := settings, fleet
			profile.Choose = test.choose
			s.Profiles = map[string]Profile{"fleet": profile}
			came := map[int]bool{}
			now := State{Now: noon, Queues: []Queue{{Profile: "fleet", Wanted: 1, Ordinary: test.ordinary}}, Candidates: test.candidates}
			for now.Seed = range 60 {
				for _, a := range Decide(s, now).Create {
					came[a.Candidate.Index] = true
					if !strings.Contains(a.Choice, test.choice) {
						t.Fatalf("the choice is %q, want %q in it", a.Choice, test.choice)
					}
				}
			}
			want := map[int]bool{}
			for _, i := range test.want {
				want[i] = true
			}
			if !reflect.DeepEqual(came, want) {
				t.Errorf("got the candidates %v, want %v", came, test.want)
			}
		})
	}

	if got := (Choose{By: ByCost, Similar: 0.1, MaxPrice: 0.35}).Places(with(nil)); !reflect.DeepEqual(got, []int{2, 1, 1, 3, 0, 4, 5}) {
		t.Errorf("places %v", got)
	}
	if got := base[2].Cost(); math.Abs(got-0.044) > 1e-9 {
		t.Errorf("cost %g", got)
	}
}

// Each variant is chosen in its own way.
func TestChooseOfVariant(t *testing.T) {
	profile := fleet
	profile.Variants, profile.Default = map[string]Variant{"cheap": {Slots: 1, Choose: Choose{By: ByCost}}, "fast": {Slots: 1, Choose: Choose{By: ByTime}}}, "cheap"
	now := State{Now: noon, Queues: []Queue{{Profile: "fleet", Wanted: 1}}}
	for _, variant := range []string{"cheap", "fast"} {
		now.Candidates = append(now.Candidates, Candidate{ID: CandidateID{"fleet", variant, 0}, Tier: 1, Price: 0.3, JobTime: 0.5}, Candidate{ID: CandidateID{"fleet", variant, 1}, Tier: 2, Price: 0.1, JobTime: 1})
	}
	s := Settings{MaxVMs: 4, MaxVMHours: 100, Profiles: map[string]Profile{"fleet": profile}}
	for variant, want := range map[string]int{"cheap": 1, "fast": 0} {
		now.Choices = map[string]Choice{"fleet": {Variant: variant}}
		if d := Decide(s, now); len(d.Create) != 1 || d.Create[0].Candidate != (CandidateID{"fleet", variant, want}) {
			t.Errorf("%s: %+v", variant, d.Create)
		}
	}
}
