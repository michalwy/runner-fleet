package history

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

const (
	saveEvery   = 30 * time.Second
	forgetEvery = time.Hour
	saveTime    = 30 * time.Second
	lastTime    = 5 * time.Second  // when the controller ends
	migrateTime = 10 * time.Minute // a step may have to go through all jobs
)

// Recorder copies what a controller knows into a store. The controller remembers the jobs of a day, and a new one asks GitHub for them. So
// whatever a store missed for less than a day is added later, and the controller does not know that there is a store.
type Recorder struct {
	Store Store
	Fleet func() status.Fleet
	Keep  time.Duration
	Log   *slog.Logger
	// Find knows the places outside the fleet. Those without one were saved as Unknown. Nil: there are none.
	Find    Finder
	Unknown string
	// Answers are what workflow runs were told lately about where their jobs run. Nil: none can ask.
	Answers func() []status.Answer

	saved  map[string]status.Job        // by runner
	others map[int64]status.Job         // those saved that ran elsewhere
	public map[string]bool              // the repositories whose earlier jobs are corrected
	vms    map[string]VM                // that are not saved as they were last
	gone   map[string]bool              // those saved that were taken or refused
	prices map[status.Machine]time.Time // up to which change they are saved
	told   map[string]bool              // the answers that are saved
	fails  bool
	forgot time.Time
	found  bool // the places are in the store
	ready  bool // the store is what this version needs
}

// Run records until the context ends.
func (r *Recorder) Run(ctx context.Context) {
	r.saved, r.others, r.public, r.vms, r.gone = map[string]status.Job{}, map[int64]status.Job{}, map[string]bool{}, map[string]VM{}, map[string]bool{}
	r.prices = map[status.Machine]time.Time{}
	tick := time.NewTicker(saveEvery)
	defer tick.Stop()
	for {
		r.record(ctx)
		select {
		case <-ctx.Done():
			r.last(ctx)
			return
		case <-tick.C:
		}
	}
}

func (r *Recorder) record(ctx context.Context) {
	f := r.Fleet()
	if !f.Active {
		return // another controller may know better
	}
	for _, v := range f.VMs {
		if v.Asked {
			continue // perhaps it never exists
		}
		r.vms[v.Name] = VM{
			Name: v.Name, Profile: v.Profile, Variant: v.Variant, Machine: v.Machine, Slots: v.Slots, Price: v.Price, JobTime: v.JobTime,
			Created: v.Created, Seen: f.Now,
		}
	}
	for name, v := range r.vms {
		if f.Now.Sub(v.Seen) > status.Remembered { // like its jobs
			delete(r.vms, name)
		}
	}
	var jobs []status.Job
	known := map[string]status.Job{}
	for _, j := range f.Ended {
		if before, ok := r.saved[j.Runner]; ok {
			known[j.Runner] = before
		}
		if known[j.Runner] != j {
			jobs = append(jobs, j)
		}
	}
	r.saved = known
	elsewhere, read := r.elsewhere(f)
	public := map[string]bool{}
	if f.Elsewhere != nil {
		for name, is := range f.Elsewhere.Public {
			if !r.public[name] {
				public[name] = is
			}
		}
	}
	var vms []VM
	for _, v := range r.vms {
		vms = append(vms, v)
	}
	taken, refused := r.goneOf(f)
	prices := r.newPrices(f)
	answers := r.newAnswers()
	err := r.migrate(ctx)
	ctx, cancel := context.WithTimeout(ctx, saveTime)
	defer cancel()
	if err == nil {
		err = r.Store.Save(ctx, jobs, vms)
		if err == nil {
			err = r.Store.SaveGone(ctx, taken, refused)
		}
		if err == nil {
			err = r.Store.SavePrices(ctx, prices)
		}
		if err == nil {
			err = r.Store.SaveAnswers(ctx, answers)
		}
		if err == nil {
			err = r.Store.SaveElsewhere(ctx, elsewhere, read, public)
		}
		if err == nil && r.Find != nil && !r.found {
			err = r.Store.Settle(ctx, r.Unknown, r.Find)
			r.found = err == nil
		}
		r.ready = err == nil // it may be another database now, for example an older backup
	}
	if err == nil {
		for _, j := range jobs {
			r.saved[j.Runner] = j
		}
		for _, j := range elsewhere {
			r.others[j.ID] = j
		}
		for name := range taken {
			r.gone[name] = true
		}
		for _, v := range refused {
			r.gone[v.VM] = true
		}
		for name := range public {
			r.public[name] = true
		}
		r.areSaved(answers)
		for m, line := range prices {
			r.prices[m] = line[len(line)-1].At
		}
		clear(r.vms)
		if f.Now.Sub(r.forgot) >= forgetEvery {
			if err = r.Store.Forget(ctx, f.Now.Add(-r.Keep)); err == nil {
				r.forgot = f.Now
			}
		}
	}
	switch {
	case ctx.Err() != nil && err == nil, err != nil && r.fails:
	case err != nil:
		r.fails = true
		r.Log.Error("the history cannot be written; everything else goes on, and what is less than a day old is added later", "error", err)
	case r.fails:
		r.fails = false
		r.Log.Info("the history can be written again")
	}
}

// last saves the answers since the last time. Everything else can be found out again by the next controller.
func (r *Recorder) last(ctx context.Context) {
	answers := r.newAnswers()
	if !r.ready || len(answers) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lastTime)
	defer cancel()
	if err := r.Store.SaveAnswers(ctx, answers); err != nil {
		r.Log.Warn("the last answers to workflows are not in the history; the list of jobs will lack their flow", "error", err)
	}
}

func answerKey(a status.Answer) string { return a.URL + " " + a.At.UTC().Format(time.RFC3339Nano) }

// newAnswers returns those that are not saved.
func (r *Recorder) newAnswers() (answers []status.Answer) {
	if r.Answers == nil {
		return nil
	}
	known := map[string]bool{}
	for _, a := range r.Answers() {
		if k := answerKey(a); r.told[k] {
			known[k] = true
		} else {
			answers = append(answers, a)
		}
	}
	r.told = known
	return answers
}

func (r *Recorder) areSaved(answers []status.Answer) {
	for _, a := range answers {
		r.told[answerKey(a)] = true
	}
}

// goneOf returns which VMs were taken or refused and are not saved so.
func (r *Recorder) goneOf(f status.Fleet) (taken map[string]time.Time, refused []status.Refused) {
	known := map[string]bool{}
	is := func(vm string) bool {
		if r.gone[vm] {
			known[vm] = true
		}
		return r.gone[vm]
	}
	taken = map[string]time.Time{}
	for name, at := range f.Taken {
		if !is(name) {
			taken[name] = at
		}
	}
	for _, v := range f.Refused {
		if !is(v.VM) {
			refused = append(refused, v)
		}
	}
	r.gone = known
	return taken, refused
}

// newPrices returns the changes of prices that are not saved. A cloud that tells its earlier prices needs no store for them.
func (r *Recorder) newPrices(f status.Fleet) map[status.Machine][]status.PriceChange {
	all := map[status.Machine][]status.PriceChange{}
	for m, line := range f.Prices {
		if last := line.Changes[len(line.Changes)-1]; line.Own && last.At.After(r.prices[m]) {
			all[m] = slices.DeleteFunc(slices.Clone(line.Changes), func(c status.PriceChange) bool { return !c.At.After(r.prices[m]) })
		}
	}
	return all
}

// elsewhere returns the jobs outside the fleet that are not saved as they are.
func (r *Recorder) elsewhere(f status.Fleet) (jobs []status.Job, read map[string]time.Time) {
	if f.Elsewhere == nil {
		return nil, nil
	}
	known := map[int64]status.Job{}
	for _, j := range f.Elsewhere.Ended {
		if before, ok := r.others[j.ID]; ok {
			known[j.ID] = before
		}
		if known[j.ID] != j {
			jobs = append(jobs, j)
		}
	}
	r.others = known
	return jobs, f.Elsewhere.Read
}

// migrate has its own time, and only the history waits for it. If it fails, it begins again with the next try.
func (r *Recorder) migrate(ctx context.Context) error {
	if r.ready {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, migrateTime)
	defer cancel()
	err := r.Store.Migrate(ctx)
	r.ready = err == nil
	return err
}
