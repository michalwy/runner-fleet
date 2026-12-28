package pretend

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
)

const (
	containerTime = time.Second     // to start one
	connectTime   = 4 * time.Second // until its runner can take a job
)

// Containers pretends to be Docker on one VM. Its containers run the pretended runner of the pretended GitHub.
type Containers struct {
	// Bad says whether a container ends before its runner has connected.
	Bad func() bool
	// Used is what each job uses, if that is known.
	Used cloud.Usage

	github *GitHub
	vm     context.Context // ends with the VM
	state
	all map[string]*container
}

type container struct {
	stop context.CancelCauseFunc
	busy bool
	done error
}

// NewContainers returns a Docker without containers.
func NewContainers(vm context.Context, g *GitHub) *Containers {
	return &Containers{github: g, vm: vm, all: map[string]*container{}}
}

// Prepare has nothing to do.
func (c *Containers) Prepare(context.Context) error { return nil }

// List names all containers.
func (c *Containers) List(context.Context) ([]string, error) {
	c.Lock()
	defer c.Unlock()
	return slices.Sorted(maps.Keys(c.all)), nil
}

// Start runs a runner.
func (c *Containers) Start(_ context.Context, r cloud.Runner, _ cloud.JobLimits) error {
	c.Lock()
	defer c.Unlock()
	if c.all[r.Name] != nil {
		return fmt.Errorf("the name %s is taken", r.Name)
	}
	ctx, stop := context.WithCancelCause(c.vm)
	n := &container{stop: stop}
	c.all[r.Name] = n
	bad := c.Bad != nil && c.Bad()
	go func() {
		defer stop(nil)
		err := errors.New("exited")
		select {
		case <-ctx.Done():
		case <-time.After(containerTime + connectTime):
			if !bad {
				err = c.github.Run(ctx, r.Config, func() {
					c.Lock()
					defer c.Unlock()
					n.busy = true
					c.change()
				})
			}
		}
		c.Lock()
		defer c.Unlock()
		n.done = errors.Join(err, errors.New("exited"))
		c.change()
	}()
	return nil
}

// Watch follows a runner to its end.
func (c *Containers) Watch(ctx context.Context, name string, busy func()) error {
	c.Lock()
	defer c.Unlock()
	for told := false; ; {
		n := c.all[name]
		if n == nil {
			return errors.New("no such container")
		}
		if n.busy && !told {
			told = true
			c.Unlock()
			busy()
			c.Lock()
		}
		if n.done != nil {
			return n.done
		}
		if !c.wait(ctx, nil) {
			return ctx.Err()
		}
	}
}

// Usage is always the same, once there is a job.
func (c *Containers) Usage(name string) cloud.Usage {
	c.Lock()
	defer c.Unlock()
	if n := c.all[name]; n != nil && n.busy {
		return c.Used
	}
	return cloud.Usage{}
}

// Interrupt stops a runner politely.
func (c *Containers) Interrupt(_ context.Context, name string) error {
	c.Lock()
	defer c.Unlock()
	if n := c.all[name]; n != nil {
		n.stop(ErrPolite)
	}
	return nil
}

// Remove stops a runner without a word.
func (c *Containers) Remove(_ context.Context, name string) error {
	c.Lock()
	defer c.Unlock()
	if n := c.all[name]; n != nil {
		n.stop(errors.New("removed"))
		delete(c.all, name)
		c.change()
	}
	return nil
}
