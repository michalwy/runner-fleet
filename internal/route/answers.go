package route

import (
	"context"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

const (
	// againAfter is when the answers of the controller before this one are read once more, because it saves the last ones when it ends.
	againAfter = time.Minute
	recallTime = 30 * time.Second
	recallEach = 10 * time.Second // after a failure
)

// told says where each job was sent, from the labels that Choose returned.
func told(kinds map[string][]Way, asks []Ask, labels map[string]any) (all []status.Sent) {
	for _, a := range asks {
		list, ok := labels[a.Name].([]string)
		if !ok {
			one, _ := labels[a.Name].(string)
			list = []string{one}
		}
		for _, w := range kinds[a.Kind] {
			n := 0
			for _, l := range list {
				if l == w.Label {
					n++
				}
			}
			if n > 0 {
				all = append(all, status.Sent{Name: a.Name, Kind: a.Kind, Place: w.Name, Fleet: w.Fleet, Label: w.Label, Jobs: n})
			}
		}
	}
	return all
}

// Answers returns what was told in the last status.AnswersFor, the oldest first.
func (r *Router) Answers() []status.Answer {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.answers)
}

// remember adds answers that are not known yet, and forgets old ones. The lock must be held.
func (r *Router) remember(now time.Time, answers ...status.Answer) {
	type key struct {
		url string
		at  int64
	}
	known := map[key]bool{}
	for _, a := range r.answers {
		known[key{a.URL, a.At.UnixMicro()}] = true
	}
	for _, a := range answers {
		if !known[key{a.URL, a.At.UnixMicro()}] {
			r.answers = append(r.answers, a)
		}
	}
	r.answers = slices.DeleteFunc(r.answers, func(a status.Answer) bool { return now.Sub(a.At) >= status.AnswersFor })
	slices.SortStableFunc(r.answers, func(a, b status.Answer) int { return a.At.Compare(b.At) })
}

// recall reads what the controller before this one has told, once this one works.
func (r *Router) recall(ctx context.Context) {
	for !r.State().Active {
		if !pause(ctx, look) {
			return
		}
	}
	for rest, fails := 2, false; rest > 0; {
		now := time.Now()
		call, stop := context.WithTimeout(ctx, recallTime)
		answers, err := r.Recall(call, now.Add(-status.AnswersFor))
		stop()
		next := againAfter
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if !fails {
				r.Log.Warn("the history does not say what workflows were told before this start; the list of jobs lacks their flow", "error", err)
			}
			fails, next = true, recallEach
		} else {
			r.mu.Lock()
			r.remember(now, answers...)
			r.mu.Unlock()
			rest--
		}
		if rest > 0 && !pause(ctx, next) {
			return
		}
	}
}
