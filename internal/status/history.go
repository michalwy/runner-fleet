package status

import (
	"slices"
	"time"
)

const (
	// Step is how much time a point of the history covers.
	Step = 10 * time.Minute
	// Remembered is how far the history goes back.
	Remembered = 24 * time.Hour
)

// Point is what happened within one step. The numbers are the highest ones, so a short peak is not lost.
type Point struct {
	Start       time.Time
	VMs         int
	Waiting     int
	Running     int
	VMHours     float64       // of the 24 hours before
	Started     int           // jobs that got a runner
	LongestWait time.Duration // of these jobs; 0 if it is not known
}

// join takes the higher number of two views of the same step.
func (p *Point) join(o Point) {
	p.VMs, p.Waiting, p.Running = max(p.VMs, o.VMs), max(p.Waiting, o.Waiting), max(p.Running, o.Running)
	p.VMHours, p.Started, p.LongestWait = max(p.VMHours, o.VMHours), max(p.Started, o.Started), max(p.LongestWait, o.LongestWait)
}

// History is the last 24 hours. A step in which no controller decided is missing.
type History struct {
	points []Point // the oldest first
	waits  []wait  // of the last step
}

type wait struct {
	at   time.Time
	time time.Duration
}

// Points returns a copy, the oldest first.
func (h *History) Points() []Point { return slices.Clone(h.points) }

// Add puts points into the history that somebody else remembered.
func (h *History) Add(now time.Time, points []Point) {
	for _, p := range points {
		i, known := slices.BinarySearchFunc(h.points, p.Start, func(p Point, t time.Time) int { return p.Start.Compare(t) })
		if !known {
			h.points = slices.Insert(h.points, i, Point{Start: p.Start})
		}
		h.points[i].join(p)
	}
	h.points = slices.DeleteFunc(h.points, func(p Point) bool { return now.Sub(p.Start) >= Remembered+Step })
}

// See adds the state of the fleet.
func (h *History) See(f Fleet) {
	waiting, running := f.Jobs()
	h.Add(f.Now, []Point{{Start: step(f.Now), VMs: len(f.VMs), Waiting: waiting, Running: running, VMHours: f.VMHours}})
}

// Start adds a job that got a runner.
func (h *History) Start(now time.Time, waited time.Duration) {
	start, before := step(now), 0
	if n := len(h.points); n > 0 && h.points[n-1].Start.Equal(start) {
		before = h.points[n-1].Started
	}
	h.Add(now, []Point{{Start: start, Started: before + 1, LongestWait: waited}})
	h.waits = append(h.waits, wait{now, waited})
}

// LongestWait is that of the jobs that got a runner within the last step.
func (h *History) LongestWait(now time.Time) (longest time.Duration) {
	h.waits = slices.DeleteFunc(h.waits, func(w wait) bool { return now.Sub(w.at) >= Step })
	for _, w := range h.waits {
		longest = max(longest, w.time)
	}
	return longest
}

func step(t time.Time) time.Time { return t.UTC().Truncate(Step) }
