package web

import (
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// The charts are plain SVG, so the page needs no script. In them, x is in minutes, stretched to the width of the page, and y in pixels.
const (
	top    = 20.0  // of the largest value; above is room for the name of a limit
	bottom = 132.0 // of zero
	day    = 24 * 60.0
)

type chart struct {
	Title   string
	Summary string // for people who do not see it
	Ticks   []mark
	Hours   []mark
	Limit   *mark
	Lines   []line
	Columns []box
	Spots   []box // where the pointer shows the numbers
}

type mark struct {
	X, Y float64 // X in percent
	Text string
}

type line struct {
	Name, Class string
	Path, Area  string
}

type box struct {
	X, Y, Width, Height float64
	Text, Class         string
}

type series struct {
	name, class string
	of          func(status.Point) float64
}

// charts draws the history of a fleet.
func charts(f status.Fleet) []chart {
	number := func(v float64) string { return fmt.Sprintf("%g", math.Round(v*10)/10) }
	d := drawing{f.History, f.Now}
	vms := series{"VMs", "first", func(p status.Point) float64 { return float64(p.VMs) }}
	running := series{"Running", "first", func(p status.Point) float64 { return float64(p.Running) }}
	waiting := series{"Waiting", "second", func(p status.Point) float64 { return float64(p.Waiting) }}
	hours := series{"VM hours", "first", func(p status.Point) float64 { return p.VMHours }}
	return []chart{
		d.lines("VMs", number, limit{"max_vms", float64(f.MaxVMs)}, vms),
		d.lines("Jobs", number, limit{}, running, waiting),
		d.waits("Longest wait for a runner"),
		d.lines("VM hours in 24 hours", number, limit{"max_vm_hours_per_day", f.MaxVMHours}, hours),
	}
}

type limit struct {
	name  string
	value float64
}

type drawing struct {
	points []status.Point
	now    time.Time
}

// x is the place of a moment.
func (d drawing) x(t time.Time) float64 {
	return max(0, min(day, day-math.Round(d.now.Sub(t).Minutes()*10)/10))
}

func y(value, highest float64) float64 {
	return math.Round((bottom-(bottom-top)*value/highest)*10) / 10
}

// lines draws one line for each of the series. A single one is filled.
func (d drawing) lines(title string, write func(float64) string, l limit, all ...series) chart {
	peaks := make([]float64, len(all))
	peak := 0.0
	for i, s := range all {
		for _, p := range d.points {
			peaks[i] = max(peaks[i], s.of(p))
		}
		peak = max(peak, peaks[i])
	}
	highest := l.value
	if peak > l.value || l.value == 0 {
		highest = round(peak)
	}
	c := d.chart(title, highest, write)
	if half := highest / 2; half != math.Trunc(half) {
		c.Ticks = slices.Delete(c.Ticks, 1, 2) // there is no half VM
	}
	if l.value > 0 {
		c.Limit = &mark{Y: y(l.value, highest), Text: l.name + " " + write(l.value)}
	}
	for i, s := range all {
		drawn := line{Class: s.class}
		if len(all) > 1 {
			drawn.Name = s.name
		}
		drawn.Path, drawn.Area = d.steps(s, highest)
		if len(all) > 1 {
			drawn.Area = ""
		}
		c.Lines = append(c.Lines, drawn)
		c.Summary += fmt.Sprintf("%s: at most %s, now %s. ", s.name, write(peaks[i]), write(s.of(d.points[len(d.points)-1])))
	}
	c.Spots = d.spots(func(p status.Point) string {
		var texts []string
		for _, s := range all {
			texts = append(texts, s.name+": "+write(s.of(p)))
		}
		return strings.Join(texts, "\n")
	})
	return c
}

// steps returns a line and the area below it. Both have a gap where points are missing.
func (d drawing) steps(s series, highest float64) (path, area string) {
	var line, fill strings.Builder
	for i, p := range d.points {
		from, to, at := d.x(p.Start), d.x(p.Start.Add(status.Step)), y(s.of(p), highest)
		if i > 0 && d.points[i-1].Start.Add(status.Step).Equal(p.Start) {
			fmt.Fprintf(&line, "V%g", at)
		} else {
			fmt.Fprintf(&line, "M%g %g", from, at)
		}
		fmt.Fprintf(&line, "H%g", to)
		fmt.Fprintf(&fill, "M%g %gV%gH%gV%gZ", from, bottom, at, to, bottom)
	}
	return line.String(), fill.String()
}

// waits draws a column for each step in which a job got a runner.
func (d drawing) waits(title string) chart {
	longest, jobs := time.Duration(0), 0
	for _, p := range d.points {
		longest = max(longest, p.LongestWait)
		jobs += p.Started
	}
	highest := scale[len(scale)-1]
	if i := slices.IndexFunc(scale, func(d time.Duration) bool { return d >= longest }); i >= 0 {
		highest = scale[i]
	}
	c := d.chart(title, highest.Seconds(), func(s float64) string {
		if s == 0 {
			return "0"
		}
		return span(time.Duration(s * float64(time.Second)))
	})
	c.Summary = fmt.Sprintf("At most %s, for %d jobs.", longest.Round(time.Second), jobs)
	for _, p := range d.points {
		if p.LongestWait > 0 {
			from, to := d.x(p.Start), d.x(p.Start.Add(status.Step))
			at := min(bottom-2, y(p.LongestWait.Seconds(), highest.Seconds())) // a short wait is to be seen too
			c.Columns = append(c.Columns, box{X: from + 1, Y: at, Width: max(1, to-from-2), Height: bottom - at})
		}
	}
	c.Spots = d.spots(func(p status.Point) string {
		if p.Started == 0 {
			return "No job got a runner"
		}
		wait := "not known"
		if p.LongestWait > 0 {
			wait = p.LongestWait.Round(time.Second).String()
		}
		return fmt.Sprintf("Longest wait: %s\nJobs that got a runner: %d", wait, p.Started)
	})
	return c
}

// endedChart draws a column for each hour in which jobs ended.
func endedChart(f status.Fleet) chart {
	const hour = time.Hour
	d := drawing{now: f.Now}
	type bar struct{ good, bad int }
	bars := map[time.Time]bar{}
	most := 1
	for _, j := range f.Ended {
		start := j.Ended.UTC().Truncate(hour)
		b := bars[start]
		if j.Result == "succeeded" || !slices.Contains(status.Results, j.Result) {
			b.good++
		} else {
			b.bad++
		}
		bars[start] = b
		most = max(most, b.good+b.bad)
	}
	highest := round(float64(most))
	c := d.chart("Per hour", highest, func(v float64) string { return fmt.Sprintf("%g", v) })
	if most == 1 {
		c.Ticks = slices.Delete(c.Ticks, 1, 2) // there is no half job
	}
	day := status.CountJobs(f.Ended)
	good := "Succeeded"
	if day.Others() > 0 { // in a dry run
		good = "Succeeded or not known"
	}
	c.Lines = []line{{Name: good, Class: "first"}, {Name: "Failed or cancelled", Class: "second"}}
	c.Summary = fmt.Sprintf("%d jobs ended, %d of them failed. At most %d in an hour.", day.Ended(), day.Of("failed"), most)
	for start := f.Now.UTC().Truncate(hour); f.Now.Sub(start) < status.Remembered+hour; start = start.Add(-hour) {
		from, to, b := d.x(start), d.x(start.Add(hour)), bars[start]
		if to <= from {
			continue
		}
		middle, end := y(float64(b.good), highest), y(float64(b.good+b.bad), highest)
		width := max(1, to-from-6)
		if b.good > 0 {
			c.Columns = append(c.Columns, box{X: from + 3, Y: middle, Width: width, Height: bottom - middle, Class: "first"})
		}
		if b.bad > 0 {
			gap := 0.0
			if b.good > 0 && middle-end > 3 {
				gap = 1.5
			}
			c.Columns = append(c.Columns, box{X: from + 3, Y: end, Width: width, Height: middle - end - gap, Class: "second"})
		}
		c.Spots = append(c.Spots, box{X: from, Y: top, Width: to - from, Height: bottom - top, Text: fmt.Sprintf(
			"%s to %s UTC\n%s: %d\nFailed or cancelled: %d", start.Format("15:04"), start.Add(hour).Format("15:04"), good, b.good, b.bad)})
	}
	return c
}

// scale is where the axis for the waiting time may end. Half of each is a round number too.
var scale = []time.Duration{
	10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute,
	time.Hour, 2 * time.Hour, 4 * time.Hour, 12 * time.Hour, 24 * time.Hour, 7 * 24 * time.Hour,
}

// round returns the next number that is good for the end of an axis.
func round(v float64) float64 {
	for power := 1.0; ; power *= 10 {
		for _, n := range []float64{1, 2, 4, 6, 8} {
			if n*power >= v {
				return n * power
			}
		}
	}
}

// chart returns one with axes and without data.
func (d drawing) chart(title string, highest float64, write func(float64) string) chart {
	c := chart{Title: title}
	for _, v := range []float64{0, highest / 2, highest} {
		c.Ticks = append(c.Ticks, mark{Y: y(v, highest), Text: write(v)})
	}
	const every = 6 * time.Hour
	for t := d.now.UTC().Truncate(every); d.now.Sub(t) < status.Remembered; t = t.Add(-every) {
		if x := 100 * d.x(t) / day; x > 4 && x < 96 { // the text is centered there
			c.Hours = append(c.Hours, mark{X: math.Round(x*10) / 10, Text: t.Format("15:04")})
		}
	}
	return c
}

func (d drawing) spots(text func(status.Point) string) []box {
	var all []box
	for _, p := range d.points {
		from, to := d.x(p.Start), d.x(p.Start.Add(status.Step))
		when := fmt.Sprintf("%s to %s UTC\n", p.Start.Format("15:04"), p.Start.Add(status.Step).Format("15:04"))
		all = append(all, box{X: from, Y: top, Width: to - from, Height: bottom - top, Text: when + text(p)})
	}
	return all
}

type numbers struct{ status.Fleet }

func (n numbers) Newest() []status.Point {
	all := slices.Clone(n.History)
	slices.Reverse(all)
	return all
}

// history shows the numbers of the charts as a table.
func (s *Server) history(w http.ResponseWriter, _ *http.Request) {
	s.show(w, http.StatusOK, "history.html", numbers{s.fleet()})
}
