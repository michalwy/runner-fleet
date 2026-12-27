package controller

import (
	"fmt"
	"iter"
	"maps"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/status"
)

// of returns the cloud of a VM.
func (c *Controller) of(v *vm) cloud.Provider { return c.clouds[v.machine.Cloud] }

// waitFor is how long the start waits for the first answer of a cloud, if that cloud does not fail before.
const waitFor = 30 * time.Second

// silentFor is how old the last answer of a cloud must be before people are told. At the start its key may come a little later than the controller.
const silentFor = 90 * time.Second

// reach is what is known about the connection to a cloud. The lock must be held.
type reach struct {
	asked    time.Time // for the first time
	answered time.Time // when it last said which VMs exist
	failed   string    // why it did not the last time, or nothing
	without  bool      // the work began before its first answer
	past     past
	unsure   chan struct{} // a job failed on a VM that is not known
	back     chan struct{} // it answers again, so its prices are worth a new try
}

// listed tells whether every cloud has said at least once which VMs exist. The lock must be held.
func (c *Controller) listed() bool {
	for _, r := range c.reach {
		if r.answered.IsZero() {
			return false
		}
	}
	return true
}

// silent tells whether a cloud has never answered and nobody waits for it any more. The lock must be held.
func (r *reach) silent(now time.Time) bool {
	return r.answered.IsZero() && !r.asked.IsZero() && (r.failed != "" || now.Sub(r.asked) >= waitFor)
}

// silentLong tells whether people should know that.
func (r *reach) silentLong(now time.Time) bool { return r.silent(now) && now.Sub(r.asked) >= silentFor }

// fullNow tells whether a cloud has as many VMs as it may have, like the policy. The lock must be held.
func (c *Controller) fullNow(name string) bool {
	most, n := c.settings.Policy.MaxVMsIn[name], 0
	for _, v := range c.vms {
		if v.machine.Cloud == name {
			n++
		}
	}
	return most > 0 && n >= most
}

// ready tells whether enough is known to decide, and how many VMs may exist that nobody knows. The VMs of a cloud that has not answered since
// the start count for the limits too. Only its own limit says how many they can be, so without one everything waits. The lock must be held.
func (c *Controller) ready(now time.Time) (unknown int, ok bool) {
	if c.listed() {
		return 0, true
	}
	for name, r := range c.reach {
		if !r.answered.IsZero() {
			continue
		}
		most := c.settings.Policy.MaxVMsIn[name]
		if most == 0 || !r.silent(now) {
			return 0, false
		}
		unknown += most
	}
	return unknown, unknown < c.settings.Policy.MaxVMs && slices.ContainsFunc(slices.Collect(maps.Values(c.reach)), func(r *reach) bool { return !r.answered.IsZero() })
}

// goWithout notes which clouds the work begins without. The lock must be held.
func (c *Controller) goWithout() {
	for name, r := range c.reach {
		if r.answered.IsZero() && !r.without {
			r.without = true
			c.log.Warn("going on without a cloud that has not answered since the start", "cloud", name, "counted_vms", c.settings.Policy.MaxVMsIn[name], "reason", r.why())
		}
	}
}

func (r *reach) why() string {
	if r.failed == "" {
		return "no answer yet"
	}
	return r.failed
}

// cloudAnswered returns when the cloud that has been silent for longest last said which VMs exist, or zero. The lock must be held.
func (c *Controller) cloudAnswered() (oldest time.Time) {
	if !c.listed() {
		return time.Time{}
	}
	for _, r := range c.reach {
		if oldest.IsZero() || r.answered.Before(oldest) {
			oldest = r.answered
		}
	}
	return oldest
}

// cloudsNow describes the clouds for people. The lock must be held.
func (c *Controller) cloudsNow(now time.Time) (all []status.Cloud) {
	_, ready := c.ready(now)
	for _, name := range slices.Sorted(maps.Keys(c.reach)) {
		r := c.reach[name]
		one := status.Cloud{Name: name, Answered: r.answered, MaxVMs: c.settings.Policy.MaxVMsIn[name], Cost: c.spent[name]}
		switch {
		case r.silentLong(now):
			one.Problem, one.Since = r.why(), r.asked
			switch {
			case ready:
				one.Unknown = one.MaxVMs
				one.Effect = fmt.Sprintf("Its VMs are not known, so %d are counted for max_vms, and a part of the VM hours is assumed. "+
					"No new VM is created there, and the other clouds go on.", one.Unknown)
			case one.MaxVMs == 0 && len(c.reach) > 1:
				one.Effect = fmt.Sprintf("Its VMs are not known, so nothing is decided before it answers. With provider.%s.max_vms the other clouds would go on.", name)
			default:
				one.Effect = "Its VMs are not known, so nothing is decided before it answers."
			}
		case !r.answered.IsZero() && r.failed != "" && now.Sub(r.answered) >= silentFor:
			one.Problem, one.Since = r.failed, r.answered
			one.Effect = "The VMs that were there are counted until it answers."
		}
		all = append(all, one)
	}
	return all
}

// home returns the cloud of a VM that may be gone, or nothing if that is not known. The lock must be held.
func (c *Controller) home(vm string) string {
	if name, ok := c.homes[vm]; ok || len(c.clouds) != 1 {
		return name
	}
	for name := range c.clouds {
		return name
	}
	return ""
}

// livedIn notes which cloud some VMs are or were in.
func (c *Controller) livedIn(in string, vms iter.Seq[string]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for vm := range vms {
		c.homes[vm] = in
	}
}
