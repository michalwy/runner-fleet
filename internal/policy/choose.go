package policy

import (
	"cmp"
	"fmt"
	"slices"
)

// Choose says how the candidate for a new VM is found.
type Choose struct {
	By       string  // ByCost, ByTime, or nothing for the order of the configuration
	MaxPrice float64 // USD for each hour of the VM; one that costs more is never created; 0: no limit
	Similar  float64 // those that are worse than the best one by this part, such as 0.1, count as equal, and one of them is drawn
}

// What a candidate is chosen by.
const (
	ByCost = "cost" // of a job
	ByTime = "time" // of a job, and of those that are about as fast by its cost
)

// ChooseOf returns how the candidates of a variant are chosen.
func (p Profile) ChooseOf(variant string) Choose {
	if len(p.Variants) == 0 {
		return p.Choose
	}
	return p.Variants[variant].Choose
}

func (c Candidate) jobTime() float64 { return cmp.Or(c.JobTime, 1) }

// Cost is what a job costs that takes an hour where JobTime is 1, if all slots are in use. It is 0 if the price is not known.
func (c Candidate) Cost() float64 { return c.Price * c.jobTime() / float64(max(1, c.Slots)) }

// TooDear tells whether a candidate must not be used. One without a price may be: the fleet does not stop because it knows no prices.
func (o Choose) TooDear(c Candidate) bool {
	return o.By != "" && o.MaxPrice > 0 && c.Price > o.MaxPrice
}

// best returns those of which one is drawn. Those without a price come after all others, in the order of the configuration.
func (o Choose) best(all []Candidate) []Candidate {
	if o.By != "" {
		all = slices.DeleteFunc(slices.Clone(all), o.TooDear)
		priced := slices.DeleteFunc(slices.Clone(all), func(c Candidate) bool { return c.Price <= 0 })
		if o.By == ByTime {
			priced = o.near(priced, Candidate.jobTime)
		}
		if priced = o.near(priced, Candidate.Cost); len(priced) > 0 {
			return priced
		}
	}
	var first []Candidate
	for _, c := range all {
		if len(first) > 0 && c.Tier < first[0].Tier {
			first = first[:0]
		}
		if len(first) == 0 || c.Tier == first[0].Tier {
			first = append(first, c)
		}
	}
	return first
}

// near returns those that are about as good as the best one.
func (o Choose) near(all []Candidate, value func(Candidate) float64) []Candidate {
	if len(all) == 0 {
		return nil
	}
	least := value(slices.MinFunc(all, func(a, b Candidate) int { return cmp.Compare(value(a), value(b)) }))
	return slices.DeleteFunc(slices.Clone(all), func(c Candidate) bool { return value(c) > least*(1+o.Similar) })
}

// Places returns for each candidate of a variant its place in the order in which they are tried, from 1 on, if all can be tried. Of those with
// the same place one is drawn. One that is too dear has none, which is 0.
func (o Choose) Places(all []Candidate) []int {
	places, all := make([]int, len(all)), slices.Clone(all)
	for i := range all {
		all[i].ID.Index = i
	}
	for place, rest := 1, all; ; place++ {
		best := o.best(rest)
		if len(best) == 0 {
			return places
		}
		rest = slices.DeleteFunc(slices.Clone(rest), func(c Candidate) bool {
			return slices.ContainsFunc(best, func(b Candidate) bool { return b.ID == c.ID })
		})
		for _, b := range best {
			places[b.ID.Index] = place
		}
	}
}

// why says for the log how a candidate was found by its price.
func (o Choose) why(c Candidate, from int) string {
	text := "the lowest cost"
	if o.By == ByTime {
		text = "the shortest time"
	}
	if from > 1 {
		text = fmt.Sprintf("drawn from %d with about %s", from, text)
	}
	return fmt.Sprintf("%s: %.4f USD an hour x job time %g / %d jobs = %.4f", text, c.Price, c.jobTime(), max(1, c.Slots), c.Cost())
}
