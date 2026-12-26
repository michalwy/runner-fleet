package controller

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/status"
)

var states = map[policy.Phase]string{
	policy.Starting: status.Starting, policy.Ready: status.Ready, policy.Broken: status.Broken, policy.Deleting: status.Deleting,
}

// Status is a copy of what the controller knows now.
func (c *Controller) Status() status.Fleet {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	s := c.settings
	known := c.state(now)
	f := status.Fleet{
		Name: s.Fleet, Now: now, Active: c.leads() && c.listed, CloudAnswered: c.cloudAnswered,
		MaxVMs: s.Policy.MaxVMs, VMHours: known.VMHours, MaxVMHours: s.Policy.MaxVMHours,
	}
	busy := map[*queue]int{}
	for _, name := range slices.Sorted(maps.Keys(c.vms)) {
		v := c.vms[name]
		one := status.VM{
			Name: name, Profile: v.profile, Machine: v.machine, State: states[v.phase],
			Created: v.created, IdleSince: v.idleSince, Slots: v.slots,
		}
		for _, r := range v.runners {
			runner := status.Runner{Name: r.Name, Repository: r.Repository, Started: r.Started, Busy: r.busy, Job: r.job.Name}
			if r.job.Run != 0 {
				runner.URL = fmt.Sprintf("%s/%s/actions/runs/%d", s.GitHubURL, r.Repository, r.job.Run)
			}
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
			Waiting: max(0, own.wanted-len(own.lost)-busy[own]), Running: busy[own], Missing: len(own.lost), Totals: own.totals,
		}
		if own.set != nil {
			q.Answered = own.set.Answered()
		}
		q.Totals.Finished = maps.Clone(q.Totals.Finished)
		f.Queues = append(f.Queues, q)
	}
	for _, name := range slices.Sorted(maps.Keys(s.Profiles)) {
		own, rules := s.Profiles[name], s.Policy.Profiles[name]
		p := status.Profile{
			Name: name, Slots: rules.Slots, JobMemory: own.Limits.Memory, DockerMemory: own.Limits.DockerMemory,
			IdleTimeout: rules.IdleTimeout, MaxAge: rules.MaxAge,
		}
		for i, m := range own.Machines {
			candidate := status.Candidate{Machine: status.Machine{Type: m.Type, Zone: m.Zone, Spot: m.Spot}}
			if b := c.blocks[policy.CandidateID{Profile: name, Index: i}]; b != nil && b.until.After(now) {
				candidate.AloneUntil, candidate.Reason = b.until, b.reason
			}
			p.Candidates = append(p.Candidates, candidate)
		}
		f.Profiles = append(f.Profiles, p)
	}
	return f
}
