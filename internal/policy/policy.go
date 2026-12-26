// Package policy decides when VMs are created and deleted and where runners start. It is one pure function: the state and
// the time go in, the actions come out. The controller, the tests and the simulator all use it.
package policy

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

const (
	// StartTimeout is how long a new VM may take until its agent reports. Milestone 0 measured 42 to 49 seconds.
	StartTimeout = 5 * time.Minute
	// RunnerTimeout is how long a waiting job protects a runner without a job. A healthy runner gets it within seconds.
	RunnerTimeout = 5 * time.Minute
)

// Settings are the part of the configuration that the decisions depend on.
type Settings struct {
	Slots       int // runners on one VM
	MaxVMs      int
	MaxVMHours  float64 // in the last 24 hours
	IdleTimeout time.Duration
	MaxAge      time.Duration
}

// State is everything that is known at one moment.
type State struct {
	Now    time.Time
	Wanted int // runners that GitHub asks for: one for each job that is assigned to the scale set or running
	Lost   int // of these, jobs whose runner is gone; GitHub notices that only after some minutes
	VMs    []VM
	// VMHours of the last 24 hours, of living and of deleted VMs.
	VMHours float64
	// Blocked says for each candidate of the profile until when it must be left alone.
	Blocked []time.Time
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
	Phase     Phase
	Created   time.Time
	IdleSince time.Time // since when it has had no job; without meaning while a runner is busy
	Runners   []Runner  // ordered and not finished
}

// Runner takes exactly one job.
type Runner struct {
	Started time.Time // ordered
	Busy    bool
}

// Decision is what should happen now. The order of the fields is the order in which it was decided.
type Decision struct {
	Start  []Start
	Create []Create
	Delete []Delete
	// Capacity is the number of jobs that GitHub may assign to the scale set. At a limit it is a brake: the other jobs wait
	// at GitHub.
	Capacity int
}

// Start a runner on a VM.
type Start struct{ VM, Reason string }

// Create a VM from a candidate of the profile.
type Create struct {
	Candidate int
	Reason    string
}

// Delete a VM.
type Delete struct {
	VM, Reason string
	Failed     bool // the VM never worked, so its candidate should be left alone for a while
}

func (v *VM) busy() (n int) {
	for _, r := range v.Runners {
		if r.Busy {
			n++
		}
	}
	return n
}

// Decide is the policy.
func Decide(s Settings, now State) Decision {
	var d Decision
	alive, busy, startingSlots := 0, 0, 0
	for _, v := range now.VMs {
		if v.Phase == Deleting {
			continue
		}
		alive += len(v.Runners)
		busy += v.busy()
		if v.Phase == Starting && now.Now.Sub(v.Created) < StartTimeout {
			startingSlots += s.Slots
		}
	}
	wanted := max(0, now.Wanted-now.Lost)
	missing := max(0, wanted-alive)
	waiting := max(0, wanted-busy)

	// Place each missing runner on the fullest VM with room, so that the others can empty and go.
	started := map[string]int{}
	free := 0
	for _, v := range now.VMs {
		if s.accepts(now.Now, v) {
			free += max(0, s.Slots-len(v.Runners))
		}
	}
	jobs := missing
	for ; missing > 0; missing-- {
		best := -1
		for i, v := range now.VMs {
			if !s.accepts(now.Now, v) || len(v.Runners)+started[v.Name] >= s.Slots {
				continue
			}
			if best < 0 || fuller(v, now.VMs[best], started) {
				best = i
			}
		}
		if best < 0 {
			break
		}
		name := now.VMs[best].Name
		started[name]++
		d.Start = append(d.Start, Start{name, fmt.Sprintf("%d jobs without a runner, %d free slots", jobs, free)})
	}

	// Create VMs for what neither a free slot nor a starting VM will serve.
	underLimit := now.VMHours < s.MaxVMHours
	if rest := missing - startingSlots; rest > 0 && underLimit {
		candidate := slices.IndexFunc(now.Blocked, func(until time.Time) bool { return !now.Now.Before(until) })
		n := min((rest+s.Slots-1)/s.Slots, s.MaxVMs-len(now.VMs))
		for range n {
			if candidate < 0 {
				break
			}
			d.Create = append(d.Create, Create{candidate, fmt.Sprintf(
				"%d jobs without a runner, %d free slots, %d slots starting", jobs, free, startingSlots)})
		}
	}

	for _, v := range now.VMs {
		if started[v.Name] > 0 {
			continue
		}
		if reason, failed := s.goes(now.Now, v, waiting > 0); reason != "" {
			d.Delete = append(d.Delete, Delete{v.Name, reason, failed})
		}
	}

	if underLimit {
		d.Capacity = s.MaxVMs * s.Slots
	} else {
		for _, v := range now.VMs {
			switch {
			case v.Phase == Starting || s.accepts(now.Now, v):
				d.Capacity += s.Slots
			case v.Phase != Deleting:
				d.Capacity += len(v.Runners)
			}
		}
	}
	d.Capacity += now.Lost // GitHub still counts them
	return d
}

// accepts tells whether a VM may get another runner, if it has room.
func (s Settings) accepts(now time.Time, v VM) bool {
	return v.Phase == Ready && now.Sub(v.Created) < s.MaxAge
}

func fuller(a, b VM, started map[string]int) bool {
	return cmp.Or(
		cmp.Compare(len(b.Runners)+started[b.Name], len(a.Runners)+started[a.Name]),
		a.Created.Compare(b.Created),
		cmp.Compare(a.Name, b.Name),
	) < 0
}

// goes says why a VM should be deleted, or nothing. A VM with a job always stays.
func (s Settings) goes(now time.Time, v VM, jobsWait bool) (reason string, failed bool) {
	if v.Phase == Deleting || v.busy() > 0 {
		return "", false
	}
	age := now.Sub(v.Created)
	switch v.Phase {
	case Starting:
		if age >= StartTimeout {
			return fmt.Sprintf("did not start within %s", StartTimeout), true
		}
		return "", false
	case Broken:
		return "broken", true
	}
	if jobsWait && slices.ContainsFunc(v.Runners, func(r Runner) bool { return now.Sub(r.Started) < RunnerTimeout }) {
		return "", false // one of its runners is about to get a job
	}
	if age >= s.MaxAge {
		return fmt.Sprintf("older than %s", s.MaxAge), false
	}
	if now.Sub(v.IdleSince) >= s.IdleTimeout {
		return fmt.Sprintf("no job for %s", s.IdleTimeout), false
	}
	return "", false
}

// Span is the life of one VM. Until is zero while it lives.
type Span struct{ From, Until time.Time }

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
