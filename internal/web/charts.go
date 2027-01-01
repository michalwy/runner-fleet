package web

import (
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// The charts are plain SVG, so they need no script, except to show the numbers at once and beside the pointer. In them, x is stretched to the width of the page, and y is in pixels.
const (
	top    = 20.0  // of the largest value; above is room for the name of a limit
	bottom = 132.0 // of zero
	width  = 1440.0
)

type chart struct {
	Title   string
	Long    string // the period
	Summary string // for people who do not see it
	Ticks   []mark
	Hours   []mark
	Limit   *mark
	Lines   []line
	Columns []box
	Spots   []box   // where the pointer shows the numbers
	more    float64 // pixels that it is higher than usual
}

// Height is of the whole picture, and Low is where the text below zero stands.
func (c chart) Height() float64 { return bottom + 20 + c.more }
func (c chart) Low() float64    { return c.Height() - 2 }

// higher stretches a chart without lines by so many pixels.
func (c chart) higher(more float64) chart {
	at := func(y float64) float64 { return math.Round((top+(y-top)*(bottom-top+more)/(bottom-top))*10) / 10 }
	for i := range c.Ticks {
		c.Ticks[i].Y = at(c.Ticks[i].Y)
	}
	for _, all := range [][]box{c.Columns, c.Spots} {
		for i, b := range all {
			all[i].Y, all[i].Height = at(b.Y), at(b.Y+b.Height)-at(b.Y)
		}
	}
	c.more = more
	return c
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
	of          func(row) float64
}

// period is how far the charts go back. A longer one has wider steps, so the page stays small.
type period struct {
	Name   string
	Long   string
	length time.Duration
	Step   time.Duration
	marks  time.Duration // between the times below the charts

	kept
}

// kept are the other choices of whoever looks at the page.
type kept struct {
	Everywhere      bool   // the lists have the jobs outside the fleet too
	Repos           string // only the jobs of these repositories are in the lists: onlyPrivate, onlyPublic, or empty for all
	Sort, Dir       string // of the table of repositories, see there; empty as long as nobody has chosen
	Costs, CostsDir string // the same of the table of the costs
}

const onlyPrivate, onlyPublic = "private", "public"

// periods are those to choose from. The first one is the default.
var periods = []period{
	{"24h", "24 hours", status.Remembered, 10 * time.Minute, 6 * time.Hour, kept{}},
	{"6h", "6 hours", 6 * time.Hour, 2 * time.Minute, time.Hour, kept{}},
	{"1h", "hour", time.Hour, time.Minute, 10 * time.Minute, kept{}},
}

// periodOf returns what the address asks for with ?last=6h, ?jobs=fleet, ?repos=private, ?sort=failed&dir=up and ?costs=hours&costs_dir=up. So the choice stays when the page is loaded again.
func periodOf(r *http.Request) period {
	name := r.FormValue("last")
	p := periods[max(0, slices.IndexFunc(periods, func(p period) bool { return p.Name == name }))].Of(r.FormValue("jobs") != "fleet")
	if only := r.FormValue("repos"); only == onlyPrivate || only == onlyPublic {
		p.Repos = only
	}
	if by := r.FormValue("sort"); orders[by] != nil {
		p.Sort, p.Dir = by, direction(r.FormValue("dir"))
	}
	if by := r.FormValue("costs"); costOrders[by] != nil {
		p.Costs, p.CostsDir = by, direction(r.FormValue("costs_dir"))
	}
	return p
}

func direction(asked string) string {
	if asked == "up" || asked == "down" {
		return asked
	}
	return ""
}

// Of is the same period with or without the jobs outside the fleet.
func (p period) Of(everywhere bool) period { p.Everywhere = everywhere; return p }

// Only is the same period with the jobs of only some repositories, or of all.
func (p period) Only(repos string) period { p.Repos = repos; return p }

// Query is what a link needs to keep the choice.
func (p period) Query() string {
	q := p.Choices()
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

// Choices are those that differ from what is usual, as in an address.
func (p period) Choices() url.Values {
	q := p.values()
	if p.Name == periods[0].Name {
		q.Del("last")
	}
	return q
}

// Here is the same as a link to the page that has it, so it is never empty.
func (p period) Here() string { return "?" + p.values().Encode() }

func (p period) values() url.Values {
	q := url.Values{"last": {p.Name}}
	if !p.Everywhere {
		q.Set("jobs", "fleet")
	}
	for name, value := range map[string]string{"repos": p.Repos, "sort": p.Sort, "dir": p.Dir, "costs": p.Costs, "costs_dir": p.CostsDir} {
		if value != "" {
			q.Set(name, value)
		}
	}
	return q
}

// All is for the links between them.
func (p period) All() (all []period) {
	for _, one := range periods {
		one.kept = p.kept
		all = append(all, one)
	}
	return all
}

// row is what happened within one step of a period.
type row struct {
	status.Point
	Seen        bool             // the point is known; without it there is only what GitHub knows about jobs
	Cost        status.CostPoint // without a length nothing is known
	Started     int              // jobs that got a runner
	LongestWait time.Duration
}

// rows returns the steps of a period in which something is known, the oldest first.
func rows(f status.Fleet, p period) []row {
	byStart := map[time.Time]*row{}
	at := func(t time.Time) *row {
		start := t.UTC().Truncate(p.Step)
		if f.Now.Sub(start) >= p.length+p.Step || start.After(f.Now) {
			return &row{} // for nobody
		}
		if byStart[start] == nil {
			byStart[start] = &row{Point: status.Point{Start: start}}
		}
		return byStart[start]
	}
	for _, point := range f.History {
		r := at(point.Start)
		r.Seen = true
		r.Join(point)
	}
	for _, s := range f.Starts {
		r := at(s.At)
		r.Started++
		r.LongestWait = max(r.LongestWait, s.Waited)
	}
	if priced(f) {
		for _, c := range f.Costs.Points {
			at(c.Start).Cost.Join(c)
		}
	}
	var all []row
	for _, start := range slices.SortedFunc(maps.Keys(byStart), time.Time.Compare) {
		all = append(all, *byStart[start])
	}
	return all
}

// Rate is what the VMs cost for an hour at the speed of this step.
func (r row) Rate() float64 { return r.Cost.USD / max(r.Cost.Length.Hours(), 1e-9) }

// Unused is the part of Rate for slots without a job.
func (r row) Unused() float64 { return r.Cost.Unused / max(r.Cost.Length.Hours(), 1e-9) }

// charts draws the history of a fleet.
func charts(f status.Fleet, p period) []chart {
	number := func(v float64) string { return fmt.Sprintf("%g", math.Round(v*10)/10) }
	d := drawing{rows(f, p), f.Now, p}
	vms := series{"VMs", "first", func(r row) float64 { return float64(r.VMs) }}
	running := series{"Running", "first", func(r row) float64 { return float64(r.Running) }}
	waiting := series{"Waiting", "first", func(r row) float64 { return float64(r.Waiting) }}
	hours := series{"VM hours", "first", func(r row) float64 { return r.VMHours }}
	all := []chart{ // first what is wanted, then what there is for it
		d.lines("Queue depth: jobs that wait", number, limit{}, waiting),
		d.waits("Longest wait for a runner"),
		d.lines("Jobs that run", number, limit{}, running),
		d.lines("VMs", number, limit{"max_vms", float64(f.MaxVMs)}, vms),
		d.lines("VM hours, rolling 24 hours", number, limit{"max_vm_hours_per_day", f.MaxVMHours}, hours),
	}
	if priced(f) {
		all = append(all, d.costs("Cost, USD per hour"))
	}
	return all
}

type limit struct {
	name  string
	value float64
}

type drawing struct {
	rows []row
	now  time.Time
	period
}

// x is the place of a moment.
func (d drawing) x(t time.Time) float64 {
	return max(0, min(width, width-math.Round(d.now.Sub(t).Seconds()/d.length.Seconds()*width*10)/10))
}

func y(value, highest float64) float64 {
	return math.Round((bottom-(bottom-top)*value/highest)*10) / 10
}

// lines draws one line for each of the series. A single one is filled.
func (d drawing) lines(title string, write func(float64) string, l limit, all ...series) chart {
	seen := slices.DeleteFunc(slices.Clone(d.rows), func(r row) bool { return !r.Seen })
	highest := l.value
	if peak := peak(seen, all...); peak > l.value || l.value == 0 {
		highest = round(peak)
	}
	c := d.draw(title, seen, highest, write, all...)
	if half := highest / 2; half != math.Trunc(half) {
		c.Ticks = slices.Delete(c.Ticks, 1, 2) // there is no half VM
	}
	if l.value > 0 {
		c.Limit = &mark{Y: y(l.value, highest), Text: l.name + " " + write(l.value)}
	}
	return c
}

// costs draws what the VMs cost at each time, and the part for slots without a job.
func (d drawing) costs(title string) chart {
	seen := slices.DeleteFunc(slices.Clone(d.rows), func(r row) bool { return r.Cost.Length == 0 })
	all := []series{{"VMs", "first", row.Rate}, {"Unused", "second", row.Unused}}
	const cent = 0.01 // the lowest end of the axis
	highest := round(peak(seen, all...)/cent) * cent
	write := func(v float64) string { return fmt.Sprintf("%g", math.Round(v*1000)/1000) }
	c := d.draw(title, seen, highest, write, all...)
	c.Spots = d.spots(seen, func(r row) string {
		text := fmt.Sprintf("VMs: $%.3f/h\nUnused: $%.3f/h", r.Rate(), r.Unused())
		if r.Cost.Unpriced {
			text += "\nThere were more VMs, of unknown price"
		}
		return text
	})
	return c
}

func peak(rows []row, all ...series) (highest float64) {
	for _, r := range rows {
		for _, s := range all {
			highest = max(highest, s.of(r))
		}
	}
	return highest
}

func (d drawing) draw(title string, seen []row, highest float64, write func(float64) string, all ...series) chart {
	c := d.chart(title, highest, write)
	for _, s := range all {
		drawn := line{Class: s.class}
		drawn.Path, drawn.Area = d.steps(seen, s, highest)
		if len(all) > 1 {
			drawn.Name, drawn.Area = s.name, ""
		}
		c.Lines = append(c.Lines, drawn)
		if len(seen) > 0 {
			c.Summary += fmt.Sprintf("%s: at most %s, at the end %s. ", s.name, write(peak(seen, s)), write(s.of(seen[len(seen)-1])))
		}
	}
	c.Spots = d.spots(seen, func(r row) string {
		var texts []string
		for _, s := range all {
			texts = append(texts, s.name+": "+write(s.of(r)))
		}
		return strings.Join(texts, "\n")
	})
	return c
}

// steps returns a line and the area below it. Both have a gap where points are missing.
func (d drawing) steps(seen []row, s series, highest float64) (path, area string) {
	var line, fill strings.Builder
	for i, r := range seen {
		from, to, at := d.x(r.Start), d.x(r.Start.Add(d.Step)), y(s.of(r), highest)
		if i > 0 && seen[i-1].Start.Add(d.Step).Equal(r.Start) {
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
	for _, r := range d.rows {
		longest = max(longest, r.LongestWait)
		jobs += r.Started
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
	for _, r := range d.rows {
		if r.LongestWait > 0 {
			from, to := d.x(r.Start), d.x(r.Start.Add(d.Step))
			at := min(bottom-2, y(r.LongestWait.Seconds(), highest.Seconds())) // a short wait is to be seen too
			c.Columns = append(c.Columns, box{X: from + 1, Y: at, Width: max(1, to-from-2), Height: bottom - at})
		}
	}
	c.Spots = d.spots(d.rows, func(r row) string {
		if r.Started == 0 {
			return "No job got a runner"
		}
		wait := "not known"
		if r.LongestWait > 0 {
			wait = r.LongestWait.Round(time.Second).String()
		}
		return fmt.Sprintf("Longest wait: %s\nJobs that got a runner: %d", wait, r.Started)
	})
	return c
}

// endedChart draws a column for each hour in which jobs ended.
func endedChart(f status.Fleet) chart {
	const hour = time.Hour
	d := drawing{now: f.Now, period: periods[0]}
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
	c := d.chart("Jobs that ended, per hour", highest, func(v float64) string { return fmt.Sprintf("%g", v) })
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
	c := chart{Title: title, Long: "last " + d.Long}
	for _, v := range []float64{0, highest / 2, highest} {
		c.Ticks = append(c.Ticks, mark{Y: y(v, highest), Text: write(v)})
	}
	for t := d.now.UTC().Truncate(d.marks); d.now.Sub(t) < d.length; t = t.Add(-d.marks) {
		if x := 100 * d.x(t) / width; x > 4 && x < 96 { // the text is centered there
			c.Hours = append(c.Hours, mark{X: math.Round(x*10) / 10, Text: t.Format("15:04")})
		}
	}
	return c
}

func (d drawing) spots(rows []row, text func(row) string) []box {
	var all []box
	for _, r := range rows {
		from, to := d.x(r.Start), d.x(r.Start.Add(d.Step))
		when := fmt.Sprintf("%s to %s UTC\n", r.Start.Format("15:04"), r.Start.Add(d.Step).Format("15:04"))
		all = append(all, box{X: from, Y: top, Width: to - from, Height: bottom - top, Text: when + text(r)})
	}
	return all
}

// Newest returns the numbers of the charts, the newest first.
func (o overview) Newest() []row {
	all := rows(o.Fleet, o.Period)
	slices.Reverse(all)
	return all
}

// history shows the numbers of the charts as a table.
func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	s.show(w, http.StatusOK, "history.html", overview{Fleet: s.fleet(), Period: periodOf(r)})
}
