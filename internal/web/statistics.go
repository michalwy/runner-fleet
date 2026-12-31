package web

import (
	"cmp"
	"context"
	"fmt"
	"html/template"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/history"
)

// Past answers questions about more than the last day.
type Past interface {
	Report(ctx context.Context, q history.Query) (*history.Report, error)
	Machines(ctx context.Context, from, to time.Time) ([]history.VMs, time.Time, error)
	Spent(ctx context.Context, from, to time.Time) (history.VMs, time.Time, error)
	Hourly(ctx context.Context, from, to time.Time) ([]history.Hour, error)
}

// reportTime is how long somebody waits for the database.
const reportTime = 20 * time.Second

// span of time for the statistics. The steps are those of the charts.
type era struct {
	Name, Short, Text string
	steps             int // or start
	step              time.Duration

	// start is when the calendar's time begins that is so many before the one of now.
	start func(now time.Time, before int) time.Time
	back  int
	other string // what it is compared with
}

const oneDay = 24 * time.Hour

// eras are those to choose from. Without a choice it is usual.
var eras = []era{
	{Name: "24h", Short: "24h", Text: "24 hours", steps: 24, step: time.Hour},
	{Name: "7d", Short: "7 days", Text: "7 days", steps: 7, step: oneDay},
	{Name: "30d", Short: "30 days", Text: "30 days", steps: 30, step: oneDay},
	{Name: "90d", Short: "90 days", Text: "90 days", steps: 90, step: oneDay},
	{Name: "1y", Short: "1 year", Text: "year", steps: 53, step: 7 * oneDay},
	{Name: "week", Short: "This week", Text: "this week", step: oneDay, start: week, other: "the same part of last week"},
	{Name: "last-week", Short: "Last week", Text: "last week", step: oneDay, start: week, back: 1, other: "the week before"},
	{Name: "month", Short: "This month", Text: "this month", step: oneDay, start: month, other: "the same part of last month"},
	{Name: "last-month", Short: "Last month", Text: "last month", step: oneDay, start: month, back: 1, other: "the month before"},
}

// week begins on Monday. All days are those of UTC, as on the bills of the clouds.
func week(now time.Time, before int) time.Time {
	return time.Date(now.Year(), now.Month(), now.Day()-(int(now.Weekday())+6)%7-7*before, 0, 0, 0, 0, time.UTC)
}

func month(now time.Time, before int) time.Time {
	return time.Date(now.Year(), now.Month()-time.Month(before), 1, 0, 0, 0, 0, time.UTC)
}

// calendar returns a week or a month until now, and what to compare it with. One that is not over is compared with the same part of the one before.
func (e era) calendar(now time.Time) (from, to time.Time, other history.Span) {
	from, other = e.start(now, e.back), history.Span{From: e.start(now, e.back+1)}
	if other.To = from; e.back > 0 {
		return from, e.start(now, e.back-1), other
	}
	to = now
	if !to.After(from) {
		to = from.Add(time.Second) // it begins in this moment
	}
	if part := other.From.Add(to.Sub(from)); part.Before(other.To) { // the one before can be shorter
		other.To = part
	}
	return from, to, other
}

// Long is the time in words.
func (e era) Long() string {
	if e.start != nil {
		return e.Text
	}
	return "last " + e.Text
}

// Against is what the time is compared with.
func (e era) Against() string { return cmp.Or(e.other, "the "+e.Text+" before") }

const usual = 2

// view is what the address of the page asks for.
type view struct {
	Last, By, Sort, Dir                      string
	Repository, Job, Machine, Cloud, Outcome string
	Where                                    string
	VMSort, VMDir                            string // of the table of the VMs
}

// jobKey and jobOf put a job into an address. The name of a repository has no such sign.
func jobKey(j history.JobID) string { return j.Repository + "|" + j.Workflow + "|" + j.Name }

func jobOf(key string) (j history.JobID) {
	if parts := strings.SplitN(key, "|", 3); len(parts) == 3 {
		return history.JobID{Repository: parts[0], Workflow: parts[1], Name: parts[2]}
	}
	return j
}

func viewOf(r *http.Request) view {
	v := view{
		Last: r.FormValue("last"), By: r.FormValue("by"), Sort: r.FormValue("sort"), Dir: r.FormValue("dir"), Repository: r.FormValue("repository"),
		Job: r.FormValue("job"), Machine: r.FormValue("machine"), Cloud: r.FormValue("cloud"), Outcome: r.FormValue("result"),
		Where: r.FormValue("where"), VMSort: r.FormValue("vmsort"), VMDir: r.FormValue("vmdir"),
	}
	if by := history.By(v.By); by != history.ByRepository && by != history.ByMachine && by != history.ByPlace {
		v.By = string(history.ByJob)
	}
	if j := jobOf(v.Job); j == (history.JobID{}) || v.Repository != "" && j.Repository != v.Repository {
		v.Job = ""
	}
	if !slices.ContainsFunc(eras, func(e era) bool { return e.Name == v.Last }) {
		v.Last = eras[usual].Name
	}
	if columns[v.Sort] == nil {
		v.Sort, v.Dir = "", ""
	}
	if kinds[v.VMSort] == nil {
		v.VMSort, v.VMDir = "", ""
	}
	return v
}

// link is the address of a view. What is as usual is not in it.
func (v view) link() string {
	q := url.Values{}
	for _, p := range [][3]string{
		{"last", v.Last, eras[usual].Name}, {"by", v.By, string(history.ByJob)}, {"sort", v.Sort}, {"dir", v.Dir}, {"repository", v.Repository}, {"job", v.Job},
		{"machine", v.Machine}, {"cloud", v.Cloud}, {"result", v.Outcome}, {"where", v.Where}, {"vmsort", v.VMSort}, {"vmdir", v.VMDir},
	} {
		if p[1] != p[2] {
			q.Set(p[0], p[1])
		}
	}
	if len(q) == 0 {
		return "statistics"
	}
	return "statistics?" + q.Encode()
}

func (v view) era() era {
	return eras[slices.IndexFunc(eras, func(e era) bool { return e.Name == v.Last })]
}

func (v view) query(now time.Time) history.Query {
	e := v.era()
	now = now.UTC()
	q := history.Query{
		From: now.Truncate(min(e.step, oneDay)).Add(-e.step*time.Duration(e.steps) + min(e.step, oneDay)), To: now, Step: e.step, By: history.By(v.By),
		Repository: v.Repository, Machine: v.Machine, Cloud: v.Cloud, Result: v.Outcome, Job: jobOf(v.Job), Where: v.Where,
	}
	if e.start != nil {
		q.From, q.To, q.Other = e.calendar(now)
	}
	return q
}

// statistics is the page.
type statistics struct {
	overview
	*history.Report
	View   view
	Failed bool
	query  history.Query
}

func (s *Server) statistics(w http.ResponseWriter, r *http.Request) {
	f := s.fleet()
	p := statistics{overview: overview{Fleet: f, SignedIn: s.signedIn(r), HasPast: true}, View: viewOf(r)}
	p.Workflows = p.workflows()
	p.query = p.View.query(f.Now)
	ctx, cancel := context.WithTimeout(r.Context(), reportTime)
	defer cancel()
	found, err := s.Past.Report(ctx, p.query)
	if r.Context().Err() != nil {
		return // nobody waits for it any more
	}
	s.mu.Lock()
	news := (err != nil) != s.pastFails
	s.pastFails = err != nil
	s.mu.Unlock()
	if err != nil {
		if news {
			slog.New(s.log).Warn("the statistics cannot be read; everything else goes on", "error", err)
		}
		found, p.Failed = &history.Report{}, true
	}
	p.Report = found
	p.sort()
	s.show(w, http.StatusOK, "statistics.html", p)
}

// Era is the time that the page is about.
func (p statistics) Era() era { return p.View.era() }

// steps is how many the charts have. A week or a month has all its days, also those to come.
func (p statistics) steps() int {
	e := p.Era()
	if e.start == nil {
		return e.steps
	}
	return int(e.start(p.query.From, -1).Sub(p.query.From) / e.step)
}

// each says what each bar of the charts is about.
func (p statistics) each() string {
	return map[time.Duration]string{time.Hour: "an hour", oneDay: "a day", 7 * oneDay: "a week"}[p.query.Step]
}

// Job is the only one that the page is about, or empty.
func (p statistics) Job() history.JobID { return jobOf(p.View.Job) }

// Filtered tells whether not all jobs count.
func (p statistics) Filtered() bool { return p.View.All() != p.View.link() }

// All is the same page about all jobs.
func (v view) All() string {
	return view{Last: v.Last, By: v.By, Sort: v.Sort, Dir: v.Dir, VMSort: v.VMSort, VMDir: v.VMDir}.link()
}

// Outside tells whether there are jobs elsewhere to choose from. Without them the page does not mention them.
func (p statistics) Outside() bool { return len(p.Places) > 0 || p.View.Where != "" }

// Split tells whether the jobs of the page are partly in the fleet and partly not.
func (p statistics) Split() bool { return p.Now.Elsewhere > 0 && p.Now.Elsewhere < p.Now.Jobs }

// NoFleet tells whether no job of the page is of the fleet.
func (p statistics) NoFleet() bool { return p.Now.Elsewhere == p.Now.Jobs }

// AllJobs is the same page without the choice of a job.
func (p statistics) AllJobs() string { p.View.Job = ""; return p.View.link() }

// choice is something to choose.
type choice struct {
	Text, Value, Link string
	Help              string
	Now               bool
}

// Eras are the links between the times: those until now, and those of the calendar.
func (p statistics) Eras() [][]choice {
	all := make([][]choice, 2)
	for _, e := range eras {
		v := p.View
		v.Last = e.Name
		c, kind := choice{Text: e.Short, Link: v.link(), Now: v.Last == p.View.Last}, 0
		if e.start != nil {
			q := v.query(p.Fleet.Now)
			c.Help, kind = days(q.From, q.To)+", compared with "+days(q.Other.From, q.Other.To), 1
		}
		all[kind] = append(all[kind], c)
	}
	return all
}

// days writes the first and the last day of a time.
func days(from, to time.Time) string {
	first, last := from.Format("2 Jan"), to.Add(-1).Format("2 Jan")
	if first == last {
		return first
	}
	return first + " to " + last
}

// Bys are the links between the groups.
func (p statistics) Bys() (all []choice) {
	groups := []history.By{history.ByJob, history.ByRepository, history.ByMachine}
	if p.Outside() {
		groups = append(groups, history.ByPlace)
	}
	for _, by := range groups {
		v := p.View
		v.By = string(by)
		all = append(all, choice{Text: cmp.Or(map[history.By]string{history.ByPlace: "Where"}[by], strings.ToUpper(v.By[:1])+v.By[1:]), Link: v.link(), Now: v.By == p.View.By})
	}
	return all
}

type filter struct {
	Name, Title string
	Choices     []choice
	Set         bool
}

// chosen marks what is chosen. It stays in the list also if no job fits it, by default with its value as the text.
func (f filter) chosen(value, text string) filter {
	if value == "" {
		return f
	}
	f.Set = true
	at := slices.IndexFunc(f.Choices, func(c choice) bool { return c.Value == value })
	if at < 0 {
		at = len(f.Choices)
		f.Choices = append(f.Choices, choice{Text: cmp.Or(text, value), Value: value})
	}
	f.Choices[at].Now = true
	return f
}

func choices(values []string, text func(string) string) (all []choice) {
	for _, v := range values {
		all = append(all, choice{Text: text(v), Value: v})
	}
	return all
}

// Filters are the lists to choose from.
func (p statistics) Filters() []filter {
	jobs := []choice{}
	for _, j := range p.Jobs {
		c := choice{Text: j.Name, Value: jobKey(j)}
		if j.Workflow != "" {
			c.Text = j.Workflow + " / " + j.Name
		}
		if p.View.Repository == "" {
			c.Text = p.Short(j.Repository) + ": " + c.Text
		}
		jobs = append(jobs, c)
	}
	same := func(s string) string { return s }
	all := []filter{
		filter{Name: "repository", Title: "Repository", Choices: choices(p.Repositories, p.Short)}.chosen(p.View.Repository, ""),
		filter{Name: "job", Title: "Job", Choices: jobs}.chosen(p.View.Job, jobOf(p.View.Job).Name),
		filter{Name: "machine", Title: "Machine", Choices: choices(p.MachineTypes, same)}.chosen(p.View.Machine, ""),
		filter{Name: "cloud", Title: "Cloud", Choices: choices(p.Clouds, cloudName)}.chosen(p.View.Cloud, ""),
		filter{Name: "result", Title: "Result", Choices: choices([]string{"succeeded", "failed", "canceled", history.Lost}, outcome)}.chosen(p.View.Outcome, ""),
	}
	if !p.Outside() {
		return all
	}
	where := filter{Name: "where", Title: "Where", Choices: append([]choice{{Text: "Fleet", Value: history.Fleet}}, choices(p.Places, same)...)}
	return append([]filter{where.chosen(p.View.Where, "")}, all...)
}

func cloudName(name string) string {
	return cmp.Or(map[string]string{"google": "Google Cloud", "aws": "AWS", "verda": "Verda"}[name], name)
}

func outcome(result string) string {
	return cmp.Or(map[string]string{"canceled": "cancelled", history.Lost: "VM lost"}[result], result)
}

// column is one of the table of groups.
type column struct {
	Name, Title, Help string
	Table             string // only if the page has another table with such names
	Class             string
	Sort              choice // Now: it is sorted by this one
	Down              bool
}

// columns are what the groups can be sorted by.
var columns = map[string]func(a, b history.Group) int{
	"name": func(a, b history.Group) int {
		return cmp.Or(byText(a.Name, b.Name), byText(a.Repository, b.Repository), byText(a.Machine, b.Machine), byText(a.Place, b.Place))
	},
	"repository": func(a, b history.Group) int { return byText(a.Repository, b.Repository) },
	"where":      func(a, b history.Group) int { return byText(spots(a), spots(b)) },
	"job_time":   func(a, b history.Group) int { return cmp.Compare(a.Measured, b.Measured) },
	"jobs":       func(a, b history.Group) int { return cmp.Compare(a.Jobs, b.Jobs) },
	"failed":     func(a, b history.Group) int { return cmp.Compare(a.FailedPart(), b.FailedPart()) },
	"lost":       func(a, b history.Group) int { return cmp.Compare(a.Lost, b.Lost) },
	"waited":     func(a, b history.Group) int { return cmp.Compare(a.Waited, b.Waited) },
	"ran":        func(a, b history.Group) int { return cmp.Compare(a.Ran, b.Ran) },
	"long":       func(a, b history.Group) int { return cmp.Compare(a.LongRun, b.LongRun) },
	"change":     func(a, b history.Group) int { return cmp.Compare(cmp.Or(a.Change, 1), cmp.Or(b.Change, 1)) },
	"cpus":       func(a, b history.Group) int { return cmp.Compare(a.CPUs, b.CPUs) },
	"memory":     func(a, b history.Group) int { return cmp.Compare(a.HighMemory, b.HighMemory) },
	"each":       func(a, b history.Group) int { return cmp.Compare(a.Each(), b.Each()) },
	"cost":       func(a, b history.Group) int { return cmp.Compare(a.Cost, b.Cost) },
	"saved":      func(a, b history.Group) int { return cmp.Compare(a.Saved, b.Saved) },
}

func spots(g history.Group) string {
	var all []string
	for _, s := range g.Spots {
		all = append(all, s.Place+s.Cloud)
	}
	return strings.Join(all, " ")
}

func byText(a, b string) int { return cmp.Compare(strings.ToLower(a), strings.ToLower(b)) }

// text tells whether a column begins with the smallest value when somebody chooses it.
func text(name string) bool {
	switch name {
	case "name", "repository", "where", "machine", "kind", "zone", "profile":
		return true
	}
	return false
}

// sorted returns the column that counts and whether the largest value is first.
func (p statistics) sorted() (name string, down bool) {
	name = cmp.Or(p.View.Sort, "cost")
	if p.View.Sort == "" && p.Now.Priced == 0 {
		name = "jobs"
	}
	return name, falls(name, p.View.Dir)
}

// falls tells whether the largest value is first in a table that is sorted by a column.
func falls(name, dir string) bool { return dir == "down" || dir != "up" && !text(name) }

func (p statistics) sort() {
	name, down := p.sorted()
	slices.SortFunc(p.Groups, func(a, b history.Group) int {
		n := columns[name](a, b)
		if down {
			n = -n
		}
		return cmp.Or(n, cmp.Compare(b.Jobs, a.Jobs), columns["name"](a, b))
	})
}

// Columns are those of the table of groups.
func (p statistics) Columns() []column {
	all := []column{
		{Name: "jobs", Title: "Jobs"}, {Name: "failed", Title: "Failed"}, {Name: "lost", Title: "VM lost", Help: "The VM was taken away while the job ran"},
		{Name: "waited", Title: "Waited", Help: "For a runner: the middle value"},
		{Name: "ran", Title: "Ran", Help: "The middle value of the jobs that succeeded"},
		{Name: "long", Title: "Slowest 10 %", Help: "One of ten jobs that succeeded ran longer than this"},
		{Name: "change", Title: "Change", Help: "Of the run time, against " + p.Era().Against() + ". Each job is compared only on the same kind of machine"},
	}
	if p.Now.WithUsage > 0 && history.By(p.View.By) == history.ByJob {
		all = append(all, column{Name: "cpus", Title: "CPUs", Help: "How many processors a run that succeeded kept busy on average: the middle value"},
			column{Name: "memory", Title: "Memory", Help: "One of twenty runs that succeeded needed more than this, without copies of files on the disk"})
	}
	if p.Now.Priced > 0 {
		all = append(all, column{Name: "each", Title: "Cost each", Help: "Estimated, of a job on average: its part of the VM, for the time that it ran"},
			column{Name: "cost", Title: "Cost", Help: "Estimated, of all these jobs, without unused slots"})
	}
	if p.Now.Saved > 0 {
		all = append(all, column{Name: "saved", Title: "Saved", Help: "What the jobs on free minutes would have cost by the price list. It is in no cost"})
	}
	switch history.By(p.View.By) {
	case history.ByMachine:
		all = slices.Insert(all, 0, column{Name: "job_time", Title: "Job time", Help: "How long the same jobs take here, compared with the other machines, and job_time in the configuration"})
		all = slices.Insert(all, 0, column{Name: "name", Title: "Machine"})
	case history.ByRepository:
		all = slices.Insert(all, 0, column{Name: "repository", Title: "Repository"})
	case history.ByPlace:
		all = slices.Insert(all, 0, column{Name: "name", Title: "Where"})
	default:
		first := []column{{Name: "name", Title: "Job"}, {Name: "repository", Title: "Repository"}}
		if p.Outside() {
			first = append(first, column{Name: "where", Title: "Where"})
		}
		all = slices.Insert(all, 0, first...)
	}
	now, down := p.sorted()
	return sortable(all, now, down, func(name, dir string) string {
		v := p.View
		v.Sort, v.Dir = name, dir
		return v.link()
	})
}

// sortable completes the columns of a table that is sorted by one of them. A click on that one turns the order round.
func sortable(all []column, now string, down bool, link func(name, dir string) string) []column {
	for i := range all {
		c := &all[i]
		if !text(c.Name) {
			c.Class = "n"
		}
		dir := ""
		if c.Name == now {
			c.Sort.Now, c.Down = true, down
			if down != text(c.Name) {
				dir = map[bool]string{true: "up", false: "down"}[down]
			}
		}
		c.Sort.Link = link(c.Name, dir)
	}
	return all
}

// Into is the page about one group.
func (p statistics) Into(g history.Group) string {
	v := p.View
	v.By, v.Sort, v.Dir = "", "", ""
	switch history.By(p.View.By) {
	case history.ByMachine:
		v.Machine, v.Cloud = g.Machine, g.Cloud
		if g.Place != "" {
			v.Where = g.Place
		}
	case history.ByPlace:
		v.Where = cmp.Or(g.Place, history.Fleet)
	case history.ByRepository:
		v.Repository = g.Repository
	default:
		v.Job = jobKey(g.JobID)
	}
	v.By = string(history.ByJob)
	return v.link()
}

// Spark is a small line of the run time.
func (p statistics) Spark(g history.Group) string {
	highest := slices.Max(append([]float64{1}, g.Trend...))
	var points []point
	for i, v := range g.Trend {
		if v > 0 {
			points = append(points, point{100 * (float64(i) + 0.5) / float64(len(g.Trend)), math.Round((19-18*v/highest)*10) / 10})
		}
	}
	return through(points, 1.5)
}

// Trend are the numbers of the same line, one for each of StepNames. The script shows them.
func (statistics) Trend(g history.Group) string {
	all := make([]string, len(g.Trend))
	for i, v := range g.Trend {
		if v > 0 {
			all[i] = lasted(v)
		}
	}
	return strings.Join(all, "|")
}

// StepNames are the times of all steps, also of those without jobs.
func (p statistics) StepNames() string {
	var all []string
	for i := range p.steps() {
		all = append(all, p.name(p.query.From.Add(time.Duration(i)*p.query.Step)))
	}
	return strings.Join(all, "|")
}

// longest is the end of the bars of the machines.
func (p statistics) longest() float64 {
	longest := 1.0
	for _, m := range p.Machines {
		longest = max(longest, m.LongRun)
	}
	return longest
}

type point struct{ x, y float64 }

// through draws a line through points. A single one becomes a short line.
func through(points []point, short float64) string {
	var line strings.Builder
	if len(points) == 1 {
		fmt.Fprintf(&line, "M%.1f %gh%g", points[0].x-short, points[0].y, 2*short)
		return line.String()
	}
	for i, at := range points {
		fmt.Fprintf(&line, "%c%.1f %g", "ML"[min(i, 1)], at.x, at.y)
	}
	return line.String()
}

// value is one number of each step.
type value struct {
	name string
	of   func(history.Numbers) float64
}

func lasted(s float64) string { return took(time.Duration(s * float64(time.Second))) }

// Charts are those of the page.
func (p statistics) Charts() []chart {
	count := func(v float64) string { return fmt.Sprintf("%g", math.Round(v*10)/10) }
	dollars := func(v float64) string {
		if v == 0 {
			return "0"
		}
		return fmt.Sprintf("$%.3g", v)
	}
	jobs := []value{{"Succeeded", func(n history.Numbers) float64 { return float64(n.Succeeded) }}, {"Not succeeded", func(n history.Numbers) float64 { return float64(n.Jobs - n.Succeeded) }}}
	costs := []value{{"Cost", func(n history.Numbers) float64 { return n.Cost }}}
	if p.Split() {
		jobs = []value{{"Fleet", func(n history.Numbers) float64 { return float64(n.Jobs - n.Elsewhere) }}, {"Elsewhere", func(n history.Numbers) float64 { return float64(n.Elsewhere) }}}
	}
	if p.Split() && p.Now.ElsewhereCost > 0 {
		costs = []value{{"Fleet", func(n history.Numbers) float64 { return n.Cost - n.ElsewhereCost }}, {"Elsewhere", func(n history.Numbers) float64 { return n.ElsewhereCost }}}
	}
	all := []chart{p.bars("Jobs "+p.each(), count, 1, jobs...)}
	if p.Now.Priced > 0 {
		all = append(all, p.bars("Cost "+p.each(), dollars, 0.0001, costs...))
	}
	return append(all,
		p.times("Run time", value{"Middle", func(n history.Numbers) float64 { return n.Ran }}, value{"Slowest 10 %", func(n history.Numbers) float64 { return n.LongRun }}),
		p.times("Waited", value{"Middle", func(n history.Numbers) float64 { return n.Waited }}, value{"Slowest 10 %", func(n history.Numbers) float64 { return n.LongWait }}))
}

// at returns the place of a step in a chart and how wide it is.
func (p statistics) at(start time.Time) (x, wide float64) {
	wide = width / float64(p.steps())
	return float64(start.Sub(p.query.From)/p.query.Step) * wide, wide
}

func (p statistics) name(start time.Time) string {
	start = start.UTC()
	switch p.query.Step {
	case time.Hour:
		return start.Format("2 Jan, 15:04") + " to " + start.Add(time.Hour).Format("15:04 UTC")
	case oneDay:
		return start.Format("Mon 2 Jan")
	}
	return start.Format("2 Jan") + " to " + start.Add(p.query.Step-1).Format("2 Jan")
}

// axes returns a chart without data.
func (p statistics) axes(title string, highest float64, write func(float64) string, values []value) chart {
	c := chart{Title: title, Long: p.Era().Long()}
	for _, v := range []float64{0, highest / 2, highest} {
		c.Ticks = append(c.Ticks, mark{Y: y(v, highest), Text: write(v)})
	}
	n := p.steps()
	every := (n + 5) / 6
	for i := every / 2; i < n; i += every {
		start := p.query.From.Add(time.Duration(i) * p.query.Step)
		text := start.Format("2 Jan")
		if p.query.Step == time.Hour {
			text = start.Format("15:04")
		}
		c.Hours = append(c.Hours, mark{X: math.Round(1000*(float64(i)+0.5)/float64(n)) / 10, Text: text})
	}
	for _, s := range p.Steps {
		x, wide := p.at(s.Start)
		text := p.name(s.Start)
		for _, v := range values {
			text += "\n" + v.name + ": " + write(v.of(s.Numbers))
		}
		c.Spots = append(c.Spots, box{X: x, Y: top, Width: wide, Height: bottom - top, Text: text})
	}
	c.Summary = fmt.Sprintf("At most %s.", write(highest))
	return c
}

var classes = []string{"first", "second"}

// bars draws the values on top of each other.
func (p statistics) bars(title string, write func(float64) string, least float64, values ...value) chart {
	peak := least
	for _, s := range p.Steps {
		sum := 0.0
		for _, v := range values {
			sum += v.of(s.Numbers)
		}
		peak = max(peak, sum)
	}
	highest := round(peak/least) * least
	c := p.axes(title, highest, write, values)
	if least == 1 && highest == 1 {
		c.Ticks = slices.Delete(c.Ticks, 1, 2) // there is no half job
	}
	for i, v := range values {
		if len(values) > 1 {
			c.Lines = append(c.Lines, line{Name: v.name, Class: classes[i]})
		}
	}
	for _, s := range p.Steps {
		x, wide := p.at(s.Start)
		low := 0.0
		for i, v := range values {
			one := v.of(s.Numbers)
			if one <= 0 {
				continue
			}
			from, to := y(low, highest), y(low+one, highest)
			gap := 0.0
			if low > 0 && from-to > 3 {
				gap = 1.5
			}
			c.Columns = append(c.Columns, box{X: x + wide*0.12, Y: to, Width: wide * 0.76, Height: max(1, from-to-gap), Class: classes[i]})
			low += one
		}
	}
	return c
}

// times draws a line for each value.
func (p statistics) times(title string, values ...value) chart {
	peak := 0.0
	for _, s := range p.Steps {
		for _, v := range values {
			peak = max(peak, v.of(s.Numbers))
		}
	}
	highest := scale[len(scale)-1]
	if i := slices.IndexFunc(scale, func(d time.Duration) bool { return d.Seconds() >= peak }); i >= 0 {
		highest = scale[i]
	}
	c := p.axes(title, highest.Seconds(), func(s float64) string {
		if s == 0 {
			return "–"
		}
		return lasted(s)
	}, values)
	for i, tick := range []time.Duration{0, highest / 2, highest} {
		c.Ticks[i].Text = strings.TrimPrefix(span(tick), "0s")
	}
	c.Ticks[0].Text = "0"
	for i, v := range values {
		var points []point
		for _, s := range p.Steps {
			if now := v.of(s.Numbers); now > 0 {
				x, wide := p.at(s.Start)
				points = append(points, point{x + wide/2, y(now, highest.Seconds())})
			}
		}
		c.Lines = append(c.Lines, line{Name: v.name, Class: classes[i], Path: through(points, 6)})
	}
	return c
}

// changed writes how something changed. More is bad, unless it is neither.
func changed(factor float64, neither bool) template.HTML {
	percent := math.Round(100 * (factor - 1))
	switch {
	case factor <= 0:
		return ""
	case math.Abs(percent) < 5: // less is no news
		return `<span class="quiet">±0</span>`
	}
	class, text := "bad", fmt.Sprintf("▲ +%.0f %%", percent)
	if percent < 0 {
		class, text = "good", fmt.Sprintf("▼ −%.0f %%", -percent)
	}
	if neither {
		class = "quiet"
	}
	return template.HTML(fmt.Sprintf(`<span class="%s">%s</span>`, class, text)) //nolint:gosec // no text of others
}

// Against compares two numbers of the page.
func (statistics) Against(now, before float64, neither bool) template.HTML {
	if now <= 0 || before <= 0 {
		return ""
	}
	return changed(now/before, neither)
}

// Whole is the same for a number of jobs.
func (statistics) Whole(n int) float64 { return float64(n) }

// Bar is how long a bar is, of 1000.
func (p statistics) Bar(seconds float64) float64 { return math.Round(996 * seconds / p.longest()) }

// IdlePart is the part of the cost of the VMs that no job used.
func (p statistics) IdlePart() float64 { return p.Idle() / max(p.VMCost, 1e-9) }

// CostGap says what is missing in the costs, or nothing.
func (p statistics) CostGap() string {
	now := p.Now
	var all []string
	if unknown := now.Jobs - now.Priced - now.Free - now.Included; now.Priced > 0 && unknown > 0 {
		all = append(all, fmt.Sprintf("Without the cost of %d jobs, which is not known.", unknown))
	}
	if p.VMCost > 0 && p.Unpriced > 0 {
		all = append(all, fmt.Sprintf("Without %d VMs whose price is not known.", p.Unpriced))
	}
	return strings.Join(all, " ")
}

// pastRows is a list of jobs.
type pastRows struct {
	overview
	At   time.Time
	Jobs []history.Job
	One  bool   // all of them are the same job
	Used bool   // show what they used
	Era  string // the time that the page is about
}

// Rows makes a list.
func (p statistics) Rows(jobs []history.Job) pastRows {
	return pastRows{p.overview, p.Fleet.Now, jobs, p.Job().Name != "", anyUsage(jobs), p.View.Last}
}

// Gap says what is missing for the time that the page is about, or nothing.
func (p statistics) Gap() string {
	if !p.Since.IsZero() && p.Since.Sub(p.query.From) > p.query.Step {
		return "The history begins on " + p.Since.UTC().Format("2 Jan 2006, 15:04 UTC") + "."
	}
	if before := p.query.Before(); p.Since.Sub(before.From) > p.query.Step && p.Since.Before(before.To) {
		return "The history begins on " + p.Since.UTC().Format("2 Jan 2006, 15:04 UTC") + ", so what it is compared with is not complete."
	}
	return ""
}
