package controller

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/status"
)

const (
	day = 24 * time.Hour
	// holdFor is how long after the start no VM is created while the VM hours before it cannot be read. So a controller that ends again
	// and again cannot create VMs each time.
	holdFor = 10 * time.Minute
	// countPause is the longest pause between two attempts to read them.
	countPause = 15 * time.Minute
)

// past is what is known about the VM hours in a cloud before the start of this controller.
type past struct {
	read  bool      // the cloud has told which VMs there were
	since time.Time // the VMs before this are not known
}

// countPast asks a cloud which VMs existed before this controller, until it answers. After a day that does not matter any more.
func (c *Controller) countPast(ctx context.Context, in string) {
	for wait := failPause; ; wait = min(2*wait, countPause) {
		call, cancel := context.WithTimeout(ctx, callTime)
		lives, since, err := c.clouds[in].Lives(call)
		cancel()
		if err == nil {
			c.livedIn(in, maps.Keys(lives))
			c.mu.Lock()
			c.addPast(in, lives, since, time.Now())
			c.mu.Unlock()
			c.tell()
			return
		}
		if ctx.Err() != nil {
			return
		}
		c.log.Error("the VM hours before this start are not known", "cloud", in, "error", err)
		if errors.Is(err, cloud.ErrForbidden) {
			wait = countPause
		}
		if !pause(ctx, wait) || time.Since(c.begunAt) > day {
			return
		}
	}
}

// addPast counts the VMs that this controller has never seen. The lock must be held, and the cloud's list of VMs must be known.
func (c *Controller) addPast(in string, lives map[string]cloud.Life, since, now time.Time) {
	name := regexp.MustCompile("^" + regexp.QuoteMeta(c.settings.Fleet) + "-[0-9a-f]{8}$") // as create makes them
	longest := time.Duration(0)
	for _, p := range c.settings.Policy.Profiles {
		longest = max(longest, p.MaxAge+JobTime)
	}
	known := map[string]bool{}
	for _, s := range c.spans {
		known[s.VM] = true
	}
	var found []policy.Span
	for vm, life := range lives {
		if known[vm] || !name.MatchString(vm) {
			continue
		}
		s := policy.Span{VM: vm, From: life.From, Until: life.Until}
		if s.From.IsZero() {
			s.From = since // what was before counts as unknown
		}
		if s.Until.IsZero() {
			// It is gone, and nobody knows since when. The cloud deletes every VM after its maximum run time.
			s.Until = s.From.Add(longest)
			if s.Until.After(now) {
				s.Until = now
			}
		}
		if s.Until.After(s.From) && now.Sub(s.Until) < day {
			c.spans = append(c.spans, &s)
			found = append(found, s)
		}
	}
	own := &c.reach[in].past
	own.read, own.since = true, since
	c.log.Info("VM hours before this start counted", "cloud", in, "vms", len(found), "hours", fmt.Sprintf("%.1f", policy.Hours(found, now)),
		"complete", c.unknownIn(in, now).IsZero())
}

// unknown returns the time before which VMs may have existed in the last 24 hours that nobody knows, or zero. The lock must be held.
func (c *Controller) unknown(now time.Time) (latest time.Time) {
	for name := range c.reach {
		latest = later(latest, c.unknownIn(name, now))
	}
	return latest
}

// unknownIn is the same for one cloud. One that does not answer may have VMs now.
func (c *Controller) unknownIn(in string, now time.Time) time.Time {
	r := c.reach[in]
	since := r.past.since
	if r.without && r.answered.IsZero() {
		since = now
	}
	if since.After(later(now.Add(-day), c.born())) {
		return since
	}
	return time.Time{}
}

// born returns when the first scale set of the fleet was created, or zero if that is not known. Before it there were no VMs.
func (c *Controller) born() (first time.Time) {
	for _, q := range c.queues {
		if q.set == nil || q.set.Created().IsZero() {
			return time.Time{}
		}
		if at := q.set.Created(); first.IsZero() || at.Before(first) {
			first = at
		}
	}
	return first
}

// holds tells whether no VM may be created yet, because a cloud may still say how many there were. Without the answer of a cloud that the
// others do not wait for, its part of the hours is assumed at once.
func (c *Controller) holds(now time.Time) bool {
	if now.Sub(c.begunAt) >= holdFor {
		return false
	}
	for _, r := range c.reach {
		if !r.past.read && !r.without {
			return true
		}
	}
	return false
}

// assumed returns the VM hours that count for the time of which nothing is known. The lock must be held.
func (c *Controller) assumed(now time.Time) float64 {
	if c.holds(now) {
		return c.settings.Policy.MaxVMHours
	}
	sum := 0.0
	for name := range c.reach {
		if since := c.unknownIn(name, now); !since.IsZero() {
			sum += c.part(name) * policy.Assumed(c.settings.Policy, c.born(), since, now)
		}
	}
	if since := c.unknown(now); !since.IsZero() {
		return min(sum, policy.Assumed(c.settings.Policy, c.born(), since, now))
	}
	return 0
}

// part is how much of the limit a cloud can have used: as much as of the VMs, if it has a limit of its own.
func (c *Controller) part(in string) float64 {
	if most := c.settings.Policy.MaxVMsIn[in]; most > 0 && len(c.clouds) > 1 {
		return min(1, float64(most)/float64(c.settings.Policy.MaxVMs))
	}
	return 1
}

// pastProblem says for people why the VM hours are not complete, or nothing. The lock must be held.
func (c *Controller) pastProblem(now time.Time) string {
	if c.waitsFor != "" {
		return "This controller asks the clouds only when it has taken over."
	}
	if c.holds(now) {
		return "The cloud has not said yet which VMs existed before this controller started. No new VM is created before it does, or before " +
			c.begunAt.Add(holdFor).UTC().Format("15:04 UTC") + "."
	}
	var all []string
	for _, name := range slices.Sorted(maps.Keys(c.reach)) {
		since, r, who := c.unknownIn(name, now), c.reach[name], "The cloud"
		if len(c.reach) > 1 {
			who += " " + name
		}
		at := since.UTC().Format("2 Jan 15:04 UTC")
		switch {
		case since.IsZero():
		case r.without && r.answered.IsZero():
			all = append(all, who+" has not said since the start which VMs it has or had.")
		case !r.past.read:
			all = append(all, who+" does not say which VMs existed before this controller started, "+at+".")
		default:
			all = append(all, who+" does not remember which VMs existed before "+at+".")
		}
	}
	return strings.Join(all, " ")
}

// kind is a variant of a profile.
type kind struct{ profile, variant string }

// rounding is which part of the VM hours without a variant is not worth a word: what others remember is a sample.
const rounding = 0.05

// hoursOf returns the VM hours of each variant in the last 24 hours, and those of which the variant is not known. The cloud's past does not
// name the variant. If somebody else remembers how many VMs of each there were, these hours are divided like that. The lock must be held.
func (c *Controller) hoursOf(now time.Time) (hours map[kind]float64, unknown float64) {
	hours, before := map[kind]float64{}, map[kind]float64{} // before is what of it was before the start
	for _, s := range c.spans {
		k, one := kind{s.Profile, s.Variant}, *s
		if s.Profile == "" {
			unknown += policy.Hours([]policy.Span{one}, now)
			continue
		}
		hours[k] += policy.Hours([]policy.Span{one}, now)
		if one.Until.IsZero() || one.Until.After(c.begunAt) {
			one.Until = c.begunAt
		}
		before[k] += policy.Hours([]policy.Span{one}, now)
	}
	if unknown == 0 {
		return hours, 0
	}
	remembered, sum := map[kind]float64{}, 0.0
	for _, s := range c.shares {
		if !s.Start.Before(now.Add(-day)) && !s.Start.Add(status.Step).After(c.begunAt) {
			remembered[kind{s.Profile, s.Variant}] += s.VMs * status.Step.Hours()
		}
	}
	for k := range remembered {
		remembered[k] = max(0, remembered[k]-before[k])
		sum += remembered[k]
	}
	if sum == 0 {
		return hours, unknown
	}
	part := min(1, unknown/sum) // the cloud knows it better
	for k, more := range remembered {
		hours[k] += more * part
	}
	if rest := unknown - sum*part; rest > rounding*unknown {
		return hours, rest
	}
	return hours, 0
}

// replace forgets what the cloud's past says about a VM that is in its list all the same. The lock must be held.
func (c *Controller) replace(v *vm) {
	c.spans = slices.DeleteFunc(c.spans, func(s *policy.Span) bool { return s.VM == v.Name })
	c.spans = append(c.spans, v.span)
}
