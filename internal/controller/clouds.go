package controller

import (
	"context"
	"fmt"
	"iter"
	"maps"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
)

// of returns the cloud of a VM.
func (c *Controller) of(v *vm) cloud.Provider { return c.clouds[v.machine.Cloud] }

// listed tells whether every cloud has said at least once which VMs exist. Before that nothing is created, because the VMs of a cloud that
// is silent count for the limits too. The lock must be held.
func (c *Controller) listed() bool { return len(c.answered) == len(c.clouds) }

// cloudAnswered returns when the cloud that has been silent for longest last said which VMs exist, or zero. The lock must be held.
func (c *Controller) cloudAnswered() (oldest time.Time) {
	if !c.listed() {
		return time.Time{}
	}
	for _, at := range c.answered {
		if oldest.IsZero() || at.Before(oldest) {
			oldest = at
		}
	}
	return oldest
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

// taken asks every cloud which VMs it took back. A part of the answer would look like all of it, so all have to answer.
func (c *Controller) taken(ctx context.Context, since time.Time) (map[string]time.Time, error) {
	all := map[string]time.Time{}
	for name, in := range c.clouds {
		some, err := in.Taken(ctx, since)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		c.livedIn(name, maps.Keys(some))
		maps.Copy(all, some)
	}
	return all, nil
}

// lives asks every cloud which VMs existed. It is complete only since the time when all of them are.
func (c *Controller) lives(ctx context.Context) (map[string]cloud.Life, time.Time, error) {
	all, since := map[string]cloud.Life{}, time.Time{}
	for name, in := range c.clouds {
		some, from, err := in.Lives(ctx)
		if err != nil {
			return nil, time.Time{}, fmt.Errorf("%s: %w", name, err)
		}
		c.livedIn(name, maps.Keys(some))
		maps.Copy(all, some)
		since = later(since, from)
	}
	return all, since, nil
}

// livedIn notes which cloud some VMs are or were in.
func (c *Controller) livedIn(in string, vms iter.Seq[string]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for vm := range vms {
		c.homes[vm] = in
	}
}
