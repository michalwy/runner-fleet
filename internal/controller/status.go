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
	busy := 0
	f := status.Fleet{
		Name: s.Fleet, Now: now, Active: c.heard && c.listed, CloudAnswered: c.cloudAnswered,
		MaxVMs: s.Policy.MaxVMs, VMHours: known.VMHours, MaxVMHours: s.Policy.MaxVMHours,
	}
	for _, name := range slices.Sorted(maps.Keys(c.vms)) {
		v := c.vms[name]
		one := status.VM{
			Name: name, Profile: s.Profile, Machine: v.machine, State: states[v.phase],
			Created: v.created, IdleSince: v.idleSince, Slots: s.Policy.Slots,
		}
		for _, r := range v.runners {
			runner := status.Runner{Name: r.Name, Repository: s.Repository, Started: r.Started, Busy: r.busy, Job: r.job.Name}
			if r.job.Run != 0 {
				runner.URL = fmt.Sprintf("%s/%s/actions/runs/%d", s.GitHubURL, s.Repository, r.job.Run)
			}
			if r.busy {
				busy++
				one.IdleSince = time.Time{}
			}
			one.Runners = append(one.Runners, runner)
		}
		f.VMs = append(f.VMs, one)
	}
	q := status.Queue{
		Repository: s.Repository, Profile: s.Profile, Listening: c.heard, Paused: c.public,
		Waiting: max(0, c.wanted-len(c.lost)-busy), Running: busy, Missing: len(c.lost), Answered: c.set.Answered(), Totals: c.totals,
	}
	q.Totals.Finished = maps.Clone(q.Totals.Finished)
	f.Queues = append(f.Queues, q)
	p := status.Profile{
		Name: s.Profile, Slots: s.Policy.Slots, JobMemory: s.Limits.Memory, DockerMemory: s.Limits.DockerMemory, IdleTimeout: s.Policy.IdleTimeout, MaxAge: s.Policy.MaxAge,
	}
	for i, m := range s.Machines {
		candidate := status.Candidate{Machine: status.Machine{Type: m.Type, Zone: m.Zone, Spot: m.Spot}}
		if b := c.blocks[i]; b.until.After(now) {
			candidate.AloneUntil, candidate.Reason = b.until, b.reason
		}
		p.Candidates = append(p.Candidates, candidate)
	}
	f.Profiles = append(f.Profiles, p)
	return f
}
