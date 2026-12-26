package controller

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/policy"
)

const (
	day = 24 * time.Hour
	// holdFor is how long after the start no VM is created while the VM hours before it cannot be read. So a controller that ends again
	// and again cannot create VMs each time.
	holdFor = 10 * time.Minute
	// countPause is the longest pause between two attempts to read them.
	countPause = 15 * time.Minute
)

// past is what is known about the VM hours before the start of this controller.
type past struct {
	start time.Time // of this controller
	read  bool      // the cloud has told which VMs there were
	since time.Time // the VMs before this are not known
}

// countPast asks the cloud which VMs existed before this controller, until it answers. After a day that does not matter any more.
func (c *Controller) countPast(ctx context.Context) {
	for wait := failPause; ; wait = min(2*wait, countPause) {
		call, cancel := context.WithTimeout(ctx, callTime)
		lives, since, err := c.cloud.Lives(call)
		cancel()
		if err == nil {
			c.mu.Lock()
			c.addPast(lives, since, time.Now())
			c.mu.Unlock()
			c.tell()
			return
		}
		if ctx.Err() != nil {
			return
		}
		c.log.Error("the VM hours before this start are not known", "error", err)
		if errors.Is(err, cloud.ErrForbidden) {
			wait = countPause
		}
		if !pause(ctx, wait) || time.Since(c.past.start) > day {
			return
		}
	}
}

// addPast counts the VMs that this controller has never seen. The lock must be held, and the cloud's list of VMs must be known.
func (c *Controller) addPast(lives map[string]cloud.Life, since, now time.Time) {
	name := regexp.MustCompile("^" + regexp.QuoteMeta(c.settings.Fleet) + "-[0-9a-f]{8}$") // as create makes them
	longest := time.Duration(0)
	for _, p := range c.settings.Policy.Profiles {
		longest = max(longest, p.MaxAge+jobTime)
	}
	known := map[string]bool{}
	for _, s := range c.spans {
		known[s.VM] = true
	}
	var found []policy.Span
	for vm, life := range lives {
		if known[vm] || !name.MatchString(vm) {
			continue
		}
		s := policy.Span{VM: vm, From: life.From, Until: life.Until}
		if s.From.IsZero() {
			s.From = since // what was before counts as unknown
		}
		if s.Until.IsZero() {
			// It is gone, and nobody knows since when. The cloud deletes every VM after its maximum run time.
			s.Until = s.From.Add(longest)
			if s.Until.After(now) {
				s.Until = now
			}
		}
		if s.Until.After(s.From) && now.Sub(s.Until) < day {
			c.spans = append(c.spans, &s)
			found = append(found, s)
		}
	}
	c.past.read, c.past.since = true, since
	c.log.Info("VM hours before this start counted", "vms", len(found), "hours", fmt.Sprintf("%.1f", policy.Hours(found, now)),
		"complete", c.unknown(now).IsZero())
}

// unknown returns the time before which VMs may have existed in the last 24 hours that nobody knows, or zero. The lock must be held.
func (c *Controller) unknown(now time.Time) time.Time {
	if s := c.past.since; s.After(later(now.Add(-day), c.born())) {
		return s
	}
	return time.Time{}
}

// born returns when the first scale set of the fleet was created, or zero if that is not known. Before it there were no VMs.
func (c *Controller) born() (first time.Time) {
	for _, q := range c.queues {
		if q.set == nil || q.set.Created().IsZero() {
			return time.Time{}
		}
		if at := q.set.Created(); first.IsZero() || at.Before(first) {
			first = at
		}
	}
	return first
}

// holds tells whether no VM may be created yet, because the cloud may still say how many there were.
func (c *Controller) holds(now time.Time) bool {
	return !c.past.read && now.Sub(c.past.start) < holdFor
}

// assumed returns the VM hours that count for the time of which nothing is known. The lock must be held.
func (c *Controller) assumed(now time.Time) float64 {
	if c.holds(now) {
		return c.settings.Policy.MaxVMHours
	}
	if since := c.unknown(now); !since.IsZero() {
		return policy.Assumed(c.settings.Policy, c.born(), since, now)
	}
	return 0
}

// pastProblem says for people why the VM hours are not complete, or nothing. The lock must be held.
func (c *Controller) pastProblem(now time.Time) string {
	since := c.unknown(now)
	at := since.UTC().Format("2 Jan 15:04 UTC")
	switch {
	case c.holds(now):
		return "The cloud has not said yet which VMs existed before this controller started. No new VM is created before it does, or before " +
			c.past.start.Add(holdFor).UTC().Format("15:04 UTC") + "."
	case since.IsZero():
		return ""
	case !c.past.read:
		return "The cloud does not say which VMs existed before this controller started, " + at + "."
	default:
		return "The cloud does not remember which VMs existed before " + at + "."
	}
}

// replace forgets what the cloud's past says about a VM that is in its list all the same. The lock must be held.
func (c *Controller) replace(v *vm) {
	c.spans = slices.DeleteFunc(c.spans, func(s *policy.Span) bool { return s.VM == v.Name })
	c.spans = append(c.spans, v.span)
}
