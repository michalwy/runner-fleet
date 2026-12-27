package web

import (
	"cmp"
	"slices"

	"github.com/michalwy/runner-fleet/internal/status"
)

// repository is a line of the table of repositories. One with several profiles has several lines.
type repository struct {
	status.Queue
	Outside outside
	First   bool // of this repository, so only it shows what happened outside the fleet
}

// orders are what the table of repositories can be sorted by.
var orders = map[string]func(a, b repository) int{
	"name":              func(a, b repository) int { return byText(a.Repository, b.Repository) },
	"waiting":           func(a, b repository) int { return cmp.Compare(a.AllWaiting(), b.AllWaiting()) },
	"running":           func(a, b repository) int { return cmp.Compare(a.Running, b.Running) },
	"succeeded":         func(a, b repository) int { return cmp.Compare(a.Day.Of("succeeded"), b.Day.Of("succeeded")) },
	"failed":            func(a, b repository) int { return cmp.Compare(a.Day.Of("failed"), b.Day.Of("failed")) },
	"cancelled":         func(a, b repository) int { return cmp.Compare(a.Day.Of("canceled"), b.Day.Of("canceled")) },
	"other":             func(a, b repository) int { return cmp.Compare(a.Day.Others(), b.Day.Others()) },
	"lost":              func(a, b repository) int { return cmp.Compare(a.Day.Lost, b.Day.Lost) },
	"waited":            func(a, b repository) int { return cmp.Compare(a.Day.Waited, b.Day.Waited) },
	"ran":               func(a, b repository) int { return cmp.Compare(a.Day.Ran, b.Day.Ran) },
	"each":              func(a, b repository) int { return cmp.Compare(a.Day.Cost, b.Day.Cost) },
	"cost":              func(a, b repository) int { return cmp.Compare(a.Cost, b.Cost) },
	"elsewhere_running": func(a, b repository) int { return cmp.Compare(a.Outside.Running, b.Outside.Running) },
	"elsewhere_ended":   func(a, b repository) int { return cmp.Compare(a.Outside.Ended, b.Outside.Ended) },
	"elsewhere_failed":  func(a, b repository) int { return cmp.Compare(a.Outside.Failed, b.Outside.Failed) },
	"elsewhere_cost":    func(a, b repository) int { return cmp.Compare(a.Outside.Cost, b.Outside.Cost) },
}

// RepositoryColumns are those of the table of repositories. If nobody has chosen one that is there, the cost for the fleet counts. Without prices it is
// the order of the configuration, and no column says that it is sorted.
func (o overview) RepositoryColumns() []column {
	all := []column{{Name: "name", Title: "Repository"}, {Name: "waiting", Title: "Waiting"}, {Name: "running", Title: "Running"}, {Name: "succeeded", Title: "Succeeded"}, {Name: "failed", Title: "Failed"}, {Name: "cancelled", Title: "Cancelled"}}
	if o.Day().Others() > 0 {
		all = append(all, column{Name: "other", Title: "Other"})
	}
	all = append(all, column{Name: "lost", Title: "Lost"}, column{Name: "waited", Title: "Waited"}, column{Name: "ran", Title: "Ran"})
	if o.Priced() {
		all = append(all, column{Name: "each", Title: "Cost", Help: "Of a job: its part of the VM, for the time that it ran"},
			column{Name: "cost", Title: "Cost", Help: "Of all jobs, those that run included, without unused slots"})
	}
	if o.Elsewhere != nil {
		all = append(all, column{Name: "elsewhere_running", Title: "Running"}, column{Name: "elsewhere_ended", Title: "Ended"}, column{Name: "elsewhere_failed", Title: "Failed"})
		if o.OutsidePriced() {
			all = append(all, column{Name: "elsewhere_cost", Title: "Cost", Help: "The configured price for each minute that began. GitHub's standard runners are free in public repositories"})
		}
	}
	now, dir := o.Period.Sort, o.Period.Dir
	if !slices.ContainsFunc(all, func(c column) bool { return c.Name == now }) {
		now, dir = "cost", ""
	}
	return sortable(all, now, falls(now, dir), func(name, dir string) string {
		p := o.Period
		p.Sort, p.Dir = name, dir
		return p.Query()
	})
}

// RepositoryRows are the lines of the table in its order. The configuration decides between equal ones, so they keep their places.
func (o overview) RepositoryRows() []repository {
	var all []repository
	counted := map[string]outside{}
	for _, q := range o.Queues {
		if _, known := counted[q.Repository]; o.Elsewhere != nil && !known {
			counted[q.Repository] = *o.outside(func(name string) bool { return name == q.Repository })
		}
		all = append(all, repository{Queue: q, Outside: counted[q.Repository]})
	}
	for _, c := range o.RepositoryColumns() {
		if c.Sort.Now {
			slices.SortStableFunc(all, func(a, b repository) int {
				if c.Down {
					a, b = b, a
				}
				return orders[c.Name](a, b)
			})
		}
	}
	seen := map[string]bool{}
	for i := range all {
		all[i].First, seen[all[i].Repository] = !seen[all[i].Repository], true
	}
	return all
}
