// Package simulate replays a list of jobs through the policy, with pretended VMs and a pretended clock.
package simulate

import (
	"container/heap"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/policy"
)

// Job is one job of the list: when it was queued and how long it ran.
type Job struct {
	Queued   time.Time
	Duration time.Duration
	Queue    int // where it waits, an index in the queues of the replay
}

// Delays are how long the cloud and GitHub take.
type Delays struct {
	Boot   time.Duration // from the order of a VM until its agent is ready
	Runner time.Duration // from the order of a runner until it can take a job
	Delete time.Duration // from the order to delete a VM until it costs nothing
}

// DefaultDelays follow the measurements in docs/design.md, rounded up.
var DefaultDelays = Delays{Boot: 60 * time.Second, Runner: 12 * time.Second, Delete: 45 * time.Second}

// tick is how often the controller decides without a reason to.
const tick = 15 * time.Second

// Result sums up one replay.
type Result struct {
	Jobs    int
	VMs     int           // created
	MostVMs int           // at once
	VMTime  time.Duration // all VMs together
	// SlotTime counts the VMTime of each VM as often as it has slots.
	SlotTime time.Duration
	Cost     float64       // of the VMs whose price is known, in USD
	JobTime  time.Duration // all jobs together
	Waits    []time.Duration
}

// Wait returns the waiting time that the given part of the jobs did not exceed.
func (r Result) Wait(part float64) time.Duration {
	if len(r.Waits) == 0 {
		return 0
	}
	return r.Waits[min(len(r.Waits)-1, int(part*float64(len(r.Waits))))]
}

// faults are what can go wrong. Only the tests use them.
type faults struct {
	noCapacity float64 // chance that a VM cannot be created
	noBoot     float64 // chance that a VM never gets ready
	lost       float64 // chance that a VM vanishes, for each minute of its life
	breaks     float64 // chance that a VM breaks, for each minute of its life
}

type world struct {
	settings policy.Settings
	delays   Delays
	faults   faults
	random   *rand.Rand
	check    func(policy.State, policy.Decision) error // of the tests

	now     time.Time
	events  events
	order   int
	queues  []*queue
	vms     []*vm
	spans   []policy.Span
	ways    []policy.Candidate
	runners int // ordered so far
	ticking bool
	result  Result
}

type queue struct {
	policy.Queue
	jobs    []Job
	running int
	lost    int
	room    int // what GitHub may assign; it does not tell of more jobs
}

type vm struct {
	policy.VM
	runners []*runner
	span    int
	gone    bool
	way     policy.Candidate
}

type runner struct {
	policy.Runner
	ready bool
	job   Job
}

// Run replays the jobs of some queues, which share the limits. A job takes as long as in the list, times the JobTime of its VM. Without candidates every profile has one, with the slots of its settings.
func Run(s policy.Settings, candidates []policy.Candidate, queues []policy.Queue, d Delays, jobs []Job) (Result, error) {
	return newWorld(s, candidates, queues, d, rand.New(rand.NewPCG(1, 2))).run(jobs)
}

func newWorld(s policy.Settings, candidates []policy.Candidate, queues []policy.Queue, d Delays, random *rand.Rand) *world {
	w := &world{settings: s, delays: d, random: random, ways: slices.Clone(candidates)}
	if len(w.ways) == 0 {
		for _, name := range slices.Sorted(maps.Keys(s.Profiles)) {
			w.ways = append(w.ways, policy.Candidate{ID: policy.CandidateID{Profile: name}})
		}
	}
	for _, q := range queues {
		slots := s.Profiles[q.Profile].Slots
		for _, c := range w.ways {
			if c.ID.Profile == q.Profile {
				slots = max(slots, c.Slots)
			}
		}
		w.queues = append(w.queues, &queue{Queue: q, room: s.MaxVMs * slots})
	}
	return w
}

func (w *world) run(jobs []Job) (Result, error) {
	w.result.Jobs = len(jobs)
	for _, j := range jobs {
		w.at(j.Queued, func() { q := w.queues[j.Queue]; q.jobs = append(q.jobs, j) })
	}
	for len(w.events) > 0 {
		e := heap.Pop(&w.events).(event)
		w.now = e.at
		e.do()
		if len(w.events) > 0 && w.events[0].at.Equal(w.now) {
			continue // everything of this moment first
		}
		if err := w.decide(); err != nil {
			return w.result, fmt.Errorf("%s: %w", w.now.Format(time.RFC3339), err)
		}
	}
	slices.Sort(w.result.Waits)
	return w.result, nil
}

func (w *world) decide() error {
	w.match()
	state := policy.State{Now: w.now, Seed: w.random.Uint64(), VMHours: policy.Hours(w.spans, w.now), Candidates: w.ways}
	waiting := 0
	for _, q := range w.queues {
		q.Wanted, q.Lost = max(q.running+q.lost, min(len(q.jobs)+q.running+q.lost, q.room)), q.lost
		state.Queues = append(state.Queues, q.Queue)
		waiting += len(q.jobs)
	}
	for _, v := range w.vms {
		p := v.VM
		for _, r := range v.runners {
			p.Runners = append(p.Runners, r.Runner)
		}
		state.VMs = append(state.VMs, p)
	}
	d := policy.Decide(w.settings, state)
	if w.check != nil {
		if err := w.check(state, d); err != nil {
			return err
		}
	}
	for i, served := range d.Served {
		if served {
			w.queues[i].Served = w.now
		}
		w.queues[i].Backlog, w.queues[i].room = d.Backlog[i], d.Capacity[i]
	}
	for _, a := range d.Stop {
		v := w.find(a.VM)
		v.runners = slices.DeleteFunc(v.runners, func(r *runner) bool { return r.Name == a.Runner })
		v.Used = true
	}
	for _, a := range d.Start {
		w.start(w.find(a.VM), a.Queue)
	}
	for _, a := range d.Create {
		w.create(a)
	}
	for _, a := range d.Delete {
		v := w.find(a.VM)
		v.Phase, v.runners = policy.Deleting, nil
		if a.Failed {
			w.block(v.Candidate)
		}
		w.after(w.delays.Delete, func() { w.remove(v) })
	}
	w.result.MostVMs = max(w.result.MostVMs, len(w.vms))
	w.forgetOldSpans()
	if !w.ticking && (len(w.vms) > 0 || waiting > 0) {
		w.ticking = true
		w.after(tick, func() { w.ticking = false })
	}
	return nil
}

func (w *world) find(name string) *vm {
	return w.vms[slices.IndexFunc(w.vms, func(v *vm) bool { return v.Name == name })]
}

func (w *world) chance(p float64) bool { return p > 0 && w.random.Float64() < p }

func (w *world) block(candidate policy.CandidateID) {
	i := slices.IndexFunc(w.ways, func(c policy.Candidate) bool { return c.ID == candidate })
	w.ways[i].Blocked = w.now.Add(time.Minute)
}

func (w *world) create(a policy.Create) {
	if w.chance(w.faults.noCapacity) {
		w.block(a.Candidate)
		return
	}
	w.result.VMs++
	w.spans = append(w.spans, policy.Span{From: w.now})
	way := w.ways[slices.IndexFunc(w.ways, func(c policy.Candidate) bool { return c.ID == a.Candidate })]
	v := &vm{span: len(w.spans) - 1, way: way, VM: policy.VM{
		Name: fmt.Sprintf("vm-%06d", w.result.VMs), Created: w.now,
		Profile: a.Candidate.Profile, Variant: a.Candidate.Variant, Candidate: a.Candidate, Slots: a.Slots, Cloud: way.Cloud,
	}}
	w.vms = append(w.vms, v)
	if !w.chance(w.faults.noBoot) {
		w.after(w.delays.Boot, func() {
			if v.Phase == policy.Starting {
				v.Phase, v.IdleSince = policy.Ready, w.now
			}
		})
	}
	if w.faults != (faults{}) {
		w.after(time.Minute, func() { w.mishap(v) })
	}
}

// mishap may let a VM break or vanish, once a minute.
func (w *world) mishap(v *vm) {
	if v.gone {
		return
	}
	if v.Phase == policy.Ready && w.chance(w.faults.breaks) {
		v.Phase = policy.Broken
	}
	if !w.chance(w.faults.lost) {
		w.after(time.Minute, func() { w.mishap(v) })
		return
	}
	for _, r := range v.runners {
		if r.Busy {
			// GitHub believes for 10 minutes that the job still runs. Then somebody repeats it.
			q := w.queues[r.Queue]
			q.running--
			q.lost++
			job := Job{Queued: w.now.Add(10 * time.Minute), Duration: r.job.Duration}
			w.at(job.Queued, func() { q.lost--; q.jobs = append(q.jobs, job) })
		}
	}
	w.remove(v)
}

func (w *world) remove(v *vm) {
	if v.gone {
		return
	}
	v.gone, v.runners = true, nil
	w.spans[v.span].Until = w.now
	w.result.VMTime += w.now.Sub(v.Created)
	w.result.Cost += w.now.Sub(v.Created).Hours() * v.way.Price
	w.result.SlotTime += w.now.Sub(v.Created) * time.Duration(v.Slots)
	w.vms = slices.DeleteFunc(w.vms, func(o *vm) bool { return o == v })
}

// forgetOldSpans keeps a replay of months fast. Living VMs know their span by its index, so it waits until there is none.
func (w *world) forgetOldSpans() {
	if len(w.vms) == 0 {
		w.spans = slices.DeleteFunc(w.spans, func(s policy.Span) bool { return w.now.Sub(s.Until) > 24*time.Hour })
	}
}

func (w *world) start(v *vm, queue int) {
	w.runners++
	r := &runner{Runner: policy.Runner{Name: fmt.Sprint(w.runners), Queue: queue, Started: w.now}}
	v.runners = append(v.runners, r)
	w.after(w.delays.Runner, func() { r.ready = true })
}

// match gives waiting jobs to runners, as GitHub does.
func (w *world) match() {
	for _, v := range w.vms {
		for _, r := range v.runners {
			q := w.queues[r.Queue]
			if len(q.jobs) == 0 || !r.ready || r.Busy {
				continue
			}
			r.job, r.Busy, q.jobs = q.jobs[0], true, q.jobs[1:]
			takes := r.job.Duration
			if v.way.JobTime > 0 {
				takes = time.Duration(float64(takes) * v.way.JobTime)
			}
			q.running++
			w.result.Waits = append(w.result.Waits, w.now.Sub(r.job.Queued))
			w.after(takes, func() { w.finish(v, r, takes) })
		}
	}
}

func (w *world) finish(v *vm, r *runner, took time.Duration) {
	if v.gone {
		return
	}
	w.queues[r.Queue].running--
	w.result.JobTime += took
	v.runners, v.Used = slices.DeleteFunc(v.runners, func(o *runner) bool { return o == r }), true
	if !slices.ContainsFunc(v.runners, func(o *runner) bool { return o.Busy }) {
		v.IdleSince = w.now
	}
}

type event struct {
	at    time.Time
	order int // of two events at the same time, the older one is first
	do    func()
}

func (w *world) at(t time.Time, do func()) {
	w.order++
	heap.Push(&w.events, event{t, w.order, do})
}

func (w *world) after(d time.Duration, do func()) { w.at(w.now.Add(d), do) }

type events []event

func (e events) Len() int      { return len(e) }
func (e events) Swap(i, j int) { e[i], e[j] = e[j], e[i] }
func (e events) Less(i, j int) bool {
	if e[i].at.Equal(e[j].at) {
		return e[i].order < e[j].order
	}
	return e[i].at.Before(e[j].at)
}
func (e *events) Push(x any) { *e = append(*e, x.(event)) }
func (e *events) Pop() any {
	last := (*e)[len(*e)-1]
	*e = (*e)[:len(*e)-1]
	return last
}
