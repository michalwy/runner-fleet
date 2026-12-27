package controller

import (
	"maps"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// paid is what is known about the price of a VM, which may be gone.
type paid struct {
	status.VMPrice
	seen time.Time // when it was last heard of
}

// priceNow returns what a VM costs in an hour now, or what it cost when it was created, or 0. The lock must be held.
func (c *Controller) priceNow(v *vm) float64 {
	usd := 0.0
	for _, id := range c.candidates {
		m := c.settings.Profiles[id.Profile][id.Variant].Candidates[id.Index]
		if m.Cloud != v.machine.Cloud || m.Type != v.machine.Type || m.Zone != v.machine.Zone || m.Spot != v.machine.Spot {
			continue
		}
		own := id.Profile == v.profile && id.Variant == v.variant
		if p := c.priceOf(m).USD; p > 0 && (own || usd == 0) {
			if usd = p; own {
				break
			}
		}
	}
	if usd == 0 {
		return v.price
	}
	return usd
}

// account adds up what the VMs cost since the last time. It must come before anything changes about them. The lock must be held.
func (c *Controller) account(now time.Time) {
	last := c.accounted
	c.accounted = now
	for _, v := range c.vms {
		p := status.VMPrice{VM: v.Name, USD: c.priceNow(v), Slots: v.slots}
		if p.USD == 0 {
			p.USD = c.paid[v.Name].USD // it was known before
		}
		c.paid[v.Name] = paid{p, now}
		if last.IsZero() {
			continue
		}
		hours := max(0, now.Sub(later(last, v.created)).Hours())
		c.spent[v.machine.Cloud] += hours * p.USD
		for _, r := range v.runners {
			if r.busy && r.queue != nil {
				r.queue.totals.Cost += max(0, now.Sub(later(last, r.since)).Hours()) * p.PerSlot()
			}
		}
	}
	maps.DeleteFunc(c.paid, func(_ string, p paid) bool { return now.Sub(p.seen) > day+time.Hour })
}

// addCosts adds what the last 24 hours cost to a status that has the jobs already. The past comes from the clouds, which say when there were VMs,
// from GitHub, which knows the jobs, and from whoever remembers the prices. The lock must be held.
func (c *Controller) addCosts(f *status.Fleet) {
	now := f.Now
	lives := map[string]status.Lifetime{}
	for _, s := range c.spans {
		one := status.Lifetime{VMPrice: c.paid[s.VM].VMPrice, Cloud: c.home(s.VM), From: s.From, Until: s.Until}
		if one.Until.IsZero() {
			one.Until = now
		}
		lives[s.VM] = one
	}
	var jobs []status.Work
	seen := map[string]bool{}
	used := map[string]float64{} // by VM
	// take returns what a job cost.
	take := func(runner, repository, profile string, from, until time.Time) float64 {
		vm := vmOf(runner)
		p := c.paid[vm].VMPrice
		if v, ok := lives[vm]; ok {
			// GitHub notices minutes later that a runner is gone.
			from, until = later(from, v.From), sooner(until, v.Until)
		}
		if !until.After(from) || seen[runner] {
			return 0
		}
		seen[runner] = true
		i := slices.IndexFunc(c.queues, func(q *queue) bool { return q.repo.Name == repository && q.profile == profile })
		jobs = append(jobs, status.Work{VM: vm, Queue: i, From: from, Until: until})
		usd := until.Sub(from).Hours() * p.PerSlot()
		used[vm] += usd
		return usd
	}
	for i := range f.Ended {
		if j := &f.Ended[i]; j.Ran > 0 {
			j.Cost = take(j.Runner, j.Repository, j.Profile, j.Ended.Add(-j.Ran), j.Ended)
		}
	}
	for i := range f.Current {
		if j := &f.Current[i]; j.Runner != "" && !j.Started.IsZero() {
			j.Cost = take(j.Runner, j.Repository, j.Profile, j.Started, now)
		}
	}
	for i := range f.VMs {
		v := &f.VMs[i]
		v.Cost = now.Sub(v.Created).Hours() * v.PriceNow
		// Without all of its jobs too much would look unused.
		if v.Cost > 0 && !v.Created.Before(f.EndedFrom) && now.Sub(v.Created) < status.Remembered {
			unused := max(0, v.Cost-used[v.Name])
			v.Unused = &unused
		}
	}
	var queues map[int]float64
	f.Costs, queues = status.CostsOf(now, c.unknown(now), slices.Collect(maps.Values(lives)), jobs)
	for i := range f.Queues {
		f.Queues[i].Cost = queues[i]
	}
}

func sooner(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
