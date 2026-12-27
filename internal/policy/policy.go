// Package policy decides when VMs are created and deleted and where runners start. It is one pure function: the state and
// the time go in, the actions come out. The controller, the tests and the simulator all use it.
package policy

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"time"
)

const (
	// StartTimeout is how long a new VM may take until its agent reports. Milestone 0 measured 42 to 49 seconds.
	StartTimeout = 5 * time.Minute
	// RunnerTimeout is how long a waiting job protects a runner without a job. A healthy runner gets it within seconds.
	RunnerTimeout = 5 * time.Minute
	// TurnTime is how long the jobs of a profile without a VM wait until they take the only VM of another one with the same priority.
	// A new VM costs a minute and a half, so taking turns must not be frequent.
	TurnTime = 30 * time.Minute
	// Forever as Profile.WaitForSlot means that only the end of the other VMs of the profile ends the wait.
	Forever time.Duration = math.MaxInt64
	// withdrawnFor is how long the age of a job that is gone is remembered. GitHub withdraws a job without a runner after 5 minutes and
	// assigns it again at once; that must not begin its wait anew.
	withdrawnFor = time.Minute
	// everyJob is the capacity with a soft limit. The age of a job begins when GitHub assigns it, so none may be kept back at GitHub.
	everyJob = 1000
)

// Settings are the part of the configuration that the decisions depend on. The limits hold for all profiles together.
type Settings struct {
	MaxVMs     int
	MaxVMHours float64 // in the last 24 hours
	// SoftMaxVMs is the number of VMs from which on a new one is only for a job that has waited for SoftMaxWait, or that no VM could take.
	// 0: there is no such limit. It counts for each variant by itself, and is for those that have none of their own.
	SoftMaxVMs  int
	SoftMaxWait time.Duration
	// MaxVMsIn is the same as MaxVMs for the VMs of one cloud. One that is missing has no limit of its own.
	MaxVMsIn map[string]int
	Profiles map[string]Profile
}

// Profile is one kind of runner. Profiles do not share VMs.
type Profile struct {
	Slots       int // runners on a new VM, if there are no variants and its candidate says nothing else
	IdleTimeout time.Duration
	MaxAge      time.Duration
	WaitForSlot time.Duration      // how long jobs that would not fill a new VM wait for a slot of the others; 0: not at all
	Variants    map[string]Variant // different kinds of VMs, one of them active; empty if there is only one kind, without a name
	Default     string             // the variant that is active without a choice
	Choose      Choose             // if there are no variants
	Soft        SoftLimit          // if there are no variants
	// NoReuse gives every runner a new VM. Then waiting for a slot saves nothing, so WaitForSlot and the soft limit do not count.
	NoReuse bool
}

// Variant is one kind of VM of a profile.
type Variant struct {
	Slots  int // runners on a new VM, if its candidate says nothing else
	Choose Choose
	Soft   SoftLimit
}

// SoftLimit is what a variant has instead of Settings.SoftMaxVMs and SoftMaxWait. nil: it has nothing of its own.
type SoftLimit struct {
	MaxVMs  *int
	MaxWait *time.Duration
}

// SoftOf returns the soft limit of a variant.
func (s Settings) SoftOf(profile, variant string) (vms int, wait time.Duration) {
	p := s.Profiles[profile]
	if p.NoReuse {
		return 0, s.SoftMaxWait
	}
	own := p.Soft
	if len(p.Variants) > 0 {
		own = p.Variants[variant].Soft
	}
	vms, wait = s.SoftMaxVMs, s.SoftMaxWait
	if own.MaxVMs != nil {
		vms = *own.MaxVMs
	}
	if own.MaxWait != nil {
		wait = *own.MaxWait
	}
	return vms, wait
}

// Choice is what a person chose for a profile.
type Choice struct {
	Variant string
	Until   time.Time // zero: until somebody changes it
}

// Active returns the variant for new VMs. A choice that has ended or that the configuration does not know does not count.
func (p Profile) Active(c Choice, now time.Time) string {
	if _, known := p.Variants[c.Variant]; known && (c.Until.IsZero() || now.Before(c.Until)) {
		return c.Variant
	}
	return p.Default
}

// SlotsOf returns how many runners a new VM of a variant has if its candidate says nothing else, or false if there is no such variant.
func (p Profile) SlotsOf(variant string) (int, bool) {
	if len(p.Variants) == 0 {
		return p.Slots, variant == ""
	}
	v, known := p.Variants[variant]
	return v.Slots, known
}

// State is everything that is known at one moment.
type State struct {
	Now    time.Time
	Queues []Queue
	VMs    []VM
	// Unknown is how many VMs may exist besides, because a cloud has not said since the start which ones it has. They count for MaxVMs.
	Unknown int
	// VMHours of the last 24 hours, of living and of deleted VMs.
	VMHours float64
	// AssumedHours stand for a part of these 24 hours of which nobody knows which VMs existed. They count for the limit too.
	AssumedHours float64
	// Candidates of all profiles. Those of one variant are tried in this order, tier by tier.
	Candidates []Candidate
	// Seed decides which candidate of a tier is drawn. The same state with the same seed gives the same decision.
	Seed uint64
	// Choices of variants, by profile. If they are not known, the default is active, but no VM goes because of its variant.
	Choices        map[string]Choice
	ChoicesUnknown bool
}

// Queue is where the jobs of one repository for one profile wait: a scale set.
type Queue struct {
	Repository string
	Profile    string
	Priority   int // the higher one goes first
	Wanted     int // runners that GitHub asks for: one for each job that is assigned to the scale set or running
	Lost       int // of these, jobs whose runner is gone; GitHub notices that only after some minutes
	// Ordinary asks for a VM that the cloud does not take back, if a new one is needed: a job here was lost again and again.
	Ordinary bool
	Backlog  Backlog // from the last decision
	// Queued is since when the jobs wait that have not started, the oldest first, as far as GitHub names them. It can also name some that are
	// not in Wanted yet, and they are the youngest. The Backlog alone begins anew with each controller.
	Queued []time.Time
	// Served is when the queue got its last runner or needed none. Of two queues with the same priority the older one goes first.
	Served time.Time
}

// Backlog is since when the jobs of a queue lack a runner. GitHub only says how many they are.
type Backlog struct {
	Since []time.Time // the oldest first
	Gone  []time.Time // the same of jobs that went without a runner, at GoneAt
	// GoneAt is when the last of them went.
	GoneAt time.Time
}

// grow makes it fit the number of jobs that lack a runner now. It changes nothing that the old one refers to.
func (b Backlog) grow(missing int, now time.Time) Backlog {
	if now.Sub(b.GoneAt) > withdrawnFor {
		b.Gone = nil
	}
	b.Since = slices.Clone(b.Since)
	if n := len(b.Since); n > missing {
		b.Gone, b.GoneAt = slices.Concat(b.Since[missing:], b.Gone), now
		b.Since = b.Since[:missing]
	}
	if back := min(len(b.Gone), missing-len(b.Since)); back > 0 {
		b.Since = append(b.Since, b.Gone[:back]...)
		b.Gone = b.Gone[back:]
	}
	for len(b.Since) < missing {
		b.Since = append(b.Since, now)
	}
	slices.SortFunc(b.Since, time.Time.Compare)
	return b
}

// queued puts the ages right with what GitHub says about the jobs that wait, with or without a runner. The oldest get the runners, so those
// without one come after them. Jobs that GitHub does not name yet are the youngest.
func (b Backlog) queued(since []time.Time, waiting int) Backlog {
	for i, at := range since[min(len(since), waiting-len(b.Since)):min(len(since), waiting)] {
		if at.Before(b.Since[i]) {
			b.Since[i] = at
		}
	}
	return b
}

// CandidateID finds a candidate in the configuration.
type CandidateID struct {
	Profile string
	Variant string // empty if the profile has none
	Index   int
}

// Candidate is one way to create a VM.
type Candidate struct {
	ID      CandidateID
	Cloud   string
	Silent  bool      // its cloud does not answer, so it cannot be tried
	Tier    int       // one of the same tier is drawn at random; the next tier comes only when none of this one can be tried
	Slots   int       // runners on a new VM; 0: as its variant says
	Price   float64   // USD for each hour of the VM, with everything; 0: not known
	JobTime float64   // how long a job takes with all slots in use, compared with the other candidates; 0: not known, so 1
	Spot    bool      // the cloud can take it back
	Blocked time.Time // until then it must be left alone
}

// Phase is what a VM is going through.
type Phase int

// The phases of a VM. All of them cost money, so all of them count for the limits.
const (
	Starting Phase = iota // ordered, and its agent has not reported yet
	Ready
	Broken   // must get no new runner and goes as soon as its jobs are done
	Deleting // goes, whatever happens now
)

// VM is one machine with its runners.
type VM struct {
	Name      string
	Cloud     string
	Profile   string
	Variant   string
	Candidate CandidateID // what it was created from, if that is known
	Slots     int
	Phase     Phase
	Created   time.Time
	StartTime time.Duration // how long it may take until its agent reports. 0: StartTimeout
	IdleSince time.Time     // since when it has had no job; without meaning while a runner is busy
	Runners   []Runner      // ordered and not finished
	Used      bool          // it had a runner that is not among them any more
}

// NoQueue is the queue of a runner whose repository or profile is not in the configuration any more.
const NoQueue = -1

// Runner takes exactly one job, from one queue.
type Runner struct {
	Name     string
	Queue    int       // index in State.Queues
	Started  time.Time // ordered
	Busy     bool
	Stopping bool // it is being taken back, but still has its slot
}

// Decision is what should happen now.
type Decision struct {
	Stop   []Stop
	Start  []Start
	Create []Create
	Delete []Delete
	// Capacity is for each queue the number of jobs that GitHub may assign to it. At a limit it is a brake: the other jobs wait at
	// GitHub.
	Capacity []int
	// Served tells for each queue that it got a runner now or needs none, so its State.Queues.Served becomes State.Now.
	Served []bool
	// Held is for each queue the number of jobs that wait for a slot of the VMs that exist, although a new VM would be possible.
	Held []int
	// Soft is the same for jobs that wait because of the soft limit.
	Soft []int
	// Backlog is for each queue the next State.Queues.Backlog.
	Backlog []Backlog
}

// Stop takes a runner back that nobody needs, because somebody else needs its slot.
type Stop struct{ VM, Runner, Reason string }

// Start a runner on a VM.
type Start struct {
	VM     string
	Queue  int
	Reason string
}

// Create a VM from a candidate.
type Create struct {
	Candidate CandidateID
	Slots     int
	Reason    string
	Choice    string // why this candidate
}

// Delete a VM.
type Delete struct {
	VM, Reason string
	Failed     bool // the VM never worked, so its candidate should be left alone for a while
}

// demand is what a queue needs at one moment.
type demand struct {
	missing int // jobs that need one more runner
	waiting int // jobs that have not started, with or without a runner
	surplus int // runners without a job that nobody needs
}

// demands compares what GitHub asks for with the runners that exist.
func demands(now State) []demand {
	all := make([]demand, len(now.Queues))
	for i, q := range now.Queues {
		alive, busy := 0, 0
		for _, v := range now.VMs {
			for _, r := range v.Runners {
				if v.Phase != Deleting && r.Queue == i && !r.Stopping {
					alive++
					if r.Busy {
						busy++
					}
				}
			}
		}
		wanted := max(0, q.Wanted-q.Lost)
		waiting := max(0, wanted-busy)
		all[i] = demand{missing: max(0, wanted-alive), waiting: waiting, surplus: max(0, alive-busy-waiting)}
	}
	return all
}

// plan is a decision that is being made.
type plan struct {
	Decision
	settings   Settings
	now        State
	random     *rand.Rand
	active     map[string]string // variant of each profile
	choose     map[string]Choose // of the active variant of each profile
	candidates []Candidate       // of the active variants, with their slots
	most       map[string]int    // slots of the largest new VM of each profile
	demands    []demand
	free       []int                // slots for each queue, for the reasons only
	jobs       []int                // without a runner at the beginning, for the reasons only
	underLimit bool                 // new VMs are allowed today
	failed     map[CandidateID]bool // of VMs that go because they never worked
	room       int                  // VMs that go anyway and whose place nobody has taken
	roomIn     map[string]int       // the same for each cloud
	coming     map[string]int       // slots of each profile that will be there soon
	count      map[string]int       // VMs of each profile that stay or come
	started    map[string]int       // runners for each VM
	claimed    map[string]string    // VMs that must make room, and for which profile
	unserved   map[string]bool      // profiles with jobs for which nothing could be done
	stopped    map[string]bool
	turns      []int // jobs for which something was done
}

func newPlan(s Settings, now State) *plan {
	p := &plan{
		settings: s, now: now, random: rand.New(rand.NewPCG(now.Seed, 0)), demands: demands(now), underLimit: now.VMHours+now.AssumedHours < s.MaxVMHours,
		failed: map[CandidateID]bool{}, coming: map[string]int{}, count: map[string]int{}, started: map[string]int{}, claimed: map[string]string{},
		roomIn: map[string]int{}, stopped: map[string]bool{}, unserved: map[string]bool{}, turns: make([]int, len(now.Queues)),
		active: map[string]string{}, most: map[string]int{}, choose: map[string]Choose{},
	}
	for name, profile := range s.Profiles {
		p.active[name] = profile.Active(now.Choices[name], now.Now)
		p.choose[name] = profile.ChooseOf(p.active[name])
	}
	for _, c := range now.Candidates {
		profile, known := s.Profiles[c.ID.Profile]
		if !known || c.ID.Variant != p.active[c.ID.Profile] {
			continue
		}
		if c.Slots == 0 {
			c.Slots, _ = profile.SlotsOf(c.ID.Variant)
		}
		p.candidates = append(p.candidates, c)
		p.most[c.ID.Profile] = max(p.most[c.ID.Profile], c.Slots)
	}
	return p
}

// Decide is the policy. The limits belong to all profiles together, so it looks at the whole fleet at once.
func Decide(s Settings, now State) Decision {
	p := newPlan(s, now)
	for _, v := range now.VMs {
		if _, failed := p.goes(v); failed {
			p.failed[v.Candidate] = true
		}
		if v.Phase == Deleting || p.leaves(v) {
			p.room++
			p.roomIn[v.Cloud]++
			continue
		}
		p.count[v.Profile]++
		if v.Phase == Starting {
			p.coming[v.Profile] += v.Slots
		}
		for _, r := range v.Runners {
			if r.Stopping && p.accepts(v) {
				p.coming[v.Profile]++
			}
		}
	}
	for i, q := range now.Queues {
		free := 0
		for _, v := range now.VMs {
			if v.Profile == q.Profile && p.accepts(v) {
				free += max(0, v.Slots-len(v.Runners))
			}
		}
		p.free, p.jobs = append(p.free, free), append(p.jobs, p.demands[i].missing)
		p.Held, p.Soft, p.Backlog = append(p.Held, 0), append(p.Soft, 0), append(p.Backlog, q.Backlog.grow(p.demands[i].missing, now.Now).queued(q.Queued, p.demands[i].waiting))
	}

	if now.Unknown > 0 {
		// A VM that goes makes no place while there may be more than are allowed.
		p.room = max(0, p.room-max(0, len(now.VMs)+now.Unknown-s.MaxVMs))
	}

	// One job after the other, in the order in which they have a right to a slot.
	missing := slices.Clone(p.jobs)
	for {
		q := p.first(missing)
		if q < 0 {
			break
		}
		if p.serve(q, missing) {
			missing[q]--
			p.turns[q]++
			continue
		}
		p.unserved[now.Queues[q].Profile] = true
		missing[q] = 0
	}

	for _, v := range now.VMs {
		if p.started[v.Name] > 0 {
			continue
		}
		if reason, failed := p.goes(v); reason != "" {
			p.Delete = append(p.Delete, Delete{v.Name, reason, failed})
		}
	}
	for i := range now.Queues {
		p.Capacity = append(p.Capacity, p.capacity(i))
		started := 0
		for _, a := range p.Start {
			if a.Queue == i {
				started++
			}
		}
		p.Served = append(p.Served, p.jobs[i] == 0 || started > 0)
		p.Backlog[i].Since = p.Backlog[i].Since[started:]
	}
	return p.Decision
}

// first finds the queue whose job is next: by priority, then in turn, then the one that has waited longest.
func (p *plan) first(missing []int) int {
	best := -1
	for i, q := range p.now.Queues {
		if missing[i] == 0 {
			continue
		}
		if best < 0 || cmp.Or(
			cmp.Compare(p.now.Queues[best].Priority, q.Priority),
			cmp.Compare(p.turns[i], p.turns[best]),
			q.Served.Compare(p.now.Queues[best].Served),
		) < 0 {
			best = i
		}
	}
	return best
}

// serve does what is possible for one job, or finds that something is already on its way. It returns false if nothing is.
func (p *plan) serve(q int, missing []int) bool {
	profile := p.now.Queues[q].Profile
	if v := p.fullest(profile); v != "" {
		p.started[v]++
		p.Start = append(p.Start, Start{v, q, p.reason(q)})
		return true
	}
	if p.coming[profile] > 0 {
		p.coming[profile]--
		return true
	}
	if p.takeBack(q) {
		return true
	}
	candidates := p.ways(p.now.Queues[q], func(c Candidate) bool { return !p.full(c.Cloud) })
	var full []string // the clouds that have to lose a VM first
	if len(candidates) == 0 {
		candidates = p.ways(p.now.Queues[q], func(Candidate) bool { return true })
		for _, c := range candidates {
			full = append(full, c.Cloud)
		}
	}
	if !p.underLimit || len(candidates) == 0 {
		return false
	}
	if most, wait := p.settings.SoftOf(profile, p.active[profile]); most > 0 && p.ofVariant(profile) >= most && p.hasPlace(profile) && p.waited(q) < wait {
		p.Soft[q] = missing[q]
		return false
	}
	if p.holds(q) {
		jobs := p.together(profile, missing)
		candidates = slices.DeleteFunc(candidates, func(c Candidate) bool { return jobs < c.Slots })
		if len(candidates) == 0 {
			p.Held[q] = missing[q]
			return false
		}
	}
	slots := 0 // of the VM that comes when another one is gone: which one is drawn only then, so perhaps it is the largest
	for _, c := range candidates {
		slots = max(slots, c.Slots)
	}
	all := len(p.now.VMs) + p.now.Unknown + len(p.Create)
	switch {
	case len(full) > 0:
		if !p.makeRoomIn(q, missing, full) {
			return false
		}
	case all < p.settings.MaxVMs:
		drawn := candidates[p.random.IntN(len(candidates))]
		slots = drawn.Slots
		p.Create = append(p.Create, Create{drawn.ID, slots, p.reason(q), p.choice(drawn, len(candidates))})
	case p.room > 0:
		p.room-- // a VM is going; the new one comes when it is gone
	case p.now.Unknown > 0 && all > p.settings.MaxVMs, !p.claim(q, missing, nil):
		return false
	}
	p.count[profile]++
	p.coming[profile] += slots - 1
	return true
}

// waited is for how long the job of a queue that is next has lacked a runner.
func (p *plan) waited(q int) time.Duration { return p.now.Now.Sub(p.Backlog[q].Since[p.turns[q]]) }

// full tells whether a cloud has all the VMs that it may have.
func (p *plan) full(cloud string) bool {
	most, limited := p.settings.MaxVMsIn[cloud]
	if !limited {
		return false
	}
	n := 0
	for _, v := range p.now.VMs {
		if v.Cloud == cloud {
			n++
		}
	}
	for _, a := range p.Create {
		if p.cloudOf(a.Candidate) == cloud {
			n++
		}
	}
	return n >= most
}

func (p *plan) cloudOf(id CandidateID) string {
	i := slices.IndexFunc(p.candidates, func(c Candidate) bool { return c.ID == id })
	return p.candidates[i].Cloud
}

// makeRoomIn finds a VM in one of some clouds that goes or can go. The new one comes when it is gone.
func (p *plan) makeRoomIn(q int, missing []int, clouds []string) bool {
	for _, in := range clouds {
		if p.roomIn[in] > 0 {
			p.roomIn[in]--
			p.room = max(0, p.room-1)
			return true
		}
	}
	return p.claim(q, missing, clouds)
}

// ofVariant counts the VMs of the active variant of a profile, also those that go. While nobody knows which one is active, all of the profile
// count, because all of them get jobs.
func (p *plan) ofVariant(profile string) (n int) {
	for _, v := range p.now.VMs {
		if v.Profile == profile && (v.Variant == p.active[profile] || p.now.ChoicesUnknown) {
			n++
		}
	}
	for _, a := range p.Create {
		if a.Candidate.Profile == profile {
			n++
		}
	}
	return n
}

// holds tells whether a job should wait for a slot of the VMs that its profile has, except if the jobs that wait fill a new one.
func (p *plan) holds(q int) bool {
	name := p.now.Queues[q].Profile
	return p.waited(q) < p.settings.Profiles[name].WaitForSlot && p.hasPlace(name)
}

// hasPlace tells whether a profile has a VM that will have a slot for a job that waits. One that gets no new runner any more does not count.
// Without such a VM, waiting saves nothing.
func (p *plan) hasPlace(name string) bool {
	if p.settings.Profiles[name].NoReuse {
		return false
	}
	return slices.ContainsFunc(p.Create, func(a Create) bool { return a.Candidate.Profile == name }) ||
		slices.ContainsFunc(p.now.VMs, func(v VM) bool {
			return v.Profile == name && p.claimed[v.Name] == "" && (p.accepts(v) || v.Phase == Starting && !p.leaves(v) && p.drained(v) == "")
		})
}

// together counts the jobs of all queues of a profile that nothing has been done for.
func (p *plan) together(profile string, missing []int) (jobs int) {
	for i, q := range p.now.Queues {
		if q.Profile == profile {
			jobs += missing[i]
		}
	}
	return jobs
}

// ways returns those of which one is drawn for a new VM: all of the first tier that has any that can be tried, or those that are best by
// their price. A queue that asks for ordinary VMs gets only ordinary ones, if there are any.
func (p *plan) ways(q Queue, open func(Candidate) bool) []Candidate {
	var all, ordinary []Candidate
	for _, c := range p.candidates {
		if c.ID.Profile != q.Profile || c.Silent || p.now.Now.Before(c.Blocked) || p.failed[c.ID] || !open(c) {
			continue
		}
		all = append(all, c)
		if !c.Spot {
			ordinary = append(ordinary, c)
		}
	}
	choose := p.choose[q.Profile]
	if q.Ordinary {
		if best := choose.best(ordinary); len(best) > 0 {
			return best
		}
	}
	return choose.best(all)
}

// choice says for the log how a candidate was found.
func (p *plan) choice(drawn Candidate, from int) string {
	if choose := p.choose[drawn.ID.Profile]; choose.By != "" {
		if drawn.Price > 0 {
			return choose.why(drawn, from)
		}
		return "without a price, " + p.inOrder(drawn, from)
	}
	return p.inOrder(drawn, from)
}

func (p *plan) inOrder(drawn Candidate, from int) string {
	tier := 0
	for _, c := range p.candidates {
		if c.ID.Profile == drawn.ID.Profile && c.Tier == drawn.Tier {
			tier++
		}
	}
	if tier == 1 {
		return fmt.Sprintf("the only one of tier %d", drawn.Tier)
	}
	return fmt.Sprintf("drawn from %d of the %d in tier %d", from, tier, drawn.Tier)
}

func (p *plan) reason(q int) string {
	return fmt.Sprintf("%s: %d jobs without a runner, %d free slots", p.now.Queues[q].Repository, p.jobs[q], p.free[q])
}

// fullest finds the VM for one more runner. The others can empty and go.
func (p *plan) fullest(profile string) string {
	best := -1
	for i, v := range p.now.VMs {
		if v.Profile != profile || !p.accepts(v) || p.claimed[v.Name] != "" || len(v.Runners)+p.started[v.Name] >= v.Slots {
			continue
		}
		if best < 0 || p.fuller(v, p.now.VMs[best]) {
			best = i
		}
	}
	if best < 0 {
		return ""
	}
	return p.now.VMs[best].Name
}

func (p *plan) fuller(a, b VM) bool {
	return cmp.Or(
		cmp.Compare(len(b.Runners)+p.started[b.Name], len(a.Runners)+p.started[a.Name]),
		a.Created.Compare(b.Created),
		cmp.Compare(a.Name, b.Name),
	) < 0
}

// takeBack frees the slot of a runner that waits for a job which does not exist any more. A VM that is not used again has no slot after it.
func (p *plan) takeBack(q int) bool {
	if p.settings.Profiles[p.now.Queues[q].Profile].NoReuse {
		return false
	}
	for _, v := range p.now.VMs {
		if v.Profile != p.now.Queues[q].Profile || !p.accepts(v) || p.claimed[v.Name] != "" {
			continue
		}
		for _, r := range v.Runners {
			if r.Busy || r.Stopping || p.stopped[r.Name] || r.Queue != NoQueue && p.demands[r.Queue].surplus == 0 {
				continue
			}
			if r.Queue != NoQueue {
				p.demands[r.Queue].surplus--
			}
			p.stopped[r.Name] = true
			p.Stop = append(p.Stop, Stop{v.Name, r.Name, "nobody needs it, and " + p.reason(q)})
			return true
		}
	}
	return false
}

// claim chooses a VM of another profile that must make room at max_vms. It gets no new runner, and goes when its jobs are done. The
// choice is made anew each time: always the VM with the fewest jobs, so it has fewer and fewer. With some clouds, it has to be in one of them.
func (p *plan) claim(q int, missing []int, clouds []string) bool {
	own := p.now.Queues[q]
	best := -1
	for i, v := range p.now.VMs {
		if v.Profile == own.Profile || !p.accepts(v) || p.claimed[v.Name] != "" || p.started[v.Name] > 0 || clouds != nil && !slices.Contains(clouds, v.Cloud) {
			continue
		}
		if p.unserved[v.Profile] || !p.mayTake(own, v.Profile, missing) { // jobs that go first need it
			continue
		}
		if best < 0 || cmp.Or(
			cmp.Compare(p.occupied(v), p.occupied(p.now.VMs[best])),
			v.Created.Compare(p.now.VMs[best].Created),
			cmp.Compare(v.Name, p.now.VMs[best].Name),
		) < 0 {
			best = i
		}
	}
	if best < 0 {
		return false
	}
	v := p.now.VMs[best]
	p.claimed[v.Name] = own.Profile
	p.count[v.Profile]--
	return true
}

// mayTake tells whether a queue has a right to a VM of another profile: if its priority is higher than that of all jobs
// that wait there, or else if its own profile has at least two fewer, or none for a long time. Without that, two profiles would take the
// same VM away from each other again and again.
func (p *plan) mayTake(own Queue, profile string, missing []int) bool {
	higher := true
	for i, q := range p.now.Queues {
		if q.Profile == profile && missing[i] > 0 && q.Priority >= own.Priority {
			higher = false
		}
	}
	mine := p.count[own.Profile]
	return higher || p.count[profile] >= mine+2 || mine == 0 && p.now.Now.Sub(own.Served) >= TurnTime
}

// accepts tells whether a VM may get another runner, if it has room.
func (p *plan) accepts(v VM) bool { return v.Phase == Ready && p.drained(v) == "" }

// drained says why a VM that works gets no new runner any more, or nothing.
func (p *plan) drained(v VM) string {
	profile, known := p.settings.Profiles[v.Profile]
	switch {
	case !known:
		return fmt.Sprintf("there is no profile %s any more", v.Profile)
	case p.now.Now.Sub(v.Created) >= profile.MaxAge:
		return fmt.Sprintf("older than %s", profile.MaxAge)
	case profile.NoReuse && v.Used:
		return "it had its one job"
	default:
		return p.replaced(v)
	}
}

// replaced says that another variant is active than that of a VM. This is not remembered, so the VM is used again if somebody switches
// back.
func (p *plan) replaced(v VM) string {
	active, known := p.active[v.Profile]
	if !known || p.now.ChoicesUnknown || v.Variant == active {
		return ""
	}
	if active == "" {
		return fmt.Sprintf("there is no variant %s any more", v.Variant)
	}
	return fmt.Sprintf("variant %s is active", active)
}

// Drained says for the VMs that get no new runner any more why, by their names.
func Drained(s Settings, now State) map[string]string {
	p, all := newPlan(s, now), map[string]string{}
	for _, v := range now.VMs {
		if reason := p.drained(v); v.Phase == Ready && reason != "" {
			all[v.Name] = reason
		}
	}
	return all
}

// occupied counts the runners that have a job or are about to get one.
func (p *plan) occupied(v VM) (n int) {
	for _, r := range v.Runners {
		soon := r.Queue != NoQueue && !r.Stopping && p.demands[r.Queue].waiting > 0 && p.now.Now.Sub(r.Started) < RunnerTimeout
		if r.Busy || soon {
			n++
		}
	}
	return n
}

// leaves tells whether a VM is deleted now, whatever the jobs need.
func (p *plan) leaves(v VM) bool {
	reason, _ := p.goes(v)
	return reason != "" && !p.accepts(v)
}

// goes says why a VM should be deleted, or nothing. A VM with a job always stays.
func (p *plan) goes(v VM) (reason string, failed bool) {
	if v.Phase == Deleting || slices.ContainsFunc(v.Runners, func(r Runner) bool { return r.Busy }) {
		return "", false
	}
	age := p.now.Now.Sub(v.Created)
	switch v.Phase {
	case Starting:
		if limit := cmp.Or(v.StartTime, StartTimeout); age >= limit {
			return fmt.Sprintf("did not start within %s", limit), true
		}
		if len(v.Runners) > 0 {
			return "", false // the controller has just started and does not know yet what they do
		}
		return p.replaced(v), false
	case Broken:
		return "broken", true
	}
	if p.occupied(v) > 0 {
		return "", false
	}
	if reason := p.drained(v); reason != "" {
		return reason, false
	}
	idle := p.settings.Profiles[v.Profile].IdleTimeout
	switch {
	case p.claimed[v.Name] != "":
		return fmt.Sprintf("at max_vms, and jobs wait for a VM of %s", p.claimed[v.Name]), false
	case p.now.Now.Sub(v.IdleSince) >= idle:
		return fmt.Sprintf("no job for %s", idle), false
	}
	return "", false
}

func (p *plan) capacity(q int) int {
	queue := p.now.Queues[q]
	n := queue.Lost // GitHub still counts them
	if soft, _ := p.settings.SoftOf(queue.Profile, p.active[queue.Profile]); p.underLimit && soft > 0 {
		return n + max(everyJob, p.settings.MaxVMs*p.most[queue.Profile])
	}
	if p.underLimit {
		return n + p.settings.MaxVMs*p.most[queue.Profile]
	}
	// Only what exists is used: the runners of the queue, and the slots that are free for everybody.
	for _, v := range p.now.VMs {
		if v.Phase == Deleting {
			continue
		}
		for _, r := range v.Runners {
			if r.Queue == q && !r.Stopping {
				n++
			}
		}
		if v.Profile == queue.Profile && (v.Phase == Starting || p.accepts(v)) {
			n += max(0, v.Slots-len(v.Runners))
		}
	}
	return n
}

// Span is the life of one VM. Until is zero while it lives.
type Span struct {
	VM               string
	Profile, Variant string
	From, Until      time.Time
}

// Hours adds up the VM hours of the last 24 hours.
func Hours(spans []Span, now time.Time) float64 {
	var sum time.Duration
	for _, s := range spans {
		from, until := s.From, s.Until
		if until.IsZero() {
			until = now
		}
		if begin := now.Add(-24 * time.Hour); from.Before(begin) {
			from = begin
		}
		sum += max(0, until.Sub(from))
	}
	return sum.Hours()
}

// Assumed is what counts for a time of which nobody knows which VMs existed: as if the limit had been used up evenly. So it becomes less
// as that time passes out of the last 24 hours, and the fleet never stops for good.
func Assumed(s Settings, from, until, now time.Time) float64 {
	return s.MaxVMHours / 24 * Hours([]Span{{From: from, Until: until}}, now)
}
