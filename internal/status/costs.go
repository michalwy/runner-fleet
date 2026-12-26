package status

import (
	"cmp"
	"maps"
	"slices"
	"time"
)

// Costs are what the VMs of the last 24 hours cost, as far as their prices are known. They are an estimate: the time of each VM at its price.
type Costs struct {
	Clouds []CloudCost `json:"clouds"`
	Points []CostPoint `json:"-"` // the oldest first
}

// CloudCost is the part of one cloud. USD is the sum of Jobs, Empty and Idle.
type CloudCost struct {
	Cloud string  `json:"cloud,omitempty"` // empty if nobody knows where the VMs were
	Hours float64 `json:"vm_hours"`        // of the VMs whose price is known
	USD   float64 `json:"usd"`
	Jobs  float64 `json:"jobs_usd"`
	Empty float64 `json:"empty_slots_usd"`       // of VMs that had a job in another slot
	Idle  float64 `json:"vms_without_a_job_usd"` // while they started, waited or were deleted
	// Unpriced are the hours of VMs whose price is not known. They are in nothing else here.
	Unpriced float64 `json:"vm_hours_of_unknown_price,omitempty"`
}

// Unused is the part of the money that was spent on slots without a job.
func (c CloudCost) Unused() float64 {
	if c.USD == 0 {
		return 0
	}
	return (c.Empty + c.Idle) / c.USD
}

// Sum adds up all clouds.
func (c Costs) Sum() (all CloudCost) {
	for _, one := range c.Clouds {
		all.Hours += one.Hours
		all.USD += one.USD
		all.Jobs += one.Jobs
		all.Empty += one.Empty
		all.Idle += one.Idle
		all.Unpriced += one.Unpriced
	}
	return all
}

// CostPoint is what was spent within one step.
type CostPoint struct {
	Start    time.Time
	Length   time.Duration // the step that goes on is shorter
	USD      float64
	Unused   float64 // part of USD
	Unpriced bool    // there was a VM whose price is not known
}

// Join adds another point.
func (p *CostPoint) Join(o CostPoint) {
	p.Length, p.USD, p.Unused, p.Unpriced = p.Length+o.Length, p.USD+o.USD, p.Unused+o.Unused, p.Unpriced || o.Unpriced
}

// VMPrice is what a VM costs for each hour, and among how many slots that is divided.
type VMPrice struct {
	VM    string
	USD   float64 // 0: not known
	Slots int
}

// PerSlot is the price of one slot for an hour.
func (p VMPrice) PerSlot() float64 { return p.USD / float64(max(1, p.Slots)) }

// Lifetime is a VM that exists or existed.
type Lifetime struct {
	VMPrice
	Cloud       string
	From, Until time.Time
}

// Work is a job that had a slot of a VM.
type Work struct {
	VM          string
	Queue       int // whose job it was; any number that the caller likes
	From, Until time.Time
}

// CostsOf divides the cost of the VMs in the last 24 hours. The VMs are known since a time, and there are no points before it. It also returns the
// part of each queue.
func CostsOf(now, since time.Time, vms []Lifetime, jobs []Work) (Costs, map[int]float64) {
	begin := now.Add(-Remembered)
	work := map[string][]Work{}
	for _, j := range jobs {
		work[j.VM] = append(work[j.VM], j)
	}
	var line []CostPoint
	first := begin
	if since.After(first) {
		first = since
	}
	for start := first.UTC().Truncate(Step); start.Before(now); start = start.Add(Step) {
		line = append(line, CostPoint{Start: start, Length: min(Step, now.Sub(start))})
	}
	// each calls f for every point that a time touches.
	each := func(from, until time.Time, f func(p *CostPoint, hours float64)) {
		if len(line) == 0 {
			return
		}
		for i := max(0, int(from.Sub(line[0].Start)/Step)); i < len(line) && line[i].Start.Before(until); i++ {
			a, b := within(line[i].Start, line[i].Start.Add(Step), from, until)
			f(&line[i], b.Sub(a).Hours())
		}
	}
	clouds, queues := map[string]*CloudCost{}, map[int]float64{}
	for _, v := range vms {
		from, until := within(v.From, v.Until, begin, now)
		if !until.After(from) {
			continue
		}
		c := clouds[v.Cloud]
		if c == nil {
			c = &CloudCost{Cloud: v.Cloud}
			clouds[v.Cloud] = c
		}
		hours := until.Sub(from).Hours()
		if v.USD <= 0 {
			c.Unpriced += hours
			each(from, until, func(p *CostPoint, _ float64) { p.Unpriced = true })
			continue
		}
		each(from, until, func(p *CostPoint, h float64) { p.USD, p.Unused = p.USD+h*v.USD, p.Unused+h*v.USD })
		used, busy, last := 0.0, time.Duration(0), from // busy is the time with a job at least, up to last
		slices.SortFunc(work[v.VM], func(a, b Work) int { return a.From.Compare(b.From) })
		for _, j := range work[v.VM] {
			a, b := within(j.From, j.Until, from, until)
			if !b.After(a) {
				continue
			}
			usd := b.Sub(a).Hours() * v.PerSlot()
			used += usd
			queues[j.Queue] += usd
			each(a, b, func(p *CostPoint, h float64) { p.Unused -= h * v.PerSlot() })
			if b.After(last) {
				if a.Before(last) {
					a = last
				}
				busy, last = busy+b.Sub(a), b
			}
		}
		idle := (until.Sub(from) - busy).Hours() * v.USD
		c.Hours, c.USD, c.Jobs, c.Idle = c.Hours+hours, c.USD+hours*v.USD, c.Jobs+used, c.Idle+idle
		c.Empty += max(0, hours*v.USD-used-idle)
	}
	for i := range line {
		line[i].Unused = max(0, line[i].Unused)
	}
	all := Costs{Points: line}
	for _, name := range slices.SortedFunc(maps.Keys(clouds), func(a, b string) int {
		return cmp.Or(cmp.Compare(clouds[b].USD, clouds[a].USD), cmp.Compare(a, b))
	}) {
		all.Clouds = append(all.Clouds, *clouds[name])
	}
	return all, queues
}

// within returns the part of a time that is in another one.
func within(from, until, begin, end time.Time) (time.Time, time.Time) {
	if from.Before(begin) {
		from = begin
	}
	if until.After(end) {
		until = end
	}
	return from, until
}
