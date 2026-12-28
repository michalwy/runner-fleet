package controller

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/status"
)

var states = map[policy.Phase]string{
	policy.Starting: status.Starting, policy.Ready: status.Ready, policy.Broken: status.Broken, policy.Deleting: status.Deleting,
}

// newTime is how long a controller counts at most as one that has just started. After it the page shows what is known, however little that is.
const newTime = 2 * time.Minute

// Status is a copy of what the controller knows now.
func (c *Controller) Status() status.Fleet {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.account(time.Now())
	f := c.status(time.Now())
	f.History, f.Starts, f.LongestWait = c.history.Points(), c.history.Starts(), c.history.LongestWait(f.Now)
	c.addEnded(&f)
	f.Starting = f.Now.Sub(c.made) < newTime && (!f.Active || !c.listed() || f.EndedAsked && !c.recalled)
	c.addCurrent(&f)
	c.addCosts(&f)
	countEnded(&f)
	c.refused = slices.DeleteFunc(c.refused, func(r status.Refused) bool { return f.Now.Sub(r.At) > day })
	f.Prices = c.priceLines()
	f.Taken, f.Refused = maps.Clone(c.taken), slices.Clone(c.refused)
	return f
}

func (c *Controller) runURL(repository string, run int64) string {
	if run == 0 {
		return ""
	}
	return fmt.Sprintf("%s/%s/actions/runs/%d", c.settings.GitHubURL, repository, run)
}

// Remember adds what somebody else knows about the last 24 hours, such as the controller before this one.
func (c *Controller) Remember(p status.Past) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(p.Shares) > 0 {
		c.shares = p.Shares
	}
	now := time.Now()
	for _, one := range p.Prices {
		if c.paid[one.VM].USD == 0 {
			c.paid[one.VM] = paid{one, now}
		}
	}
	for k, line := range p.Lines {
		if kind := (cloud.Kind{Type: k.Type, Zone: k.Zone}); slices.Contains(c.pricedKinds(k.Cloud), kind) {
			c.addPrices(kind, now, line...)
		}
	}
	c.history.Add(now, p.Points)
	c.recalled = c.recalled || len(p.Jobs) > 0
	c.jobs.Fill(p.Jobs)
	for _, j := range p.Jobs {
		c.triggers.Learn(j.URL, j.Trigger, now)
		if j.Ran > 0 && j.Waited > 0 && c.begun[j.Runner] == nil {
			c.know(j.Runner, j.Ended.Add(-j.Ran), j.Waited, j.Workflow)
		}
	}
}

// status does it without the history. The lock must be held.
func (c *Controller) status(now time.Time) status.Fleet {
	s := c.settings
	rules, wrong := c.rules()
	known := c.state(now)
	_, ready := c.ready(now)
	f := status.Fleet{
		Name: s.Fleet, Now: now, Active: c.leads() && ready, WaitsFor: c.waitsFor, CloudAnswered: c.cloudAnswered(), Clouds: c.cloudsNow(now),
		SoftMaxVMs: rules.SoftMaxVMs, SoftMaxWait: rules.SoftMaxWait,
		MaxVMs: s.Policy.MaxVMs, VMHours: known.VMHours, MaxVMHours: s.Policy.MaxVMHours,
		AssumedHours: known.AssumedHours, HoursProblem: c.pastProblem(now),
	}
	var hours map[kind]float64
	hours, f.NoVariant = c.hoursOf(now)
	f.Settings = changeable(s.Policy, rules, wrong)
	drained := policy.Drained(rules, known)
	busy := map[*queue]int{}
	for _, name := range slices.Sorted(maps.Keys(c.vms)) {
		v := c.vms[name]
		one := status.VM{
			Name: name, Profile: v.profile, Variant: v.variant, Machine: v.machine, State: states[v.phase], Asked: v.exists.IsZero(), Drained: drained[name],
			Created: v.created, IdleSince: v.idleSince, Slots: v.slots, Price: v.price, PriceNow: c.paid[name].USD, JobTime: v.jobTime, Choice: v.choice, ChosenBy: v.chosenBy,
		}
		if v.phase == policy.Deleting || v.phase == policy.Broken {
			one.Reason, one.Since, one.Ordered = v.why, v.since, !v.deleted.IsZero()
		}
		for _, r := range v.runners {
			runner := status.Runner{Name: r.Name, Repository: r.Repository, Started: r.Started, Busy: r.busy, Job: r.known().Name, Workflow: c.workflowOf(r), URL: c.runURL(r.Repository, r.known().Run)}
			if r.busy {
				busy[r.queue]++
				one.IdleSince = time.Time{}
			}
			one.Runners = append(one.Runners, runner)
		}
		f.VMs = append(f.VMs, one)
	}
	for _, own := range c.queues {
		q := status.Queue{
			Repository: own.repo.Name, Profile: own.profile, Priority: own.repo.Priority, Listening: own.heard, Paused: own.repo.public,
			Waiting: max(0, own.wanted-len(own.lost)-busy[own]), Running: busy[own], ForSlot: own.held, AtSoftLimit: own.soft, Missing: len(own.lost), Totals: own.totals,
		}
		if own.set != nil {
			q.Answered = own.set.Answered()
		}
		q.Totals.Finished = maps.Clone(q.Totals.Finished)
		f.Queues = append(f.Queues, q)
	}
	for _, name := range slices.Sorted(maps.Keys(c.priceless)) {
		// While the cloud does not answer at all, that is what people have to know.
		if p := c.priceless[name]; p.lasting(now) && c.reach[name].failed == "" {
			f.PriceProblems = append(f.PriceProblems, status.PriceProblem{Cloud: name, Since: p.since, Reason: p.reason()})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.Profiles)) {
		f.Profiles = append(f.Profiles, c.profile(name, rules, known, hours))
	}
	return f
}

func sharing(slots int, limits cloud.JobLimits) status.Sharing {
	return status.Sharing{Slots: slots, JobMemory: limits.Memory, DockerMemory: limits.DockerMemory}
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}

// changeable compares the settings of the configuration with those that count.
func changeable(file, now policy.Settings, wrong map[string]error) []status.Setting {
	var all []status.Setting
	values := now.Changeable()
	for i, s := range file.Changeable() {
		one := status.Setting{Name: s.Name, Value: values[i].Value, Configuration: s.Value}
		if err := wrong[s.Name]; err != nil {
			one.Problem = err.Error()
			delete(wrong, s.Name)
		}
		all = append(all, one)
	}
	for _, name := range slices.Sorted(maps.Keys(wrong)) { // somebody else wrote it, or the configuration has changed
		all = append(all, status.Setting{Name: name, Problem: wrong[name].Error()})
	}
	return all
}

// profile describes one. The lock must be held.
func (c *Controller) profile(name string, all policy.Settings, known policy.State, hours map[kind]float64) status.Profile {
	rules, choice, now := all.Profiles[name], known.Choices[name], known.Now
	p := status.Profile{
		Name: name, IdleTimeout: rules.IdleTimeout, MaxAge: rules.MaxAge, WaitForSlot: rules.WaitForSlot, Active: rules.Active(choice, now), Default: rules.Default,
		OneJob: rules.NoReuse,
	}
	if p.OneJob {
		p.WaitForSlot = 0 // it does not count
	}
	if _, exists := rules.Variants[choice.Variant]; !exists && choice.Variant != "" {
		p.Problem = fmt.Sprintf("Somebody chose %q, but the configuration has no such variant.", choice.Variant)
	}
	if p.Active == choice.Variant && p.Active != p.Default {
		p.Until = choice.Until
	}
	if known.ChoicesUnknown && len(rules.Variants) > 0 {
		p.Problem = "It is not known yet which variant was chosen."
	}
	for _, variant := range slices.Sorted(maps.Keys(c.settings.Profiles[name])) {
		own := c.settings.Profiles[name][variant]
		v := status.Variant{Name: variant}
		slots, _ := rules.SlotsOf(variant)
		v.Sharing = sharing(slots, own.Limits)
		v.SoftMaxVMs, v.SoftMaxWait = all.SoftOf(name, variant)
		v.VMHours = hours[kind{name, variant}]
		choose := rules.ChooseOf(variant)
		v.ChooseBy, v.MaxPrice, v.Similar = choose.By, choose.MaxPrice, choose.Similar
		var ways []policy.Candidate
		for i, m := range own.Candidates {
			candidate := status.Candidate{Tier: m.Tier, Machine: status.Machine{Cloud: m.Cloud, Type: m.Type, Zone: m.Zone, Spot: m.Spot}}
			if b := c.blocks[policy.CandidateID{Profile: name, Variant: variant, Index: i}]; b != nil && b.until.After(now) {
				candidate.AloneUntil, candidate.Reason = b.until, b.reason
			}
			candidate.CloudFull, candidate.CloudSilent = c.fullNow(m.Cloud), c.reach[m.Cloud].silentLong(now)
			if of := sharing(cmp.Or(m.Slots, v.Slots), own.limits(m)); of != v.Sharing {
				candidate.Own = &of
			}
			way := policy.Candidate{Tier: m.Tier, Slots: v.Of(candidate).Slots, JobTime: m.JobTime}
			p := c.priceOf(m)
			way.Price, candidate.PriceFrom, candidate.PriceSince = p.USD, p.read, p.Since
			candidate.PriceExtra = m.Extra
			candidate.JobTime, candidate.Price, candidate.Cost = m.JobTime, way.Price, way.Cost()
			ways, v.Candidates = append(ways, way), append(v.Candidates, candidate)
		}
		if choose.By != "" {
			for i, place := range choose.Places(ways) {
				v.Candidates[i].Tier, v.Candidates[i].TooDear = place, place == 0
			}
		}
		var usable []int
		var rest []policy.Candidate
		for i, m := range v.Candidates {
			if !m.Resting() {
				usable, rest = append(usable, i), append(rest, ways[i])
			}
		}
		for i, place := range choose.Places(rest) {
			v.Candidates[usable[i]].Place = place
		}
		if choose.By != "" {
			slices.SortStableFunc(v.Candidates, func(a, b status.Candidate) int {
				return cmp.Or(compareBool(a.TooDear, b.TooDear), cmp.Compare(a.Tier, b.Tier), cmp.Compare(a.Cost, b.Cost))
			})
		}
		p.Variants = append(p.Variants, v)
	}
	return p
}
