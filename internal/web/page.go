package web

import (
	"bytes"
	"cmp"
	"fmt"
	"html/template"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/michalwy/runner-fleet/internal/status"
)

// How many lines of the log are on the page. All that are kept have a page of their own.
const (
	shown   = 12
	trouble = 5   // older warnings and errors
	listed  = 100 // jobs, of which up to
	waiting = 30  // wait
	running = 50  // run
)

var functions = template.FuncMap{
	"clock":    func(t time.Time) string { return t.UTC().Format("15:04:05 UTC") },
	"hours":    func(h float64) string { return fmt.Sprintf("%.1f", h) },
	"day":      func(t time.Time) string { return t.UTC().Format("Mon 2 Jan, 15:04 UTC") },
	"span":     span,
	"brief":    brief,
	"plain":    plain,
	"exact":    func(d time.Duration) string { return d.Round(time.Second).String() },
	"until":    func(t time.Time, step time.Duration) string { return t.Add(step).UTC().Format("15:04") },
	"script":   func() template.JS { return script },
	"look":     func() string { return look },
	"at":       func(v status.Variant, p status.Profile, now time.Time) variantAt { return variantAt{v, p, now} },
	"stamp":    stamp,
	"age":      age,
	"left":     left,
	"when":     when,
	"line":     lineOf,
	"live":     live,
	"paces":    paces,
	"purpose":  purposeOf,
	"iso":      iso,
	"usd":      func(v float64) string { return fmt.Sprintf("%.4f", v) },
	"money":    money,
	"used":     usageOf,
	"amount":   amount,
	"cpus":     processors,
	"changed":  changed,
	"part1":    func(v float64) string { return fmt.Sprintf("%.1f %%", 100*v) },
	"part":     func(v float64) string { return fmt.Sprintf("%.0f %%", 100*v) },
	"percent":  func(v float64) string { return fmt.Sprintf("%.3g %%", 100*v) },
	"letter":   func(name string) string { r, _ := utf8.DecodeRuneInString(name); return strings.ToUpper(string(r)) },
	"duration": took,
	"average":  func(seconds float64) string { return took(time.Duration(seconds * float64(time.Second))) },
	"size": func(n int64) string {
		if n%(1<<30) == 0 {
			return fmt.Sprintf("%d GB", n>>30)
		}
		return fmt.Sprintf("%d MB", n>>20)
	},
}

// plain writes the durations within a text as people do: 5m and not 5m0s.
var plain = strings.NewReplacer("h0m0s", "h", "m0s", "m").Replace

func brief(d time.Duration) string { return plain(d.String()) }

// variantAt is a variant with its profile and the time of the page.
type variantAt struct {
	status.Variant
	Profile status.Profile
	Now     time.Time
}

func (v variantAt) Active() bool { return v.Name != "" && v.Name == v.Profile.Active }

// pace is how often a page is new.
type pace struct{ time.Duration }

func (p pace) String() string { return brief(p.Duration) }

func paces(all ...string) (paces []pace, err error) {
	for _, text := range all {
		d, err := time.ParseDuration(text)
		if err != nil {
			return nil, err
		}
		paces = append(paces, pace{d})
	}
	return paces, nil
}

func iso(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// stamp writes how far away a time is, with the time itself for whoever points at it. The script of the page keeps it right.
func stamp(t, now time.Time) template.HTML {
	return template.HTML(fmt.Sprintf(`<time datetime="%s" title="%s">%s</time>`, iso(t), t.UTC().Format("Mon 2 Jan, 15:04:05 UTC"), elapsed(now.Sub(t).Abs()))) //nolint:gosec // no text of others
}

// priceOld is when people are told that a price is old. Usually it is read each hour.
const priceOld = 90 * time.Minute

// age is the cell of a price with how long ago it was read: now, 25m, 3h. The script of the page keeps it right.
func age(c status.Candidate, now time.Time) template.HTML {
	old, text := now.Sub(c.PriceFrom), "now"
	if old >= time.Hour {
		text = fmt.Sprintf("%dh", int(old.Hours()))
	} else if old >= time.Minute {
		text = fmt.Sprintf("%dm", int(old.Minutes()))
	}
	title, mark, class := "The price was read "+c.PriceFrom.UTC().Format("Mon 2 Jan, 15:04:05 UTC"), "", "quiet"
	if !c.PriceSince.IsZero() {
		title += ". The cloud has had it since " + c.PriceSince.UTC().Format("Mon 2 Jan, 15:04 UTC")
	}
	if old >= priceOld {
		title, mark, class = title+". It could not be read again after that", "▲ ", "bad"
	}
	return template.HTML(fmt.Sprintf(`<span class="%s" title="%s">%s<time datetime="%s" data-short>%s</time></span>`, class, title, mark, iso(c.PriceFrom), text)) //nolint:gosec // no text of others
}

// left is stamp without the title, for a cell that has one of its own.
func left(t, now time.Time) template.HTML {
	return template.HTML(fmt.Sprintf(`<time datetime="%s">%s</time>`, iso(t), elapsed(now.Sub(t).Abs()))) //nolint:gosec // no text of others
}

// live is how long a job has waited or run that still does. It has its seconds after an hour too.
func live(since, now time.Time) template.HTML {
	if since.IsZero() {
		return "–"
	}
	return template.HTML(fmt.Sprintf(`<time datetime="%s" data-exact title="since %s">%s</time>`, iso(since), since.UTC().Format("Mon 2 Jan, 15:04:05 UTC"), counted(now.Sub(since)))) //nolint:gosec // no text of others
}

// when is a cell of a list with the time of something: how long ago it was, and after an hour the time itself, with the date if that
// is another one. The script of the page does the same as time goes on.
func when(t, now time.Time) template.HTML {
	if t.IsZero() {
		return `<td title="Not known yet">–</td>`
	}
	t, now = t.UTC(), now.UTC()
	full, text := t.Format("2 Jan, 15:04"), elapsed(now.Sub(t))+" ago"
	if now.Sub(t) >= time.Hour {
		text = full
		if t.Format(time.DateOnly) == now.Format(time.DateOnly) {
			text = t.Format("15:04")
		}
	}
	return template.HTML(fmt.Sprintf(`<td data-at="%s" data-full="%s" title="%s">%s</td>`, iso(t), full, t.Format("Mon 2 Jan, 15:04:05 UTC"), text)) //nolint:gosec // no text of others
}

// elapsed is for a time that goes on: 45s, 5m07s, 2h 10m.
func elapsed(d time.Duration) string {
	if d < time.Hour {
		return counted(d)
	}
	return span(d)
}

// counted writes a duration with its seconds: 45s, 5m07s, 1h02m07s.
func counted(d time.Duration) string {
	s := int(max(0, d).Seconds())
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm%02ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh%02dm%02ds", s/3600, s/60%60, s%60)
}

// span writes a duration for people: 45s, 5m, 2h 10m.
func span(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(max(0, d).Seconds()))
	}
	text := strings.TrimSuffix(d.Truncate(time.Minute).String(), "0s")
	return strings.TrimSuffix(strings.Replace(text, "h", "h ", 1), " 0m")
}

// took writes how long a job waited or ran. Zero is not known.
func took(d time.Duration) string {
	switch {
	case d <= 0:
		return "–"
	case d < 10*time.Minute:
		return counted(d.Round(time.Second))
	}
	return span(d.Round(time.Minute))
}

// money writes USD. Zero is not known.
func money(usd float64) string {
	switch {
	case usd <= 0:
		return "–"
	case usd < 0.001:
		return "<$0.001"
	case usd < 0.1:
		return fmt.Sprintf("$%.3f", usd)
	}
	return fmt.Sprintf("$%.2f", usd)
}

type overview struct {
	status.Fleet
	Log        []entry
	Trouble    []entry
	CanSwitch  bool
	CanSet     bool
	SignedIn   bool
	HasPast    bool
	Prometheus bool
	Period     period
	Uses       uses
	Workflows  workflows
}

func (o overview) Waiting() int { n, _ := o.Jobs(); return n }

// Wrong tells whether anything keeps the fleet from its work, apart from a controller that has just started.
func (o overview) Wrong() bool {
	return !o.Active && !o.Starting || o.HoursUsed() || slices.ContainsFunc(o.Clouds, func(c status.Cloud) bool { return c.Problem != "" })
}

// LongestSince is since when the job of the fleet waits that waits longest, or zero if none waits or GitHub has not named one yet.
func (o overview) LongestSince() (since time.Time) {
	for _, j := range o.Current {
		if j.Started.IsZero() && !j.Starting && !j.Queued.IsZero() && (since.IsZero() || j.Queued.Before(since)) {
			since = j.Queued
		}
	}
	return since
}

func (o overview) Running() int { _, n := o.Jobs(); return n }

func (o overview) Charts() []chart { return charts(o.Fleet, o.Period) }

// Begins is when the history begins, if that is within the period.
func (o overview) Begins() time.Time {
	if len(o.History) > 0 && o.Now.Sub(o.History[0].Start) < o.Period.length {
		return o.History[0].Start
	}
	return time.Time{}
}

func (o overview) Obstacles() []string { return o.Fleet.Obstacles() }

// HoursUsed tells whether the limit of VM hours keeps new VMs away, as in Obstacles. A controller that waits for its turn does not know it.
func (o overview) HoursUsed() bool {
	return o.WaitsFor == "" && o.MaxVMHours > 0 && o.VMHours+o.AssumedHours >= o.MaxVMHours
}

// Ago is how long ago something was, or how long it is until then.
func (o overview) Ago(t time.Time) template.HTML { return stamp(t, o.Now) }

// Ignored lists the settings that a person changed to something that does not count.
func (o overview) Ignored() []status.Setting {
	return slices.DeleteFunc(slices.Clone(o.Settings), func(s status.Setting) bool { return s.Problem == "" })
}

// fact is a setting with its value for people.
type fact struct {
	Title, Help, Value string
	Before             string // the value in the configuration if a person changed it
}

// fact describes a setting that can be changed on the page of the settings.
func (o overview) fact(place, name, value string) fact {
	f := fact{Title: about[name].title, Help: about[name].help, Value: value}
	for _, s := range o.Settings {
		if s.Name == place+name && s.Changed() {
			f.Before = s.Configuration
		}
	}
	return f
}

// Shared are the settings for each variant that has none of its own.
func (o overview) Shared() []fact {
	limit := o.fact("limits.", "soft_max_vms", "none")
	limit.Title += " for each variant"
	if o.SoftMaxVMs == 0 {
		return []fact{limit}
	}
	limit.Value = strconv.Itoa(o.SoftMaxVMs)
	return []fact{limit, o.fact("limits.", "soft_max_wait", brief(o.SoftMaxWait))}
}

// Facts are the settings of a profile.
func (o overview) Facts(p status.Profile) []fact {
	place, wait := "profiles."+p.Name+".", "no"
	if p.Forever() {
		wait = "as long as it takes"
	} else if p.WaitForSlot > 0 {
		wait = "up to " + brief(p.WaitForSlot)
	}
	facts := []fact{
		o.fact(place, "idle_timeout", brief(p.IdleTimeout)),
		o.fact(place, "wait_for_slot", wait),
		{Title: "Oldest VM for new jobs", Help: "A VM of this age gets no new job, and goes after its last one.", Value: brief(p.MaxAge)},
	}
	if p.OneJob {
		facts = append(facts, fact{Title: "Jobs for each VM", Help: "Every job gets a new VM, which goes after it. So no job waits for a slot, and there is no soft limit.", Value: "one"})
	}
	return facts
}

// Short leaves out the owner of a repository if all have the same.
func (o overview) Short(repository string) string {
	owner, name, _ := strings.Cut(repository, "/")
	for _, q := range o.Queues {
		if other, _, _ := strings.Cut(q.Repository, "/"); other != owner {
			return repository
		}
	}
	return name
}

// Day counts the jobs of all queues that ended.
func (o overview) Day() status.Count { return status.CountJobs(o.Ended) }

// Priced tells whether the price of any VM is known: of the last 24 hours, or of one that may come. Without one the page has no costs.
func (o overview) Priced() bool { return priced(o.Fleet) }

func priced(f status.Fleet) bool {
	if f.Costs.Sum().Hours > 0 {
		return true
	}
	for _, p := range f.Profiles { // else the costs would come only after a start, and move the rest of the page
		for _, v := range p.Variants {
			if slices.ContainsFunc(v.Candidates, func(c status.Candidate) bool { return c.Price > 0 }) {
				return true
			}
		}
	}
	return false
}

// CloudCosts has a line for each cloud of the fleet, also for one that had no VM, in the order of the table.
func (o overview) CloudCosts() []status.CloudCost {
	all := slices.Clone(o.Costs.Clouds)
	for _, c := range o.Clouds {
		if !slices.ContainsFunc(all, func(one status.CloudCost) bool { return one.Cloud == c.Name }) {
			all = append(all, status.CloudCost{Cloud: c.Name})
		}
	}
	return sortCosts(o, all, func(c status.CloudCost) status.CloudCost { return c })
}

// CostGap says why the costs are too low, or the unused part too high, or nothing.
func (o overview) CostGap() string {
	var all []string
	if sum := o.Costs.Sum(); sum.Unpriced >= 0.05 {
		all = append(all, fmt.Sprintf("Without %.1f VM hours whose price is not known.", sum.Unpriced))
	}
	if o.HoursProblem != "" {
		all = append(all, o.HoursProblem)
	}
	if o.EndedGap() != "" {
		all = append(all, "Not all jobs are known yet, and the slots of the others count as unused.")
	}
	return strings.Join(all, " ")
}

// OutsideGap says why the costs outside the fleet are too low, or nothing.
func (o overview) OutsideGap() string {
	switch e := o.Elsewhere; {
	case !o.OutsidePriced():
		return ""
	case e.Problem != "":
		return "News from outside the fleet are missing, because " + e.Problem + "."
	case e.Unread > 0:
		return fmt.Sprintf("Outside the fleet, %d workflow runs are still to be read.", e.Unread)
	}
	return ""
}

// placeCost is what the jobs of 24 hours at a place outside the fleet cost, those that run included.
type placeCost struct {
	Name     string
	USD      float64
	Unpriced int     // jobs without a price; they are not in USD
	Free     int     // jobs that cost nothing
	Included int     // jobs on free minutes; they are not in USD either
	Saved    float64 // what those would have cost
}

// PlaceCosts has a line for each configured place and for GitHub's own runners, also without a job, and for others only if they had one. They are in the
// order of the table.
func (o overview) PlaceCosts() []placeCost {
	var all []placeCost
	for _, name := range o.Elsewhere.Places {
		all = append(all, placeCost{Name: name})
	}
	add := func(place string, usd, saved float64, free, included bool) {
		i := slices.IndexFunc(all, func(p placeCost) bool { return p.Name == place })
		if i < 0 {
			i, all = len(all), append(all, placeCost{Name: place})
		}
		all[i].USD += usd
		all[i].Saved += saved
		switch {
		case included:
			all[i].Included++
		case free:
			all[i].Free++
		case usd <= 0:
			all[i].Unpriced++
		}
	}
	for _, j := range o.Elsewhere.Current {
		if !j.Started.IsZero() {
			add(j.Place, j.Cost, j.Saved, j.Free, j.Included)
		}
	}
	for _, j := range o.Elsewhere.Ended {
		if j.Ran > 0 || j.Cost > 0 {
			add(j.Place, j.Cost, j.Saved, j.Free, j.Included)
		}
	}
	return sortCosts(o, all, func(p placeCost) status.CloudCost { return status.CloudCost{Cloud: p.Name, USD: p.USD} })
}

// AllCosts are those of the fleet and of all places outside it.
func (o overview) AllCosts() float64 {
	usd := o.Costs.Sum().USD
	for _, p := range o.PlaceCosts() {
		usd += p.USD
	}
	return usd
}

// AllSaved is what all jobs on free minutes would have cost.
func (o overview) AllSaved() (usd float64) {
	for _, p := range o.PlaceCosts() {
		usd += p.Saved
	}
	return usd
}

// EndedChart is as high as the table of the costs beside it, within limits.
func (o overview) EndedChart() chart {
	rows := 0
	if o.Priced() || o.OutsidePriced() {
		if rows = len(o.CloudCosts()); rows > 1 {
			rows++ // their sum
		}
		if o.OutsidePriced() {
			rows += len(o.PlaceCosts()) + 1
		}
	}
	const row = 34
	return endedChart(o.Fleet).higher(float64(min(max(0, (rows+1)*row-152), 170)))
}

// Outer are the jobs outside the fleet, or nil if nobody looks or wants to see them.
func (o overview) Outer() *status.Elsewhere {
	if !o.Period.Everywhere {
		return nil
	}
	return o.Elsewhere
}

// Jobless are the workflow runs that have no job yet. It is not known where their jobs will run, so among those of the fleet are all of its
// repositories. A run is not here any more once one of its jobs is known, which the fleet may hear first.
func (o overview) Jobless() []status.Run {
	if o.Elsewhere == nil {
		return nil
	}
	known := map[string]bool{}
	for _, j := range slices.Concat(o.Current, o.Elsewhere.Current) {
		known[runOf(j.URL)] = true
	}
	return slices.DeleteFunc(slices.Clone(o.Elsewhere.Jobless), func(r status.Run) bool {
		return known[r.URL] || !o.Period.Everywhere && slices.Contains(o.Elsewhere.Watched, r.Repository)
	})
}

// AllEnded is how many jobs that ended can be in a list.
func (o overview) AllEnded() (n int) {
	ended := o.Ended
	if e := o.Outer(); e != nil {
		ended = slices.Concat(ended, e.Ended)
	}
	for _, j := range ended {
		if o.fits(j.Repository) {
			n++
		}
	}
	return n
}

// public tells whether everybody can see a repository. The fleet serves only private ones and says so if that has changed. Of others it is known
// once their workflow runs were read.
func (o overview) public(repository string) (is, known bool) {
	if o.Elsewhere != nil {
		if is, known = o.Elsewhere.Public[repository]; known {
			return is, true
		}
	}
	for _, q := range o.Queues {
		if q.Repository == repository {
			return q.Paused, true
		}
	}
	return false, false
}

// fits tells whether the jobs of a repository are wanted in the lists. One of which nobody knows if it is public is only among all.
func (o overview) fits(repository string) bool {
	if o.Period.Repos == "" {
		return true
	}
	public, known := o.public(repository)
	return known && public == (o.Period.Repos == onlyPublic)
}

// outside is what a repository did outside the fleet in 24 hours.
type outside struct {
	Running, Ended, Failed int
	Cost                   float64
}

// Watches tells whether the configuration wants repositories that cannot use the fleet, also before they are known.
func (o overview) Watches() bool { return o.Elsewhere != nil && o.Elsewhere.Watched != nil }

// Watched counts for all repositories that cannot use the fleet together, so that the table keeps its size.
func (o overview) Watched() *outside {
	return o.outside(func(repository string) bool {
		return !slices.ContainsFunc(o.Queues, func(q status.Queue) bool { return q.Repository == repository })
	})
}

// FleetColumns is how many columns of the table of repositories are about the fleet.
func (o overview) FleetColumns() int {
	n := 8
	if o.Day().Others() > 0 {
		n++
	}
	if o.Priced() {
		n += 2
	}
	return n
}

func (o overview) outside(of func(repository string) bool) *outside {
	n := &outside{}
	for _, j := range o.Elsewhere.Current {
		if of(j.Repository) && !j.Started.IsZero() {
			n.Running++
			n.Cost += j.Cost
		}
	}
	for _, j := range o.Elsewhere.Ended {
		if of(j.Repository) {
			n.Ended++
			n.Cost += j.Cost
			if j.Result == "failed" {
				n.Failed++
			}
		}
	}
	return n
}

// OutsidePriced tells whether anything outside the fleet has a known cost.
func (o overview) OutsidePriced() bool {
	return o.Elsewhere != nil && (o.Elsewhere.Priced || slices.ContainsFunc(o.Elsewhere.Ended, func(j status.Job) bool { return j.Cost+j.Saved > 0 }))
}

// The states of jobs that have no result yet.
const (
	jobWaits  = "waiting"
	jobStarts = "starting" // probably, see status.Current
	jobRuns   = "running"
	noJobs    = "no jobs yet" // no job, but a workflow run that has none
)

// lineOf is the class that colours the line of a job. Those that succeeded are the most, so they have none and the others stand out.
func lineOf(result string) string {
	return map[string]string{jobWaits: "line-waits", noJobs: "line-waits", jobStarts: "line-runs", jobRuns: "line-runs", "failed": "line-failed", "canceled": "dim"}[result]
}

// jobRows are lines of the list of jobs.
type jobRows struct {
	overview
	Rows []status.Job // Ended is since when they wait or run, if they have not ended
	More string       // what is missing
	Used bool         // show what they used

	flows flows
}

// AllJobs lists the jobs that wait, run or have ended, in this order, and of each the newest first.
func (o overview) AllJobs() jobRows { return o.jobs(math.MaxInt, math.MaxInt, math.MaxInt) }

// LastJobs is the same without the older ones.
func (o overview) LastJobs() jobRows { return o.jobs(listed, waiting, running) }

func (o overview) jobs(most, mostWaiting, mostRunning int) jobRows {
	rows := jobRows{overview: o, flows: o.flows()}
	n, unknown := map[string]int{}, 0
	for _, q := range o.Queues {
		if o.fits(q.Repository) {
			unknown += q.AllWaiting()
		}
	}
	current, ended := o.Current, o.Ended
	e := o.Outer()
	if e != nil {
		current, ended = slices.Concat(current, e.Current), slices.Concat(ended, e.Ended)
		slices.SortStableFunc(current, func(a, b status.Current) int {
			if a.Started.IsZero() != b.Started.IsZero() {
				return map[bool]int{true: -1, false: 1}[a.Started.IsZero()]
			}
			return cmp.Or(b.Started.Compare(a.Started), b.Queued.Compare(a.Queued))
		})
		slices.SortStableFunc(ended, func(a, b status.Job) int { return b.Ended.Compare(a.Ended) })
	}
	late, unsure := o.Jobless(), 0
	if o.Period.Repos != "" {
		unwanted := func(repository string) bool {
			if _, known := o.public(repository); !known {
				unsure++
			}
			return !o.fits(repository)
		}
		current = slices.DeleteFunc(slices.Clone(current), func(j status.Current) bool { return unwanted(j.Repository) })
		ended = slices.DeleteFunc(slices.Clone(ended), func(j status.Job) bool { return unwanted(j.Repository) })
		late = slices.DeleteFunc(late, func(r status.Run) bool { return unwanted(r.Repository) })
	}
	for _, r := range late[:min(len(late), mostWaiting)] {
		rows.Rows = append(rows.Rows, status.Job{Name: r.Workflow, Workflow: r.Workflow, Repository: r.Repository, URL: r.URL, Trigger: r.Trigger, Result: noJobs, Ended: r.Since})
	}
	for _, j := range current {
		one := status.Job{
			Name: j.Name, Workflow: j.Workflow, Repository: j.Repository, Profile: j.Profile, Runner: j.Runner, Cloud: j.Cloud, URL: j.URL, Cost: j.Cost, Free: j.Free, Included: j.Included, Saved: j.Saved, Place: j.Place, Machine: j.Machine, Trigger: j.Trigger,
			Result: jobRuns, Ended: j.Started, Waited: j.Waited,
		}
		one.Ran = max(1, o.Now.Sub(j.Started))
		limit := mostRunning
		if j.Started.IsZero() {
			one.Result, one.Ended, one.Waited, one.Ran, limit = jobWaits, j.Queued, max(1, o.Now.Sub(j.Queued)), 0, mostWaiting
		}
		n[one.Result]++
		if j.Place == "" && one.Result == jobWaits {
			unknown--
		}
		show := n[one.Result] <= limit
		if j.Starting {
			one.Result = jobStarts
		}
		if show {
			rows.Rows = append(rows.Rows, one)
		}
	}
	rows.Used = anyUsage(ended) // of all, so that the columns stay while the last few jobs change
	rows.Rows = append(rows.Rows, ended[:min(len(ended), max(0, most-len(rows.Rows)))]...)
	var more []string
	for _, m := range []struct {
		n    int
		text string
	}{
		{len(late) - mostWaiting, "%d workflow runs without jobs"}, {n[jobWaits] - mostWaiting, "%d that wait"}, {unknown, "%d that wait and whose names GitHub has not said yet"},
		{n[jobRuns] - mostRunning, "%d that run"}, {unsure, "%d of repositories of which it is not known yet whether they are public"},
	} {
		if m.n > 0 {
			more = append(more, fmt.Sprintf(m.text, m.n))
		}
	}
	if e != nil && e.Unread > 0 {
		more = append(more, fmt.Sprintf("jobs outside the fleet of %d workflow runs that are still to be read", e.Unread))
	}
	if e != nil && e.Problem != "" {
		more = append(more, "news from outside the fleet, because "+e.Problem)
	}
	rows.More = strings.Join(more, ", ")
	return rows
}

// EndedGap says which jobs that ended in the last 24 hours are missing.
func (o overview) EndedGap() string {
	if o.EndedProblem == "" || o.Now.Sub(o.EndedFrom) >= status.Remembered {
		return ""
	}
	return fmt.Sprintf("Complete only since %s. %s.", o.EndedFrom.UTC().Format("Mon 15:04 UTC"), o.EndedProblem)
}

type vm struct{ status.VM }

// Wasted is the part of the cost of the VM so far for slots without a job, or nothing if that is not known. Before its first job that
// would always be all of it.
func (v vm) Wasted() string {
	if v.Unused == nil || v.Cost <= 0 || *v.Unused/v.Cost >= 0.995 {
		return ""
	}
	return fmt.Sprintf(", %.0f %% unused", 100**v.Unused/v.Cost)
}

// Oldest returns the VMs in an order in which they keep their places while others come.
func (o overview) Oldest() []vm {
	var all []vm
	for _, v := range o.VMs {
		all = append(all, vm{v})
	}
	slices.SortStableFunc(all, func(a, b vm) int { return a.Created.Compare(b.Created) })
	return all
}

// profileVMs is the VMs of a profile.
type profileVMs struct {
	Profile string // empty if there is only one, so it needs no name
	VMs     []vm
}

// ByProfile returns the VMs of each profile that has some, in the order of the configuration. One that is not in there any more comes last.
func (o overview) ByProfile() []profileVMs {
	of := map[string][]vm{}
	for _, v := range o.Oldest() {
		of[v.Profile] = append(of[v.Profile], v)
	}
	var names []string
	for _, p := range o.Profiles {
		names = append(names, p.Name)
	}
	for _, name := range slices.Sorted(maps.Keys(of)) {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == 1 {
		return []profileVMs{{VMs: of[names[0]]}}
	}
	var all []profileVMs
	for _, name := range names {
		if len(of[name]) > 0 {
			all = append(all, profileVMs{name, of[name]})
		}
	}
	return all
}

// Busy is how many jobs run on them.
func (p profileVMs) Busy() (n int) {
	for _, v := range p.VMs {
		n += v.Busy()
	}
	return n
}

// Free is how many slots can take a job now, also those where a runner waits for one.
func (p profileVMs) Free() (n int) {
	for _, v := range p.VMs {
		if v.State == status.Ready && v.Drained == "" {
			n += max(0, v.Slots-v.Busy())
		}
	}
	return n
}

// Mood is the state of the VM together with whether it has a job.
func (v vm) Mood() string {
	switch {
	case v.State != status.Ready:
		return v.State
	case v.Drained != "":
		return "finishing"
	case v.Busy() > 0:
		return "working"
	default:
		return "idle"
	}
}

// Places tells for each slot whether it has a job, those that have one first.
func (v vm) Places() []bool {
	places := make([]bool, max(v.Slots, v.Busy()))
	for i := range v.Busy() {
		places[i] = true
	}
	return places
}

// Idle tells whether nothing runs there and it is known since when.
func (v vm) Idle() bool {
	return v.State == status.Ready && len(v.Runners) == 0 && !v.IdleSince.IsZero()
}

// entry is a line of the log with its most important details apart.
type entry struct {
	Now time.Time
	status.Line
	VM, Repository, Reason string
	Rest                   []status.Detail
}

func entries(lines []status.Line, now time.Time) []entry {
	var all []entry
	for _, l := range lines {
		e := entry{Now: now, Line: l}
		for _, d := range l.Details {
			switch d.Key {
			case "vm":
				e.VM = d.Value
			case "repository":
				e.Repository = d.Value
			case "reason":
				e.Reason = d.Value
			default:
				e.Rest = append(e.Rest, d)
			}
		}
		all = append(all, e)
	}
	return all
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request) {
	f := s.fleet()
	o := overview{
		Fleet: f, Log: entries(s.log.Last(status.Kept), f.Now), CanSwitch: s.Switch != nil, CanSet: s.Set != nil, SignedIn: s.signedIn(r), HasPast: s.Past != nil, Uses: s.uses(f.Now), Prometheus: s.Prometheus, Period: periodOf(r),
	}
	o.Workflows = o.workflows()
	if len(o.Log) > shown {
		for _, e := range o.Log[shown:] {
			if e.Level != "INFO" && len(o.Trouble) < trouble {
				o.Trouble = append(o.Trouble, e)
			}
		}
		o.Log = o.Log[:shown]
	}
	s.show(w, http.StatusOK, "page.html", o)
}

// decisions shows all lines of the log that are kept.
func (s *Server) decisions(w http.ResponseWriter, r *http.Request) {
	f := s.fleet()
	s.show(w, http.StatusOK, "log.html", overview{Fleet: f, Log: entries(s.log.Last(status.Kept), f.Now), Period: periodOf(r)})
}

// show writes a whole page or an error, never half a page.
func (s *Server) show(w http.ResponseWriter, code int, name string, data any) {
	var b bytes.Buffer
	if err := s.page.ExecuteTemplate(&b, name, data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(b.Bytes())
}
