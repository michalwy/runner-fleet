// Package dryrun lets the real controller work without changing anything: the jobs are real, but the VMs and the runners exist only
// here. GitHub is only asked, and no cloud is needed at all.
package dryrun

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/controller"
	"github.com/michalwy/runner-fleet/internal/github"
)

// How long the real things took in milestone 0.
const (
	createTime = 12 * time.Second
	bootTime   = 45 * time.Second // from the request until the agent reports
	runnerTime = 12 * time.Second // from the order until the runner is ready
	askEvery   = 30 * time.Second
)

// World has all imagined VMs, whatever cloud they belong to.
type World struct {
	mu     sync.Mutex
	vms    map[cloud.Ref]*vm
	queues []*queue
	lastID int64
}

type vm struct {
	in string // the name of its cloud
	cloud.VM
	ready     time.Time
	idleSince time.Time
	seen      map[string]time.Time // since when a runner is ordered
}

// New returns a world without VMs.
func New() *World { return &World{vms: map[cloud.Ref]*vm{}} }

// Cloud returns the part of the world that is one cloud.
func (w *World) Cloud(name string) cloud.Provider { return part{w, name} }

type part struct {
	*World
	name string
}

// List is part of cloud.Provider.
func (p part) List(context.Context) ([]cloud.VM, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var all []cloud.VM
	for _, v := range p.vms {
		if v.in == p.name {
			all = append(all, v.VM)
		}
	}
	return all, nil
}

// Create is part of cloud.Provider.
func (w *World) Create(ctx context.Context, spec cloud.Spec) error {
	now := time.Now()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(createTime):
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ref := cloud.Ref{Zone: spec.Machine.Zone, Name: spec.Name}
	w.vms[ref] = &vm{
		in: spec.Machine.Cloud,
		VM: cloud.VM{
			Ref: ref, Profile: spec.Profile, Variant: spec.Variant, Type: spec.Machine.Type, Spot: spec.Machine.Spot, Created: now, Orders: spec.Orders,
		},
		ready: now.Add(bootTime), idleSince: now.Add(bootTime), seen: map[string]time.Time{},
	}
	return nil
}

// Delete is part of cloud.Provider.
func (w *World) Delete(_ context.Context, ref cloud.Ref) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.vms, ref)
	return nil
}

// Send is part of cloud.Provider.
func (w *World) Send(_ context.Context, ref cloud.Ref, orders cloud.Orders) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	v := w.vms[ref]
	if v == nil {
		return cloud.ErrNotFound
	}
	v.Orders = orders
	for _, r := range orders.Runners {
		if v.seen[r.Name].IsZero() {
			v.seen[r.Name] = time.Now()
		}
	}
	return nil
}

// Taken is part of cloud.Provider. An imagined VM is never taken back.
func (w *World) Taken(context.Context, time.Time) (map[string]time.Time, error) { return nil, nil }

// Lives is part of cloud.Provider. The imagined VMs end with the program, so there were none before.
func (w *World) Lives(context.Context) (map[string]cloud.Life, time.Time, error) {
	return nil, time.Time{}, nil
}

// Report is part of cloud.Provider.
func (w *World) Report(_ context.Context, ref cloud.Ref) (*cloud.Report, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	v := w.vms[ref]
	if v == nil {
		return nil, cloud.ErrNotFound
	}
	if time.Now().Before(v.ready) {
		return nil, nil
	}
	r := &cloud.Report{Seq: v.Orders.Seq, Runners: map[string]cloud.Status{}, IdleSince: v.idleSince}
	for _, o := range v.Orders.Runners {
		r.Runners[o.Name] = w.status(o.Name)
	}
	return r, nil
}

func (w *World) status(runner string) cloud.Status {
	for _, q := range w.queues {
		if r := q.runners[runner]; r != nil {
			switch {
			case r.done:
				return cloud.Done
			case r.job != 0:
				return cloud.Busy
			}
		}
	}
	return cloud.Waiting
}

// up tells whether a runner could work by now.
func (w *World) up(runner string, now time.Time) bool {
	for _, v := range w.vms {
		if ordered, ok := v.seen[runner]; ok {
			return !now.Before(v.ready) && now.Sub(ordered) >= runnerTime
		}
	}
	return false
}

// rests notes that a runner has just finished.
func (w *World) rests(runner string, now time.Time) {
	for _, v := range w.vms {
		if _, ok := v.seen[runner]; ok {
			v.idleSince = now
		}
	}
}

// Repository is the part of github.Repository that a dry run needs. Both only read.
type Repository interface {
	IsPrivate(ctx context.Context) (bool, error)
	Live(ctx context.Context) ([]github.Live, error)
}

// Source is a repository whose jobs get imagined runners. It is a controller.Source.
type Source struct {
	Repository
	world  *World
	labels map[string]string

	mu    sync.Mutex // one question for all queues
	asked time.Time
	live  []github.Live
}

// Source returns one. The labels say, by profile, which jobs count if it is not the name of the profile that they have in runs-on.
func (w *World) Source(r Repository, labels map[string]string) *Source {
	return &Source{Repository: r, world: w, labels: labels}
}

// ScaleSet creates nothing. It returns the place where the jobs for one profile arrive.
func (s *Source) ScaleSet(_ context.Context, profile string) (controller.ScaleSet, error) {
	label := profile
	if l := s.labels[profile]; l != "" {
		label = l
	}
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	q := &queue{world: s.world, source: s, profile: profile, label: label, runners: map[string]*runner{}, live: map[int64]github.Live{}}
	s.world.queues = append(s.world.queues, q)
	return q, nil
}

// A dry run loses no jobs, so nobody asks for these. They make sure that it never changes anything.
var errDry = errors.New("not in a dry run")

// Runs is part of controller.Source.
func (s *Source) Runs(context.Context, time.Time) ([]github.Run, error) { return nil, errDry }

// Ended is part of controller.Source. No job ended on an imagined runner before the start.
func (s *Source) Ended(_ context.Context, since time.Time, _ func(string) bool) ([]github.EndedJob, time.Time, error) {
	return nil, since, nil
}

// Queued is part of controller.Source. The imagined runners know how long their jobs waited.
func (s *Source) Queued(context.Context, int64) (map[string]github.QueuedJob, error) {
	return nil, errDry
}

// Run is part of controller.Source.
func (s *Source) Run(context.Context, int64) (github.Run, error) { return github.Run{}, errDry }

// Jobs is part of controller.Source.
func (s *Source) Jobs(context.Context, int64, int) ([]github.RunJob, error) { return nil, errDry }

// RepeatJob is part of controller.Source.
func (s *Source) RepeatJob(context.Context, int64) error { return errDry }

// RepeatFailed is part of controller.Source.
func (s *Source) RepeatFailed(context.Context, int64) error { return errDry }

// Live is part of controller.Source. A real job runs on an imagined runner or waits for one, whatever it does in reality.
func (s *Source) Live(ctx context.Context) ([]github.Live, error) {
	live, _, err := s.jobs(ctx)
	if err != nil {
		return nil, err
	}
	live = slices.Clone(live)
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	for i := range live {
		l := &live[i]
		l.Runner, l.Started = "", time.Time{}
		for _, q := range s.world.queues {
			if q.source != s || !slices.Contains(l.Labels, q.label) {
				continue
			}
			l.Labels = append(slices.Clone(l.Labels), q.profile)
			for name, r := range q.runners {
				if r.job == l.ID && !r.done {
					l.Runner, l.Started = name, r.since
				}
			}
		}
	}
	return live, nil
}

// jobs returns those that wait or run, and when GitHub said so.
func (s *Source) jobs(ctx context.Context) ([]github.Live, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now := time.Now(); s.asked.IsZero() || now.Sub(s.asked) >= askEvery {
		live, err := s.Repository.Live(ctx)
		if err != nil {
			return nil, now, err
		}
		s.live, s.asked = live, now
	}
	return s.live, s.asked, nil
}

type queue struct {
	world   *World
	source  *Source
	profile string
	label   string

	// The lock of the world guards the rest.
	runners  map[string]*runner
	live     map[int64]github.Live
	capacity int
	answered time.Time
}

type runner struct {
	id     int64
	job    int64
	done   bool
	since  time.Time // it has the job
	waited time.Duration
}

// Listen asks for the real jobs again and again. An imagined runner takes a job as soon as it could, and has it until the real one ends.
// A job that ends before an imagined runner could take it is forgotten.
func (q *queue) Listen(ctx context.Context, handle func(github.Update)) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	last := -1
	for {
		live, asked, err := q.source.jobs(ctx)
		if err != nil {
			return err
		}
		now := time.Now()
		var u github.Update
		if q.Answered() != asked {
			u.Finished = q.take(live, asked)
		}
		u.Wanted, u.Started = q.work(now)
		if u.Wanted != last || len(u.Started)+len(u.Finished) > 0 {
			last = u.Wanted
			handle(u)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// take compares the real jobs with those that are known.
func (q *queue) take(live []github.Live, now time.Time) (finished []github.Finished) {
	q.world.mu.Lock()
	defer q.world.mu.Unlock()
	q.answered = now
	next := map[int64]github.Live{}
	for _, l := range live {
		if slices.Contains(l.Labels, q.label) {
			next[l.ID] = l
		}
	}
	for _, name := range slices.Sorted(maps.Keys(q.runners)) {
		r := q.runners[name]
		if _, goes := next[r.job]; r.job != 0 && !r.done && !goes {
			r.done = true
			q.world.rests(name, now)
			finished = append(finished, github.Finished{
				Runner: name, Job: q.live[r.job].Job, Result: "ended", Began: r.since, At: now,
				Ran: max(0, now.Sub(r.since)), Wait: github.Wait{Waited: r.waited},
			})
		}
	}
	q.live = next
	return finished
}

// work gives waiting jobs to runners that are up, the oldest job first.
func (q *queue) work(now time.Time) (wanted int, started []github.Started) {
	q.world.mu.Lock()
	defer q.world.mu.Unlock()
	taken := map[int64]bool{}
	for _, r := range q.runners {
		if !r.done {
			taken[r.job] = true
		}
	}
	var waiting []github.Live
	for _, l := range q.live {
		if !taken[l.ID] {
			waiting = append(waiting, l)
		}
	}
	slices.SortFunc(waiting, func(a, b github.Live) int { return cmp.Or(a.Queued.Compare(b.Queued), cmp.Compare(a.ID, b.ID)) })
	for _, name := range slices.Sorted(maps.Keys(q.runners)) {
		r := q.runners[name]
		if len(waiting) > 0 && r.job == 0 && q.world.up(name, now) {
			r.job, r.since, r.waited = waiting[0].ID, now, max(time.Millisecond, now.Sub(waiting[0].Queued))
			started = append(started, github.Started{Runner: name, Job: waiting[0].Job, At: now, Wait: github.Wait{Waited: r.waited}})
			waiting = waiting[1:]
		}
	}
	return min(len(q.live), max(q.capacity, len(q.live)-len(waiting))), started
}

// SetCapacity says how many jobs may count.
func (q *queue) SetCapacity(n int) {
	q.world.mu.Lock()
	defer q.world.mu.Unlock()
	q.capacity = n
}

// NewRunner imagines a runner.
func (q *queue) NewRunner(_ context.Context, name string) (id int64, config string, err error) {
	q.world.mu.Lock()
	defer q.world.mu.Unlock()
	q.world.lastID++
	q.runners[name] = &runner{id: q.world.lastID}
	return q.world.lastID, "imagined", nil
}

// RemoveRunner forgets a runner without a job.
func (q *queue) RemoveRunner(_ context.Context, id int64) error {
	q.world.mu.Lock()
	defer q.world.mu.Unlock()
	for name, r := range q.runners {
		if r.id == id {
			if r.job != 0 && !r.done {
				return github.ErrBusy
			}
			delete(q.runners, name)
		}
	}
	return nil
}

// Created is not known.
func (q *queue) Created() time.Time { return time.Time{} }

// Answered is when GitHub last said which jobs there are.
func (q *queue) Answered() time.Time {
	q.world.mu.Lock()
	defer q.world.mu.Unlock()
	return q.answered
}
