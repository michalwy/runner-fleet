// Package controller keeps the fleet as large as GitHub's waiting jobs need it. It listens to GitHub, watches the cloud, asks the
// policy what to do, and does it. It has no database: after a restart it reads everything back from the cloud and from GitHub.
package controller

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/status"
)

const (
	decideEvery  = 15 * time.Second
	listEvery    = 30 * time.Second
	privateEvery = time.Hour
	// jobTime is how long a job may run by GitHub's default. The cloud deletes a VM that is older than its maximum age by this.
	jobTime = 6 * time.Hour
	// lostFor is how long a lost job is subtracted from GitHub's number, if GitHub does not say before that it ended.
	lostFor = 15 * time.Minute
	// callTime limits every call to the cloud, the creation of a VM included.
	callTime = 5 * time.Minute
)

// Settings are the part of the configuration that the controller needs.
type Settings struct {
	Fleet      string
	GitHubURL  string // for links
	Repository string
	Profile    string
	Policy     policy.Settings
	Limits     cloud.JobLimits
	Machines   []cloud.Machine // the candidates, in order
}

// Repository is the part of github.Repository that the controller needs.
type Repository interface {
	IsPrivate(ctx context.Context) (bool, error)
}

// ScaleSet is the part of github.ScaleSet that the controller needs.
type ScaleSet interface {
	Listen(ctx context.Context, handle func(github.Update)) error
	SetCapacity(n int)
	NewRunner(ctx context.Context, name string) (id int64, config string, err error)
	RemoveRunner(ctx context.Context, id int64) error
	Answered() time.Time
}

// Controller runs one fleet.
type Controller struct {
	settings Settings
	cloud    cloud.Provider
	repo     Repository
	set      ScaleSet
	log      *slog.Logger

	news    chan struct{} // something changed, decide
	active  chan struct{} // closed with the first session
	workers sync.WaitGroup

	mu            sync.Mutex
	heard         bool // there is a session with GitHub, so no other controller works on this fleet
	listed        bool // the VMs are known
	public        bool // the repository; then nothing new starts
	wanted        int
	totals        status.Totals
	cloudAnswered time.Time
	lost          map[string]time.Time // runners that vanished with their job, and when
	vms           map[string]*vm       // by name
	spans         []*policy.Span
	blocks        []block // of the candidates
}

// block keeps a candidate that did not work alone for a while.
type block struct {
	until    time.Time
	failures int
	reason   string
}

// New returns a controller that does nothing yet.
func New(s Settings, c cloud.Provider, r Repository, set ScaleSet, log *slog.Logger) *Controller {
	return &Controller{
		settings: s, cloud: c, repo: r, set: set, log: log, news: make(chan struct{}, 1), active: make(chan struct{}),
		lost: map[string]time.Time{}, vms: map[string]*vm{}, blocks: make([]block, len(s.Machines)),
	}
}

// ErrPublic means that anyone could run code on the VMs through a pull request.
var ErrPublic = errors.New("the repository is public; runner-fleet serves private ones only")

// Run works until the context ends. The VMs and their jobs go on then, and the next controller takes over.
//
// The session with GitHub is the lock between two controllers. Without it this one changes nothing. Before its first session it does
// not even look at the VMs, because another controller may be changing them. If somebody else has the session later, what this one
// knows is old, so Run ends with github.ErrTaken and should be started again.
func (c *Controller) Run(ctx context.Context) error {
	private, err := c.repo.IsPrivate(ctx)
	if err != nil {
		return err
	}
	if !private {
		return ErrPublic
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer c.workers.Wait()
	defer stop(nil)
	c.workers.Go(func() { stop(c.listen(ctx)) })
	select {
	case <-ctx.Done():
		return ending(ctx)
	case <-c.active:
	}
	c.workers.Go(func() {
		every(ctx, listEvery, func() {
			if err := c.list(ctx); err != nil && ctx.Err() == nil {
				c.log.Error("the cloud does not say which VMs exist", "error", err)
			}
		})
	})
	c.workers.Go(func() {
		every(ctx, privateEvery, func() { c.checkPrivate(ctx) })
	})
	tick := time.NewTicker(decideEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ending(ctx)
		case <-c.news:
		case <-tick.C:
		}
		c.decide(ctx)
	}
}

// ending is nil when somebody wanted the end.
func ending(ctx context.Context) error {
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// every does something now and then again and again.
func every(ctx context.Context, d time.Duration, f func()) {
	tick := time.NewTicker(d)
	defer tick.Stop()
	for {
		f()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (c *Controller) tell() {
	select {
	case c.news <- struct{}{}:
	default:
	}
}

func (c *Controller) checkPrivate(ctx context.Context) {
	private, err := c.repo.IsPrivate(ctx)
	if err != nil {
		if ctx.Err() == nil {
			c.log.Error("GitHub does not say whether the repository is private", "error", err)
		}
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.public == private {
		c.public = !private
		if c.public {
			c.log.Error("paused", "reason", ErrPublic.Error())
		} else {
			c.log.Info("the repository is private again")
		}
		c.tell()
	}
}

// listen keeps the session with GitHub open. It returns an error if somebody else took it.
func (c *Controller) listen(ctx context.Context) error {
	was := false
	for pause := time.Second; ; pause = min(2*pause, 30*time.Second) {
		err := c.set.Listen(ctx, func(u github.Update) {
			if !was {
				was = true
				close(c.active)
			}
			pause = time.Second
			c.hear(u)
		})
		c.mu.Lock()
		c.heard = false
		c.mu.Unlock()
		if ctx.Err() != nil {
			return nil
		}
		if was && errors.Is(err, github.ErrTaken) {
			return err
		}
		c.log.Error("not listening to GitHub; nothing is decided until it works again", "error", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(pause):
		}
	}
}

func (c *Controller) hear(u github.Update) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.heard {
		c.log.Info("listening to GitHub", "wanted", u.Wanted)
	}
	c.heard, c.wanted = true, u.Wanted
	for _, s := range u.Started {
		if s.Waited > 0 {
			c.totals.Waits.Add(s.Waited)
		}
		if v, r := c.runner(s.Runner); r != nil {
			r.job = s.Job
			c.gotJob(v, r)
		}
	}
	for _, f := range u.Finished {
		delete(c.lost, f.Runner)
		c.totals.Finish(f.Result)
		c.log.Info("job finished", "runner", f.Runner, "job", f.Job.Name, "result", f.Result)
		if v, r := c.runner(f.Runner); r != nil {
			v.drop(r)
			v.idleSince = later(v.idleSince, time.Now())
		}
	}
	c.tell()
}

func (c *Controller) runner(name string) (*vm, *runner) {
	for _, v := range c.vms {
		for _, r := range v.runners {
			if r.Name == name {
				return v, r
			}
		}
	}
	return nil, nil
}

func (c *Controller) gotJob(v *vm, r *runner) {
	if !r.busy {
		r.busy = true
		c.log.Info("job started", "vm", v.Name, "runner", r.Name)
		if v.candidate >= 0 {
			c.blocks[v.candidate] = block{} // it works
		}
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// decide asks the policy and starts what it says. Nothing here waits for the cloud or for GitHub.
func (c *Controller) decide(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.heard || !c.listed || ctx.Err() != nil {
		return
	}
	now := time.Now()
	d := policy.Decide(c.settings.Policy, c.state(now))
	for _, a := range d.Start {
		v := c.vms[a.VM]
		r := &runner{Runner: cloud.Runner{Name: v.Name + "-" + random(2), Started: now.UTC()}}
		v.runners = append(v.runners, r)
		v.wake()
		c.log.Info("start runner", "vm", v.Name, "runner", r.Name, "reason", a.Reason)
	}
	for _, a := range d.Create {
		c.create(ctx, a, now)
	}
	for _, a := range d.Delete {
		v := c.vms[a.VM]
		c.log.Info("delete VM", "vm", v.Name, "reason", a.Reason)
		if a.Failed {
			c.block(v.candidate, a.Reason)
		}
		v.before, v.phase = v.phase, policy.Deleting
		v.wake()
	}
	if c.public {
		d.Capacity = 0
	}
	c.set.SetCapacity(d.Capacity)
}

func (c *Controller) state(now time.Time) policy.State {
	maps.DeleteFunc(c.lost, func(_ string, since time.Time) bool { return now.Sub(since) > lostFor })
	c.spans = slices.DeleteFunc(c.spans, func(s *policy.Span) bool { return !s.Until.IsZero() && now.Sub(s.Until) > 24*time.Hour })
	s := policy.State{Now: now, Wanted: c.wanted, Lost: len(c.lost)}
	if c.public {
		s.Wanted = 0
	}
	for _, b := range c.blocks {
		s.Blocked = append(s.Blocked, b.until)
	}
	var spans []policy.Span
	for _, p := range c.spans {
		spans = append(spans, *p)
	}
	s.VMHours = policy.Hours(spans, now)
	for _, name := range slices.Sorted(maps.Keys(c.vms)) {
		v := c.vms[name]
		p := policy.VM{Name: name, Phase: v.phase, Created: v.created, IdleSince: v.idleSince}
		for _, r := range v.runners {
			p.Runners = append(p.Runners, policy.Runner{Started: r.Started, Busy: r.busy})
		}
		s.VMs = append(s.VMs, p)
	}
	return s
}

func (c *Controller) create(ctx context.Context, a policy.Create, now time.Time) {
	m := c.settings.Machines[a.Candidate]
	v := newVM(cloud.Ref{Zone: m.Zone, Name: c.settings.Fleet + "-" + random(4)}, now)
	v.machine = status.Machine{Type: m.Type, Zone: m.Zone, Spot: m.Spot}
	v.candidate, v.span = a.Candidate, &policy.Span{From: now}
	c.vms[v.Name] = v
	c.spans = append(c.spans, v.span)
	c.log.Info("create VM", "vm", v.Name, "type", m.Type, "zone", m.Zone, "spot", m.Spot, "reason", a.Reason)
	c.workers.Go(func() {
		if c.build(ctx, v, m) {
			c.tend(ctx, v)
		}
	})
}

// block leaves a candidate alone: one minute after the first failure, then longer. The lock must be held.
func (c *Controller) block(candidate int, reason string) {
	if candidate < 0 {
		return // from before a restart
	}
	b := &c.blocks[candidate]
	if time.Now().Before(b.until) {
		return // several failed at once
	}
	pause := min(time.Minute<<min(b.failures, 4), 15*time.Minute)
	b.failures++
	b.until, b.reason = time.Now().Add(pause), reason
	m := c.settings.Machines[candidate]
	c.log.Warn("this kind of VM is left alone", "type", m.Type, "zone", m.Zone, "spot", m.Spot, "for", pause.String(), "reason", reason)
}

// random returns 2n characters.
func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // it never fails
	return hex.EncodeToString(b)
}

// list compares the cloud's list with what the controller knows.
func (c *Controller) list(ctx context.Context) error {
	began := time.Now()
	call, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()
	vms, err := c.cloud.List(call)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, found := range vms {
		seen[found.Name] = true
		c.mu.Lock()
		v := c.vms[found.Name]
		c.mu.Unlock()
		if v == nil {
			if v, err = c.adopt(call, found); err != nil {
				return fmt.Errorf("take over %s: %w", found.Ref, err)
			}
			c.mu.Lock()
			c.vms[v.Name] = v
			c.spans = append(c.spans, v.span)
			c.mu.Unlock()
			c.workers.Go(func() { c.tend(ctx, v) })
		}
		c.mu.Lock()
		if found.Stopped && !v.guarded {
			c.log.Warn("the VM has stopped", "vm", v.Name)
			c.lose(v)
			v.phase, v.guarded = policy.Deleting, true
			v.wake()
		}
		c.mu.Unlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, v := range c.vms {
		// A VM that was created while the cloud made its list may be missing in it.
		if !seen[name] && !v.exists.IsZero() && v.exists.Before(began) {
			c.log.Info("the VM is gone", "vm", name)
			c.lose(v)
			c.forget(v)
		}
	}
	c.listed, c.cloudAnswered = true, time.Now()
	c.tell()
	return nil
}

// lose remembers the jobs that ran on a VM which is gone. GitHub counts them for some minutes more.
func (c *Controller) lose(v *vm) {
	for _, r := range v.runners {
		if r.busy {
			c.log.Error("job lost", "vm", v.Name, "runner", r.Name)
			c.lost[r.Name] = time.Now()
			c.totals.Lost++
		}
	}
	v.runners = nil
}

// forget ends the worker of a VM that does not exist any more.
func (c *Controller) forget(v *vm) {
	v.gone, v.span.Until = true, time.Now()
	delete(c.vms, v.Name)
	v.wake()
	c.tell()
}
