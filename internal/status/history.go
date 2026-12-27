package status

import (
	"slices"
	"time"
)

const (
	// Step is how much time a point of the history covers.
	Step = time.Minute
	// Remembered is how far the history goes back.
	Remembered = 24 * time.Hour
	// lately is the time of which LongestWait speaks.
	lately = 10 * time.Minute
	// spare is what is kept longer than Remembered, so that a wider step at the edge is complete.
	spare = 10 * time.Minute
)

// Point is what happened within one step. The numbers are the highest ones, so a short peak is not lost.
type Point struct {
	Start   time.Time
	VMs     int
	Waiting int
	Running int
	VMHours float64 // of the 24 hours before
}

// Join takes the higher numbers of both.
func (p *Point) Join(o Point) {
	p.VMs, p.Waiting, p.Running = max(p.VMs, o.VMs), max(p.Waiting, o.Waiting), max(p.Running, o.Running)
	p.VMHours = max(p.VMHours, o.VMHours)
}

// Share is how many VMs of a variant there were on average within one step.
type Share struct {
	Start            time.Time
	Profile, Variant string
	VMs              float64
}

// PricesFor is how long the prices of Spot VMs are remembered.
const PricesFor = 30 * 24 * time.Hour

// Past is what somebody else remembers of the last 24 hours.
type Past struct {
	Points []Point
	Shares []Share
	Prices []VMPrice // of the VMs, also those that are gone
	Jobs   []Job     // that ended
	// Lines are the prices of Spot VMs in the last PricesFor.
	Lines map[Machine][]PriceChange
}

// Start is a job that got a runner.
type Start struct {
	At     time.Time
	Waited time.Duration // 0 if it is not known
}

// History is the last 24 hours. A step in which no controller decided is missing.
type History struct {
	points []Point // the oldest first
	starts []Start // in any order
}

// Points returns a copy, the oldest first.
func (h *History) Points() []Point { return slices.Clone(h.points) }

// Starts returns a copy, in any order.
func (h *History) Starts() []Start { return slices.Clone(h.starts) }

// Add puts points into the history that somebody else remembered.
func (h *History) Add(now time.Time, points []Point) {
	for _, p := range points {
		i, known := slices.BinarySearchFunc(h.points, p.Start, func(p Point, t time.Time) int { return p.Start.Compare(t) })
		if !known {
			h.points = slices.Insert(h.points, i, Point{Start: p.Start})
		}
		h.points[i].Join(p)
	}
	for len(h.points) > 0 && now.Sub(h.points[0].Start) >= Remembered+spare {
		h.points = h.points[1:]
	}
}

// See adds the state of the fleet.
func (h *History) See(f Fleet) {
	waiting, running := f.Jobs()
	h.Add(f.Now, []Point{{Start: f.Now.UTC().Truncate(Step), VMs: len(f.VMs), Waiting: waiting, Running: running, VMHours: f.VMHours}})
}

// Start adds a job that got a runner. Nobody adds one twice.
func (h *History) Start(now time.Time, s Start) {
	h.starts = slices.DeleteFunc(append(h.starts, s), func(s Start) bool { return now.Sub(s.At) >= Remembered+spare })
}

// LongestWait is that of the jobs that got a runner in the last 10 minutes.
func (h *History) LongestWait(now time.Time) (longest time.Duration) {
	for _, s := range h.starts {
		if now.Sub(s.At) < lately {
			longest = max(longest, s.Waited)
		}
	}
	return longest
}
