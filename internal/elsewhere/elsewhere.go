// Package elsewhere looks at the jobs of the repositories that do not run in the fleet. They are shown, and counted for
// the limits of the places that jobs are sent to. The calls to GitHub that the fleet needs come first.
package elsewhere

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/michalwy/runner-fleet/internal/config"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/status"
)

const (
	every = time.Minute
	// again is how often all runs of a day are listed, and not only the newest: an older one may have been repeated.
	again = 15 * time.Minute
	// reserve is what the fleet needs of the calls that GitHub allows in an hour.
	reserve = 2000
	// few is the same if another App asks, whose calls the fleet does not need.
	few = 100
	// longest is how long a run can go on so that all its jobs of the last 24 hours are found.
	longest = 6 * time.Hour
	// margin is for news that GitHub shows late.
	margin = 2 * time.Minute
	// patience is how long GitHub may take to make the jobs of a run. Usually it is a second.
	patience = 2 * time.Minute
	// early is how many of the runs from before the start are read in one round. Those that go on must not wait for them.
	early   = 100
	refused = 10 * time.Minute // how long nobody asks after GitHub refused
	// rarely is how often a repository is looked at that cannot use the fleet and in which nothing has run for a day.
	rarely   = 5 * time.Minute
	callTime = time.Minute
	// shortTime is for what is only nice to know.
	shortTime = 10 * time.Second
	maxPages  = 20
	maxTries  = 5
)

// Other is the place of a job that no other place wants.
const Other = "Other"

// Route is the place of a job that asks where others should run, if the fleet does not answer in its repository.
const Route = "Route"

// Repository is one to look at.
type Repository struct {
	Name     string
	Profiles []string // the labels of the fleet
	Open     func(context.Context) (*github.Reader, error)
}

// Past is what an earlier controller has read.
type Past struct {
	Jobs []status.Job
	Read map[string]time.Time // as in status.Elsewhere
}

// Watcher reads the jobs. Its fields must not change after the start.
type Watcher struct {
	Fleet        string
	Web          string // the address of GitHub's pages
	Config       config.Elsewhere
	Repositories []Repository                        // those of the fleet
	Accounts     []Account                           // with those of Config.Repositories
	Fleets       []Account                           // with the repositories of the fleet, as its own App sees them
	Asks         string                              // the label of the jobs that ask where others should run, or nothing
	Own          bool                                // the calls are not those of the fleet, because another App asks
	Leads        func() bool                         // only one controller asks
	Recall       func(context.Context) (Past, error) // nil: nobody remembers anything
	// Minutes are those of the history, for the places with free minutes. Nil: nobody knows how many were used.
	Minutes func(ctx context.Context, from, to time.Time) ([]status.Minutes, error)
	Log     *slog.Logger

	month *Month
	repos []*repo
	past  Past
	found map[string]*found // by account
	calls float64           // that are left
	since time.Time
	pause time.Time
	fails map[string]bool // by repository, and "" for the past

	mu     sync.Mutex
	result status.Elsewhere
}

type repo struct {
	Repository
	public  *bool // nil: not known yet
	watched bool  // it cannot use the fleet
	asked   time.Time
	reader  *github.Reader
	runs    map[int64]*run
	ended   map[int64]status.Job // with the cost by the price list, also of those on free minutes
	listed  time.Time            // all of a day
	read    time.Time
	calls   status.Calls
}

type run struct {
	github.Run
	done    int // the attempt whose end is known
	tries   int
	watched bool // it went on when it was seen
	looked  time.Time
	trigger status.Trigger // with a number that GitHub said earlier and does not say any more
	current []status.Current
	jobless bool // the current attempt had no job when it was looked at
}

// late tells whether GitHub should have made its jobs long ago. One that waits for another run or for a permission has another status.
func (r *run) late(now time.Time) bool {
	return r.jobless && r.Status == "queued" && now.Sub(r.since()) >= patience
}

// since is when the current attempt began.
func (r *run) since() time.Time {
	if r.Began.IsZero() {
		return r.Created
	}
	return r.Began
}

// unread tells whether its last attempt ended and its jobs are not all known.
func (r *run) unread() bool { return r.Done() && r.done < r.Attempt }

// Run looks until the context ends.
func (w *Watcher) Run(ctx context.Context) {
	w.fails, w.found = map[string]bool{}, map[string]*found{}
	for _, r := range w.Repositories {
		w.repos = append(w.repos, newRepo(r))
	}
	if w.Minutes != nil && slices.ContainsFunc(w.Config.Places, func(p config.Place) bool { return p.FreeMinutes.Counted() }) {
		w.month = &Month{Places: w.Config.Places, Minutes: w.Minutes, Log: w.Log}
		var asks sync.WaitGroup
		asks.Go(func() { w.month.Run(ctx) })
		defer asks.Wait()
	}
	w.calls, w.since = float64(w.Config.MaxCallsPerHour), time.Now()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for recalled := false; ; {
		if w.Leads() {
			if !recalled {
				w.recall(ctx)
				recalled = true
			}
			w.round(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func newRepo(r Repository) *repo {
	return &repo{Repository: r, runs: map[int64]*run{}, ended: map[int64]status.Job{}, calls: status.Calls{Repository: r.Name}}
}

// Status returns what is known.
func (w *Watcher) Status() *status.Elsewhere {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.result
	s.Priced = slices.ContainsFunc(w.Config.Places, func(p config.Place) bool {
		return slices.ContainsFunc(slices.Collect(maps.Values(p.Prices)), func(usd float64) bool { return usd > 0 })
	})
	s.Places = nil
	for _, p := range w.Config.Places {
		s.Places = append(s.Places, p.Name)
	}
	if !slices.Contains(s.Places, config.GitHubPlace) {
		s.Places = append(s.Places, config.GitHubPlace)
	}
	s.Current, s.Ended, s.Read = append([]status.Current{}, s.Current...), slices.Clone(s.Ended), maps.Clone(s.Read)
	s.Jobless = slices.Clone(s.Jobless)
	s.Calls, s.Watched, s.Public, s.Open = slices.Clone(s.Calls), slices.Clone(s.Watched), maps.Clone(s.Public), maps.Clone(s.Open)
	s.Left = slices.DeleteFunc(slices.Clone(s.Left), func(l status.Left) bool { return !time.Now().Before(l.Until) })
	for i, c := range s.Calls {
		if !time.Now().Before(c.Until) { // GitHub has begun to count anew
			s.Calls[i].Left, s.Calls[i].Until = 0, time.Time{}
		}
	}
	return &s
}

// recall saves the calls for what an earlier controller has read. Without an answer everything is read again.
func (w *Watcher) recall(ctx context.Context) {
	if w.Recall == nil {
		return
	}
	call, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()
	past, err := w.Recall(call)
	for i := range past.Jobs {
		j := &past.Jobs[i]
		j.Cost, j.Saved = j.Cost+j.Saved, 0
		w.again(j)
	}
	if err != nil {
		if ctx.Err() == nil {
			w.Log.Warn("the earlier jobs outside the fleet are read from GitHub again", "error", err)
		}
		return
	}
	w.past = past
	for _, r := range w.repos {
		r.recall(past)
	}
}

func (r *repo) recall(past Past) {
	r.read = past.Read[r.Name]
	for _, j := range past.Jobs {
		if j.Repository == r.Name {
			r.ended[j.ID] = j
		}
	}
}

func (w *Watcher) round(ctx context.Context) {
	now := time.Now()
	most := float64(w.Config.MaxCallsPerHour)
	w.calls, w.since = min(most, w.calls+most*now.Sub(w.since).Hours()), now
	problem := w.find(ctx, now)
	var todo []*job
	var listed []*repo
	for _, r := range w.repos {
		if r.watched && len(r.runs) == 0 && now.Sub(r.asked) < rarely {
			continue
		}
		if stop := w.stopped(now); stop != "" {
			problem = stop
			break
		}
		if err := w.list(ctx, r, now); err != nil {
			problem = w.failed(ctx, r, now, err)
			continue
		}
		r.asked = now
		listed = append(listed, r)
		for _, run := range r.runs {
			if run.unread() || !run.Done() {
				todo = append(todo, &job{r, run})
			}
		}
	}
	// First those that went on, because they are what somebody looks at now. Of these the one that waits longest, and of the others the newest.
	slices.SortFunc(todo, func(a, b *job) int {
		if a.run.watched != b.run.watched {
			return map[bool]int{true: -1, false: 1}[a.run.watched]
		}
		return cmp.Or(a.run.looked.Compare(b.run.looked), b.run.Created.Compare(a.run.Created), cmp.Compare(b.run.ID, a.run.ID))
	})
	old := 0
	broken := map[*repo]bool{}
	for _, j := range todo {
		if broken[j.repo] {
			continue
		}
		if !j.run.watched {
			if old++; old > early || w.calls < most/2 {
				break
			}
		}
		if stop := w.stopped(now); stop != "" {
			problem = stop
			break
		}
		if err := w.look(ctx, j.repo, j.run, now); err != nil {
			problem, broken[j.repo] = w.failed(ctx, j.repo, now, err), true
		}
	}
	if ctx.Err() != nil {
		return
	}
	for _, r := range listed {
		if !broken[r] && w.fails[r.Name] {
			w.fails[r.Name] = false
			w.Log.Info("the jobs outside the fleet can be read again", "repository", r.Name)
		}
		if !broken[r] && !slices.ContainsFunc(slices.Collect(maps.Values(r.runs)), (*run).unread) {
			r.read = now.Add(-margin)
		}
	}
	w.publish(now, problem, w.ask(ctx))
}

type job struct {
	repo *repo
	run  *run
}

// stopped says why nothing may be asked now.
func (w *Watcher) stopped(now time.Time) string {
	if now.Before(w.pause) {
		return "GitHub refused to answer"
	}
	if w.calls < 1 {
		return "all calls of elsewhere.max_calls_per_hour are used"
	}
	keep, why := reserve, "the fleet needs the calls that GitHub still allows"
	if w.Own {
		keep, why = few, "GitHub allows only few more calls in this hour"
	}
	for _, r := range w.repos {
		if r.reader == nil {
			continue
		}
		if left, until := r.reader.Left(); now.Before(until) && left < keep {
			return why
		}
	}
	return ""
}

func (w *Watcher) failed(ctx context.Context, r *repo, now time.Time, err error) string {
	if ctx.Err() == nil && !w.fails[r.Name] {
		w.fails[r.Name] = true
		w.Log.Warn("the jobs outside the fleet cannot be read; everything else goes on", "repository", r.Name, "error", err)
	}
	if github.Limited(err) {
		w.pause = now.Add(refused)
	}
	return "GitHub did not answer for " + r.Name
}

// count takes the calls from those that are left.
func (w *Watcher) count(r *repo) {
	counted, same := r.reader.Spent()
	w.calls -= float64(counted)
	r.calls.Changed += counted
	r.calls.Same += same
	r.calls.Left, r.calls.Until = r.reader.Left()
}

// list finds the runs that began, went on or ended.
func (w *Watcher) list(ctx context.Context, r *repo, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()
	if r.reader == nil {
		reader, err := r.Open(ctx)
		if err != nil {
			return err
		}
		r.reader = reader
	}
	defer w.count(r)
	from := now.Add(-status.Remembered - longest)
	all := now.Sub(r.listed) >= again
	seen := map[int64]bool{}
	for page := 1; page <= maxPages; page++ {
		runs, err := r.reader.Runs(ctx, page)
		if err != nil {
			return err
		}
		if len(runs) > 0 && runs[0].Repository.Private != nil {
			r.settle(!*runs[0].Repository.Private)
		}
		news := false
		for _, one := range runs {
			seen[one.ID] = true
			if r.runs[one.ID] == nil {
				if one.Done() && one.Created.Before(from) {
					continue
				}
				news = true
			}
			r.learn(one)
		}
		if len(runs) < github.RunsPage || runs[len(runs)-1].Created.Before(from) || !news && !all {
			break
		}
	}
	for id, known := range r.runs {
		switch {
		case !known.Done() && !seen[id]:
			one, err := r.reader.Run(ctx, id)
			if err != nil && !errors.Is(err, github.ErrGone) {
				return err
			}
			if err != nil {
				delete(r.runs, id)
				continue
			}
			r.learn(one)
		case known.Done() && known.Created.Before(from) && !known.unread():
			delete(r.runs, id)
		}
	}
	if all {
		r.listed = now
	}
	byURL := map[string]*run{}
	for id, known := range r.runs {
		byURL[w.url(r, id)] = known
	}
	for id, j := range r.ended {
		if known := byURL[j.URL]; j.Trigger.Event == "" && known != nil { // an earlier version did not save it
			j.Trigger = known.trigger
			r.ended[id] = j
		}
	}
	return nil
}

// url is the address of a run.
func (w *Watcher) url(r *repo, run int64) string {
	return fmt.Sprintf("%s/%s/actions/runs/%d", w.Web, r.Name, run)
}

// settle learns whether everybody can see the repository now. Only for jobs of which nobody knew it then, it counts afterwards.
func (r *repo) settle(public bool) {
	r.public = &public
	for id, j := range r.ended {
		if j.Unsure {
			if j.Unsure, j.Free = false, public && standard(j.Place, j.Machine); j.Free {
				j.Cost = 0
			}
			r.ended[id] = j
		}
	}
}

var standardRunner = regexp.MustCompile("(?i)" + status.StandardRunners)

// standard tells whether it is one of GitHub's runners that are free in a public repository.
func standard(place, machine string) bool {
	return place == config.GitHubPlace && standardRunner.MatchString(machine)
}

func (r *repo) learn(one github.Run) {
	known := r.runs[one.ID]
	if known == nil {
		known = &run{}
		r.runs[one.ID] = known
		if one.Done() && one.Updated.Before(r.read) {
			known.done = one.Attempt
		}
	}
	if known.Attempt != one.Attempt {
		known.tries = 0
	}
	known.Run, known.trigger = one, one.Trigger().Or(known.trigger)
	known.watched = known.watched || !one.Done()
}

// look reads the jobs of a run.
func (w *Watcher) look(ctx context.Context, r *repo, run *run, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()
	defer w.count(r)
	jobs, err := r.reader.Jobs(ctx, run.ID)
	if errors.Is(err, github.ErrGone) {
		delete(r.runs, run.ID)
		return nil
	}
	if err != nil {
		return err
	}
	run.looked, run.current = now, nil
	run.jobless = !slices.ContainsFunc(jobs, func(j github.AnyJob) bool { return j.Attempt == run.Attempt })
	open := false
	// A job that was not repeated is there for each attempt, and only the first one is it.
	slices.SortFunc(jobs, func(a, b github.AnyJob) int {
		return cmp.Or(cmp.Compare(a.Attempt, b.Attempt), cmp.Compare(a.ID, b.ID))
	})
	type had struct {
		runner string
		since  time.Time
	}
	known := map[had]bool{}
	for _, j := range jobs {
		open = open || j.Status != "completed" && j.Attempt == run.Attempt
		if w.inFleet(r, j) {
			continue
		}
		place, machine := w.place(j)
		price, priced := Price(w.Config.Places, place, machine)
		gratis := priced && price == 0
		free := gratis || r.public != nil && *r.public && standard(place, machine) && (j.Group == "" || j.Hosted())
		if before, ok := r.ended[j.ID]; ok && !before.Unsure { // the repository was as it was then
			free = before.Free
		}
		cost := func(ran time.Duration) float64 {
			if free {
				return 0
			}
			return charged(price, ran)
		}
		url, trigger := w.url(r, run.ID), run.trigger
		switch j.Status {
		case "queued":
			run.current = append(run.current, status.Current{Name: j.Name, Workflow: j.Workflow, Repository: r.Name, URL: url, Trigger: trigger, Queued: j.Created, Place: place, Machine: machine})
		case "in_progress":
			run.current = append(run.current, status.Current{
				Name: j.Name, Workflow: j.Workflow, Repository: r.Name, URL: url, Trigger: trigger, Queued: j.Created, Started: j.Started, Waited: j.Waited(), Runner: j.Runner, Place: place, Machine: machine,
				Cost: cost(now.Sub(j.Started)), Free: free,
			})
		case "completed":
			if j.Runner == "" || known[had{j.Runner, j.Started}] { // without a runner it never ran
				continue
			}
			known[had{j.Runner, j.Started}] = true
			r.ended[j.ID] = status.Job{
				ID: j.ID, Name: j.Name, Workflow: j.Workflow, Repository: r.Name, Runner: j.Runner, URL: url, Trigger: trigger.Or(r.ended[j.ID].Trigger), Result: github.Result(j.Conclusion), Ended: j.Completed,
				Waited: j.Waited(), Ran: j.Ran(), Place: place, Machine: machine, Cost: cost(j.Ran()), Free: free, Unsure: r.public == nil && !gratis,
				Included: r.ended[j.ID].Included && !free,
			}
		}
	}
	if run.Done() {
		run.current = nil
		if run.tries++; !open || run.tries >= maxTries {
			run.done, run.watched = run.Attempt, false
		}
	}
	return nil
}

func (w *Watcher) publish(now time.Time, problem string, left []status.Left) {
	s := status.Elsewhere{Problem: problem, Left: left, Read: map[string]time.Time{}, Public: map[string]bool{}, Open: map[string]bool{}}
	if len(w.Accounts) > 0 {
		s.Watched = []string{}
	}
	for _, r := range w.repos {
		for _, run := range r.runs {
			s.Current = append(s.Current, run.current...)
		}
	}
	slices.SortFunc(s.Current, func(a, b status.Current) int {
		if a.Started.IsZero() != b.Started.IsZero() {
			return map[bool]int{true: -1, false: 1}[a.Started.IsZero()]
		}
		return cmp.Or(b.Started.Compare(a.Started), b.Queued.Compare(a.Queued), cmp.Compare(a.Name, b.Name))
	})
	w.include(now, s.Current)
	for _, r := range w.repos {
		if r.watched {
			s.Watched = append(s.Watched, r.Name)
		}
		s.Calls = append(s.Calls, r.calls)
		if r.public != nil {
			s.Public[r.Name] = *r.public
		}
		if !r.read.IsZero() {
			s.Read[r.Name] = r.read
		}
		for id, run := range r.runs {
			if !run.Done() || run.unread() {
				s.Open[w.url(r, id)] = true
			}
			if run.late(now) {
				s.Jobless = append(s.Jobless, status.Run{Workflow: run.Name, Repository: r.Name, URL: w.url(r, id), Trigger: run.trigger, Since: run.since()})
			}
			if run.unread() {
				s.Unread++
			}
		}
		for id, j := range r.ended {
			if now.Sub(j.Ended) >= status.Remembered {
				delete(r.ended, id)
				continue
			}
			if j.Included {
				j.Cost, j.Saved = 0, j.Cost
			}
			s.Ended = append(s.Ended, j)
		}
	}
	slices.SortFunc(s.Ended, func(a, b status.Job) int { return cmp.Or(b.Ended.Compare(a.Ended), cmp.Compare(a.ID, b.ID)) })
	slices.SortFunc(s.Jobless, func(a, b status.Run) int { return cmp.Or(b.Since.Compare(a.Since), cmp.Compare(a.URL, b.URL)) })
	w.mu.Lock()
	defer w.mu.Unlock()
	w.result = s
}

var runnerName = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}$`)

func (w *Watcher) inFleet(r *repo, j github.AnyJob) bool {
	rest, ok := strings.CutPrefix(j.Runner, w.Fleet+"-")
	return ok && runnerName.MatchString(rest) || slices.ContainsFunc(j.Labels, func(l string) bool {
		return slices.ContainsFunc(r.Profiles, func(p string) bool { return strings.EqualFold(p, l) })
	})
}

// place returns where a job runs and the label that says so.
func (w *Watcher) place(j github.AnyJob) (name, machine string) {
	runner := j.Runner
	if j.Hosted() {
		runner = "" // GitHub chose the name
	}
	if name, machine = find(WithRoute(w.Config.Places, w.Asks), j.Labels, runner); name != "" {
		return name, machine
	}
	l := match(config.Hosted, j.Labels)
	if j.Hosted() || l != "" && !slices.Contains(j.Labels, "self-hosted") {
		return config.GitHubPlace, cmp.Or(l, first(j.Labels))
	}
	return Other, first(j.Labels)
}

// find returns the first configured place that fits, and the label.
func find(places []config.Place, labels []string, runner string) (name, machine string) {
	for _, p := range places {
		if l := match(p.Labels, labels); l != "" {
			return p.Name, l
		}
		if runner != "" && match(p.Runners, []string{runner}) != "" {
			return p.Name, first(labels)
		}
	}
	return "", ""
}

// WithRoute adds the place of the jobs with a label that ask where others should run. The configured places come first.
func WithRoute(places []config.Place, label string) []config.Place {
	if label == "" {
		return places
	}
	return append(slices.Clone(places), config.Place{Name: Route, Labels: []string{label}})
}

// Find returns the configured place of a job that had none when it ended, or nothing. Only one of its labels is still known.
func Find(places []config.Place, machine, runner string) string {
	name, _ := find(places, []string{machine}, runner)
	return name
}

// again looks for the place of a job that an earlier configuration did not know.
func (w *Watcher) again(j *status.Job) {
	if j.Place != Other {
		return
	}
	name := Find(WithRoute(w.Config.Places, w.Asks), j.Machine, j.Runner)
	if name == "" {
		return
	}
	j.Place = name
	if usd, ok := Price(w.Config.Places, name, j.Machine); ok {
		j.Cost, j.Free, j.Unsure = charged(usd, j.Ran), usd == 0, false
	}
}

func first(labels []string) string {
	for _, l := range labels {
		if l != "self-hosted" {
			return l
		}
	}
	return "self-hosted"
}

// match returns the first label that fits one of the patterns.
func match(patterns, labels []string) string {
	for _, l := range labels {
		if slices.ContainsFunc(patterns, func(p string) bool { return fits(p, l) }) {
			return l
		}
	}
	return ""
}

func fits(pattern, label string) bool {
	ok, _ := path.Match(strings.ToLower(pattern), strings.ToLower(label))
	return ok
}

// Price is that of a minute, if there is one.
func Price(places []config.Place, place, machine string) (usd float64, known bool) {
	return exact(places, place, machine, func(p config.Place) map[string]float64 { return p.Prices })
}

// CountsAs is how many minutes a place counts for one of the clock on this machine.
func CountsAs(places []config.Place, place, machine string) float64 {
	if n, known := exact(places, place, machine, func(p config.Place) map[string]float64 { return p.CountsAs }); known {
		return n
	}
	return 1
}

// exact returns what a place says about a machine. The longest pattern is the most exact one.
func exact(places []config.Place, place, machine string, of func(config.Place) map[string]float64) (value float64, known bool) {
	by := ""
	for _, p := range places {
		for pattern, v := range of(p) {
			if p.Name == place && fits(pattern, machine) && cmp.Or(cmp.Compare(len(pattern), len(by)), cmp.Compare(pattern, by)) > 0 {
				value, by = v, pattern
			}
		}
	}
	return value, by != ""
}

// charged is the price of all minutes that began.
func charged(usd float64, ran time.Duration) float64 { return usd * began(ran) }
