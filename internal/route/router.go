package route

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/michalwy/runner-fleet/internal/config"
	"github.com/michalwy/runner-fleet/internal/elsewhere"
	"github.com/michalwy/runner-fleet/internal/github"
	"github.com/michalwy/runner-fleet/internal/status"
)

const (
	// waiting is how many runners of a repository wait for questions at once. Each has one question, and the next runner takes a second.
	waiting = 2
	// look is how often it is tried again whether anything can be done.
	look         = 5 * time.Second
	privateEvery = 15 * time.Minute
	versionEvery = 6 * time.Hour
	longestPause = time.Minute
	callTime     = time.Minute

	// young is how long a job that was sent away is believed, although nobody has seen its workflow run yet.
	young = 3 * time.Minute
	// unseen is the same if nobody looks at the jobs elsewhere.
	unseen = 15 * time.Minute
	// old is when it is given up in any case.
	old = 6 * time.Hour

	// starting is how long it is normal that the use of the places is not known. It usually takes 2 minutes.
	starting = 5 * time.Minute
	// tooOld is how long ago the jobs elsewhere may have been read so that the limits can be checked.
	tooOld = 30 * time.Minute
	// The minutes of a month come from the history up to a time, and after it from the jobs of the last 24 hours, which are known without it.
	countEvery = time.Hour
	overlap    = 12 * time.Hour
	kept       = 20 * time.Hour
)

var errPublic = errors.New("public repository; runner-fleet serves private ones only")

// Source is a repository at GitHub.
type Source interface {
	IsPrivate(ctx context.Context) (bool, error)
	RunnerVersion(ctx context.Context) (string, error)
	Answer(ctx context.Context, name, label, version string, taken func(), reply func(github.Question) github.Reply) error
}

// Repository is one whose workflows may ask.
type Repository struct {
	Name string
	Open func(context.Context) (Source, error)
}

// Router answers the questions of workflows. Its fields must not change after the start.
type Router struct {
	Fleet        string
	Web          string // the address of GitHub's pages
	Label        string
	Kinds        map[string][]Way
	Limits       map[Place]Limit
	Places       []config.Place // elsewhere, for their prices
	Repositories []Repository
	State        func() status.Fleet                                                     // with the jobs elsewhere
	Minutes      func(ctx context.Context, from, to time.Time) ([]status.Minutes, error) // nil: no limit needs them
	Recall       func(ctx context.Context, since time.Time) ([]status.Answer, error)     // what was told before this start; nil: nobody remembers it
	Log          *slog.Logger

	mu     sync.Mutex
	began  time.Time
	booked map[booking]*booked
	month  counted
	sent   map[Place]int
	failed int
	// answers are what workflows were told lately, the oldest first.
	answers []status.Answer
}

// booking are the jobs of a workflow run that were sent to a place and whose minutes count the same there.
type booking struct {
	url string
	Place
	count float64
}

type booked struct {
	jobs   int // sent
	before int // that had been there earlier, from another attempt
	at     time.Time
}

// counted are the minutes of a month that the history knows.
type counted struct {
	from, to time.Time
	minutes  map[string]float64 // by place
}

// New takes the settings from the configuration.
func New(c *config.Config) *Router {
	r := &Router{Fleet: c.Fleet, Label: c.Route.Label, Kinds: map[string][]Way{}, Limits: map[Place]Limit{}}
	place := func(t config.Target) Place {
		if t.Profile != "" {
			return Place{t.Profile, true}
		}
		return Place{t.Place, false}
	}
	for _, l := range c.Route.Limits {
		r.Limits[place(l.Target)] = Limit{Minutes: float64(l.MaxMinutes), Jobs: l.MaxJobs}
	}
	if c.Elsewhere != nil {
		r.Places = c.Elsewhere.Places
	}
	for name, ways := range c.Route.Kinds {
		for _, w := range ways {
			way := Way{place(w.Target), w.Label(), w.Step, 1}
			if !way.Fleet {
				way.Count = elsewhere.CountsAs(r.Places, way.Name, way.Label)
			}
			r.Kinds[name] = append(r.Kinds[name], way)
		}
	}
	return r
}

// Run answers until the context ends.
func (r *Router) Run(ctx context.Context) {
	r.mu.Lock()
	r.began = time.Now()
	r.mu.Unlock()
	var all sync.WaitGroup
	defer all.Wait()
	if r.Minutes != nil {
		all.Go(func() { r.ask(ctx) })
	}
	if r.Recall != nil {
		all.Go(func() { r.recall(ctx) })
	}
	for _, repo := range r.Repositories {
		all.Go(func() { r.serve(ctx, repo) })
	}
}

// pause tells whether the time has passed before the context ended.
func pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// serve keeps runners of a repository waiting for questions.
func (r *Router) serve(ctx context.Context, repo Repository) {
	log := r.Log.With("repository", repo.Name)
	var runners sync.WaitGroup
	defer runners.Wait()
	for !r.State().Active { // until then another controller answers
		if !pause(ctx, look) {
			return
		}
	}
	var mu sync.Mutex
	fails, last := 0, time.Time{}
	failed := func(err error) (rest time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(last) >= 10*longestPause { // it worked meanwhile
			fails = 0
		}
		last = time.Now()
		if fails++; fails == 1 {
			log.Error("no runner waits for questions where jobs should run; it is tried again", "error", err)
		}
		return min(time.Second<<min(fails-1, 6), longestPause)
	}
	places := make(chan struct{}, waiting)
	var source Source
	var public bool
	var version string
	var asked, read time.Time
	prepare := func() error {
		ctx, stop := context.WithTimeout(ctx, callTime)
		defer stop()
		if source == nil {
			s, err := repo.Open(ctx)
			if err != nil {
				return err
			}
			source = s
		}
		if time.Since(asked) >= privateEvery {
			is, err := source.IsPrivate(ctx)
			if err != nil {
				return err
			}
			asked, public = time.Now(), !is
		}
		if public {
			return errPublic
		}
		if time.Since(read) >= versionEvery {
			v, err := source.RunnerVersion(ctx)
			if err != nil {
				return err
			}
			version, read = v, time.Now()
		}
		return nil
	}
	for {
		select {
		case <-ctx.Done():
			return
		case places <- struct{}{}:
		}
		if err := prepare(); err != nil {
			<-places
			if ctx.Err() != nil || !pause(ctx, failed(err)) {
				return
			}
			continue
		}
		source, version, free := source, version, sync.OnceFunc(func() { <-places })
		runners.Go(func() {
			defer free()
			err := source.Answer(ctx, r.Fleet+"-route-"+random(), r.Label, version, free, func(q github.Question) github.Reply { return r.reply(repo.Name, q) })
			if err != nil && ctx.Err() == nil {
				pause(ctx, failed(err))
			}
		})
	}
}

func random() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b) // it never fails
	return hex.EncodeToString(b)
}

// reply answers a question.
func (r *Router) reply(repository string, q github.Question) github.Reply {
	log := r.Log.With("repository", repository, "run", q.Run)
	labels, sent, err := r.choose(repository, q)
	if err != nil {
		log.Warn("a workflow asked where its jobs should run in a way that has no answer", "reason", err.Error())
		return github.Reply{Failed: true, Note: err.Error()}
	}
	text, _ := json.Marshal(labels) // text and lists of text
	var where []string
	for _, p := range slices.SortedFunc(maps.Keys(sent), func(a, b Place) int { return strings.Compare(a.Name, b.Name) }) {
		where = append(where, fmt.Sprintf("%s: %d", p.Name, sent[p]))
	}
	note := "Jobs sent to " + strings.Join(where, ", ")
	log.Info("told a workflow where its jobs run", "jobs", string(text))
	return github.Reply{Outputs: map[string]string{"runs-on": string(text)}, Note: note}
}

func (r *Router) choose(repository string, q github.Question) (map[string]any, map[Place]int, error) {
	text, _ := q.Inputs["jobs"].(string)
	asks, err := Parse(text)
	f := r.State()
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.failed++
		return nil, nil, err
	}
	now := time.Now()
	labels, ways, err := Choose(r.Kinds, r.Limits, r.use(f, repository, now), asks)
	if err != nil {
		r.failed++
		return nil, nil, err
	}
	if r.booked == nil {
		r.booked, r.sent = map[booking]*booked{}, map[Place]int{}
	}
	sent, bookings := map[Place]int{}, map[booking]int{}
	url := fmt.Sprintf("%s/%s/actions/runs/%d", r.Web, repository, q.Run)
	for w, n := range ways {
		sent[w.Place] += n
		r.sent[w.Place] += n
		bookings[booking{url, w.Place, w.Count}] += n
	}
	seen := r.seen(f)
	for b, n := range bookings {
		if had := r.booked[b]; had != nil {
			n += had.open(seen[b])
		}
		r.booked[b] = &booked{jobs: n, before: seen[b], at: now}
	}
	if q.Run != 0 {
		r.remember(now, status.Answer{URL: url, At: now.UTC().Truncate(time.Microsecond), Jobs: told(r.Kinds, asks, labels)}) // as exact as the history
	}
	return labels, sent, nil
}

// open returns how many of the jobs nobody has seen yet. They may still wait for other jobs of their workflow.
func (b *booked) open(seen int) int { return max(0, b.jobs-max(0, seen-b.before)) }

// seen counts the jobs of the last 24 hours as they were booked.
func (r *Router) seen(f status.Fleet) map[booking]int {
	n := map[booking]int{}
	there := func(url, place, machine string) {
		n[booking{url, Place{place, false}, elsewhere.CountsAs(r.Places, place, machine)}]++
	}
	for _, j := range f.Current {
		n[booking{j.URL, Place{j.Profile, true}, 1}]++
	}
	for _, j := range f.Ended {
		n[booking{j.URL, Place{j.Profile, true}, 1}]++
	}
	if e := f.Elsewhere; e != nil {
		for _, j := range e.Current {
			there(j.URL, j.Place, j.Machine)
		}
		for _, j := range e.Ended {
			there(j.URL, j.Place, j.Machine)
		}
	}
	return n
}

// use returns how much each place with a limit has. The repository is the one that asks, or empty. The lock must be held.
func (r *Router) use(f status.Fleet, repository string, now time.Time) map[Place]Use {
	all := map[Place]Use{}
	for p, limit := range r.Limits {
		if p.Fleet {
			all[p] = inFleet(f, p.Name)
		} else {
			all[p] = r.useOf(f.Elsewhere, p.Name, limit, repository, now)
		}
	}
	seen := r.seen(f)
	for b, sent := range r.booked {
		age := now.Sub(sent.at)
		n := sent.open(seen[b])
		gone := age >= old || f.Elsewhere == nil && age >= unseen || f.Elsewhere != nil && age >= young && !f.Elsewhere.Open[b.url]
		if gone || n == 0 && age >= young {
			delete(r.booked, b)
			continue
		}
		if u, limited := all[b.Place]; limited {
			u.Jobs += n
			if !b.Fleet {
				u.Minutes += float64(n*Assumed) * b.count
			}
			all[b.Place] = u
		}
	}
	return all
}

func inFleet(f status.Fleet, profile string) (u Use) {
	for _, q := range f.Queues {
		if q.Profile == profile {
			u.Jobs += q.AllWaiting() + q.Running
		}
	}
	return u
}

func (r *Router) useOf(e *status.Elsewhere, place string, limit Limit, repository string, now time.Time) (u Use) {
	if e == nil {
		return Use{Unknown: "nobody looks at the jobs there"}
	}
	for _, one := range r.Repositories {
		if (repository == "" || repository == one.Name) && now.Sub(e.Read[one.Name]) > tooOld {
			u.Unknown = "the jobs of " + one.Name + " were not read lately"
		}
	}
	for _, j := range e.Current {
		if j.Place != place {
			continue
		}
		u.Jobs++
		ran := time.Duration(0)
		if !j.Started.IsZero() {
			ran = now.Sub(j.Started)
		}
		u.Minutes += max(Assumed, math.Ceil(ran.Minutes())) * r.count(place, j.Machine, j.Free)
	}
	if limit.Minutes == 0 {
		return u
	}
	month := monthOf(now)
	from := month // since when the jobs that are known without the history count
	switch {
	case r.month.from.Equal(month) && now.Sub(r.month.to) < kept:
		u.Minutes += r.month.minutes[place]
		from = r.month.to
	case now.Sub(month) >= kept:
		u.Unknown = "the history does not say how many minutes this month had"
	}
	for _, j := range e.Ended {
		if j.Place == place && !j.Ended.Before(from) {
			u.Minutes += math.Ceil(j.Ran.Minutes()) * r.count(place, j.Machine, j.Free)
		}
	}
	return u
}

// monthOf returns the beginning of a month. The free minutes of the places begin anew in UTC.
func monthOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// count is how many minutes a place counts for one of a job. If it costs nothing by its price, it still counts. But GitHub does not count its standard
// runners in public repositories.
func (r *Router) count(place, machine string, free bool) float64 {
	if free {
		if usd, known := elsewhere.Price(r.Places, place, machine); !known || usd != 0 {
			return 0
		}
	}
	return elsewhere.CountsAs(r.Places, place, machine)
}

// ask asks the history again and again.
func (r *Router) ask(ctx context.Context) {
	fails := false
	for {
		now := time.Now()
		from, to := monthOf(now), now.Add(-overlap)
		next := countEvery
		if to.After(from) {
			call, stop := context.WithTimeout(ctx, callTime)
			lines, err := r.Minutes(call, from, to)
			stop()
			switch {
			case ctx.Err() != nil:
				return
			case err != nil:
				next = time.Minute
				if !fails {
					r.Log.Warn("the history does not say how many minutes this month had", "error", err)
				}
			default:
				minutes := map[string]float64{}
				for _, l := range lines {
					minutes[l.Place] += l.Minutes * r.count(l.Place, l.Machine, l.Free)
				}
				r.mu.Lock()
				r.month = counted{from, to, minutes}
				r.mu.Unlock()
			}
			fails = err != nil
		}
		if !pause(ctx, next) {
			return
		}
	}
}

// Status returns what is known about the places. It needs the state of the fleet with the jobs elsewhere.
func (r *Router) Status(f status.Fleet) *status.Route {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := &status.Route{Label: r.Label, Failed: r.failed, Answers: slices.Clone(r.answers), Starting: time.Since(r.began) < starting}
	use := r.use(f, "", time.Now())
	places := map[Place]float64{} // the least that a job counts there
	weighted := map[Place]bool{}
	for _, ways := range r.Kinds {
		for _, w := range ways {
			if least, known := places[w.Place]; !known || w.Count < least {
				places[w.Place] = w.Count
			}
		}
	}
	for _, p := range r.Places {
		weighted[Place{p.Name, false}] = len(p.CountsAs) > 0
	}
	for _, p := range slices.SortedFunc(maps.Keys(places), func(a, b Place) int {
		return strings.Compare(fmt.Sprint(a.Fleet, a.Name), fmt.Sprint(b.Fleet, b.Name))
	}) {
		limit, u := r.Limits[p], use[p]
		s.Places = append(s.Places, status.RoutePlace{
			Name: p.Name, Fleet: p.Fleet, Sent: r.sent[p], Limited: limit != Limit{}, Jobs: u.Jobs, MaxJobs: limit.Jobs, Minutes: u.Minutes, MaxMinutes: limit.Minutes, Unknown: u.Unknown,
			Weighted: weighted[p], Full: limit.full(u, places[p]),
		})
	}
	for _, repo := range r.Repositories {
		s.Repositories = append(s.Repositories, repo.Name)
	}
	for _, name := range slices.Sorted(maps.Keys(r.Kinds)) {
		kind := status.RouteKind{Name: name}
		for _, w := range r.Kinds[name] {
			kind.Ways = append(kind.Ways, status.RouteWay{Name: w.Name, Fleet: w.Fleet, Label: w.Label, Step: w.Step + 1, CountsAs: w.Count, Full: r.Limits[w.Place].full(use[w.Place], w.Count)})
		}
		kind.Now = next(r.Kinds[name], r.Limits, use)
		kind.GoesTo = kind.Ways[kind.Now].Name
		s.Kinds = append(s.Kinds, kind)
	}
	return s
}
