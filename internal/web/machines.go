package web

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
)

const (
	usesEvery = 30 * time.Second // as often as the history is written
	usesWait  = 500 * time.Millisecond
)

// uses is what the history says about the VMs of the last 24 hours, and about the money of this month.
type uses struct {
	of     []history.VMs
	since  time.Time // when the history began to know which VMs were taken or refused
	month  history.VMs
	first  time.Time      // when the first VM of all was created; zero: there is none
	spent  []history.Hour // of the last weeks
	at     time.Time      // when it was read; zero: never
	failed bool           // the last time, so it is older than it should be
}

// uses asks the history again if the last answer is old. The page waits only a moment for it: with a slow database, or none, it shows what was known.
func (s *Server) uses(now time.Time) uses {
	if s.Past == nil {
		return uses{}
	}
	s.mu.Lock()
	if s.asking == nil && time.Since(s.asked) >= usesEvery {
		done := make(chan struct{})
		s.asking, s.asked = done, time.Now()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), reportTime)
			defer cancel()
			of, since, err := s.Past.Machines(ctx, now.Add(-status.Remembered), now)
			var spent history.VMs
			var first time.Time
			if err == nil {
				spent, first, err = s.Past.Spent(ctx, month(now.UTC(), 0), now)
			}
			var hours []history.Hour
			if err == nil {
				hours, err = s.Past.Hourly(ctx, now.Truncate(time.Hour).Add(-forecastFrom), now)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if err == nil {
				s.used = uses{of: of, since: since, month: spent, first: first, spent: hours, at: now}
			} else if !s.used.failed {
				slog.New(s.log).Warn("what became of the VMs of the last 24 hours and the cost of this month cannot be read from the history; everything else goes on", "error", err)
			}
			s.used.failed, s.asking = err != nil, nil
			close(done)
		}()
	}
	asking := s.asking
	s.mu.Unlock()
	if asking != nil {
		select {
		case <-asking:
		case <-time.After(usesWait):
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.used
}

// monthCost is what the VMs of the fleet cost since the month began in UTC, like "This month" of the statistics. It is the sum of the table of the VMs there.
type monthCost struct {
	USD    float64
	Unused float64   // the part of it for slots without a job
	Since  time.Time // zero: the whole month is known
	Gap    string    // why it is too low or old, or nothing
	Known  bool
}

// Month needs a database. Without an answer of this month there is only the reason.
func (o overview) Month() monthCost {
	u, begins := o.Uses, month(o.Now.UTC(), 0)
	if u.at.Before(begins) { // never, or the month before
		if u.failed {
			return monthCost{Gap: "The database does not answer."}
		}
		return monthCost{}
	}
	m := monthCost{USD: u.month.Cost, Unused: u.month.Unused(), Known: true}
	var gaps []string
	if u.first.After(begins) {
		m.Since = u.first.UTC()
	}
	if n := u.month.Unpriced; n > 0 {
		gaps = append(gaps, fmt.Sprintf("Without %d VMs whose price is not known.", n))
	}
	if u.failed {
		gaps = append(gaps, "The database does not answer. This is from "+u.at.UTC().Format("2 Jan, 15:04 UTC")+".")
	}
	m.Gap = strings.Join(gaps, " ")
	return m
}

// profileTable is a profile with what became of its VMs.
type profileTable struct {
	status.Profile
	Groups []variantRows
}

// variantRows are the kinds of machines of a variant.
type variantRows struct {
	variantAt
	Rows []kindRow
	Sum  history.VMs
}

type kindRow struct {
	status.Candidate
	status.Sharing
	Past pricePast // nil: no chart
	Use  history.VMs
	Gone bool // it is not in the configuration any more
}

// order begins with the kind of the next VM. Those that are not used now come last: first those that will be tried again soon.
func (r kindRow) order() int {
	const last = 1 << 20
	switch {
	case r.TooDear:
		return last + 3
	case r.CloudSilent:
		return last + 2
	case !r.AloneUntil.IsZero():
		return last
	case r.CloudFull:
		return last + 1
	}
	return cmp.Or(r.Place, r.Tier)
}

// ProfileTables puts settings and statistics together.
func (o overview) ProfileTables() (all []profileTable) {
	for _, p := range o.Profiles {
		one := profileTable{Profile: p}
		for _, v := range p.Variants {
			group := variantRows{variantAt: variantAt{v, p, o.Now}}
			rest := slices.DeleteFunc(slices.Clone(o.Uses.of), func(u history.VMs) bool { return u.Profile != p.Name || u.Variant != v.Name })
			for _, u := range rest {
				group.Sum.Add(u)
			}
			for _, c := range v.Candidates {
				row := kindRow{Candidate: c, Sharing: v.Of(c)}
				if v.ChooseBy != "" {
					row.Past = o.pastOf(c)
				}
				if i := slices.IndexFunc(rest, func(u history.VMs) bool { return u.Machine == c.Machine }); i >= 0 {
					row.Use = rest[i]
					rest = slices.Delete(rest, i, i+1)
				}
				group.Rows = append(group.Rows, row)
			}
			slices.SortStableFunc(group.Rows, func(a, b kindRow) int { return cmp.Compare(a.order(), b.order()) })
			for _, u := range rest {
				group.Rows = append(group.Rows, kindRow{Candidate: status.Candidate{Machine: u.Machine}, Use: u, Gone: true})
			}
			one.Groups = append(one.Groups, group)
		}
		all = append(all, one)
	}
	return all
}

func (o overview) anyVariant(is func(status.Variant) bool) bool {
	return slices.ContainsFunc(o.Profiles, func(p status.Profile) bool { return slices.ContainsFunc(p.Variants, is) })
}

// ByPrice and ForDocker tell whether the tables of the profiles have these columns. All tables have the same, so they stand below each other.
func (o overview) ByPrice() bool {
	return o.anyVariant(func(v status.Variant) bool { return v.ChooseBy != "" })
}

// ForDocker is about the memory for Docker's data.
func (o overview) ForDocker() bool {
	return o.anyVariant(func(v status.Variant) bool {
		return v.DockerMemory > 0 || slices.ContainsFunc(v.Candidates, func(c status.Candidate) bool { return v.Of(c).DockerMemory > 0 })
	})
}

// SettingColumns is how many columns the settings have.
func (o overview) SettingColumns() int {
	n := 6
	if o.ByPrice() {
		n += 4
	}
	if o.ForDocker() {
		n++
	}
	return n
}

// UsesNote explains the numbers about the last 24 hours. There is always one, so that nothing moves.
func (o overview) UsesNote() string {
	u := o.Uses
	switch {
	case u.at.IsZero() && u.failed:
		return "The database does not answer, so nothing is known about the last 24 hours."
	case u.at.IsZero():
		return "The last 24 hours are being read from the database."
	case u.failed:
		return "The database does not answer. The numbers about the last 24 hours are from " + u.at.UTC().Format("15:04 UTC") + "."
	}
	return countedSince(u.since, o.Now.Add(-status.Remembered))
}

// countedSince says why the numbers of VMs that were taken or refused are too low, or what they are.
func countedSince(since, from time.Time) string {
	const what = "Taken away: the cloud took the VM back. No capacity: a VM was wanted, but the cloud had none."
	switch {
	case since.IsZero():
		return what + " Both are not counted yet."
	case since.After(from):
		return what + " Both are counted since " + since.UTC().Format("2 Jan, 15:04 UTC") + "."
	}
	return what
}

// kinds are what the table of the VMs in the statistics can be sorted by.
var kinds = map[string]func(a, b history.VMs) int{
	"machine": func(a, b history.VMs) int { return cmp.Or(byText(a.Type, b.Type), byText(a.Cloud, b.Cloud)) },
	"kind":    func(a, b history.VMs) int { return byText(kindOf(a), kindOf(b)) },
	"zone":    func(a, b history.VMs) int { return byText(a.Zone, b.Zone) },
	"profile": func(a, b history.VMs) int { return cmp.Or(byText(a.Profile, b.Profile), byText(a.Variant, b.Variant)) },
	"created": func(a, b history.VMs) int { return cmp.Compare(a.Created, b.Created) },
	"taken":   func(a, b history.VMs) int { return cmp.Compare(a.Taken, b.Taken) },
	"refused": func(a, b history.VMs) int { return cmp.Compare(a.Refused, b.Refused) },
	"hours":   func(a, b history.VMs) int { return cmp.Compare(a.Hours, b.Hours) },
	"jobs":    func(a, b history.VMs) int { return cmp.Compare(a.Jobs, b.Jobs) },
	"cost":    func(a, b history.VMs) int { return cmp.Compare(a.Cost, b.Cost) },
	"each":    func(a, b history.VMs) int { return cmp.Compare(a.Each(), b.Each()) },
	"unused":  func(a, b history.VMs) int { return cmp.Compare(a.Unused(), b.Unused()) },
}

func kindOf(v history.VMs) string {
	if v.Spot {
		return "Spot"
	}
	return "on demand"
}

func (p statistics) kindsSorted() (name string, down bool) {
	name = cmp.Or(p.View.VMSort, "cost")
	return name, falls(name, p.View.VMDir)
}

// Kinds are the VMs of the report in the order of the table.
func (p statistics) Kinds() []history.VMs {
	name, down := p.kindsSorted()
	all := slices.Clone(p.VMs)
	slices.SortStableFunc(all, func(a, b history.VMs) int {
		n := kinds[name](a, b)
		if down {
			n = -n
		}
		return cmp.Or(n, cmp.Compare(b.Hours, a.Hours), kinds["profile"](a, b), kinds["machine"](a, b))
	})
	return all
}

// AllKinds is their sum.
func (p statistics) AllKinds() (sum history.VMs) {
	for _, v := range p.VMs {
		sum.Add(v)
	}
	return sum
}

// KindColumns are those of that table.
func (p statistics) KindColumns() []column {
	all := []column{
		{Name: "machine", Title: "Machine"}, {Name: "kind", Title: "Kind"}, {Name: "zone", Title: "Zone"}, {Name: "profile", Title: "Profile"},
		{Name: "created", Title: "Created"}, {Name: "taken", Title: "Taken away"}, {Name: "refused", Title: "No capacity"}, {Name: "hours", Title: "VM time", Help: "In hours"},
		{Name: "jobs", Title: "Jobs"}, {Name: "cost", Title: "Cost", Help: "Estimated, of the VMs"}, {Name: "each", Title: "Per job", Help: "The cost of the VMs divided by their jobs, so with the unused part"},
		{Name: "unused", Title: "Unused", Help: "The part of the cost for empty slots, and for the time before, between and after jobs"},
	}
	for i := range all {
		all[i].Table = "vms"
	}
	now, down := p.kindsSorted()
	return sortable(all, now, down, func(name, dir string) string {
		v := p.View
		v.VMSort, v.VMDir = name, dir
		return v.link()
	})
}

// KindsNote explains that table.
func (p statistics) KindsNote() string {
	note := countedSince(p.GoneSince, p.query.From)
	if n := p.AllKinds().Unpriced; n > 0 {
		note = strings.TrimSpace(note + fmt.Sprintf(" The cost is without %d VMs whose price is not known.", n))
	}
	return note
}
