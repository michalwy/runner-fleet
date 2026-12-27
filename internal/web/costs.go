package web

import (
	"cmp"
	"slices"

	"github.com/michalwy/runner-fleet/internal/status"
)

// costOrders are what the table of the costs can be sorted by. A place outside the fleet has only a name and a cost.
var costOrders = map[string]func(a, b status.CloudCost) int{
	"name": func(a, b status.CloudCost) int {
		return byText(cmp.Or(a.Cloud, "not known"), cmp.Or(b.Cloud, "not known"))
	},
	"hours":  func(a, b status.CloudCost) int { return cmp.Compare(a.Hours, b.Hours) },
	"cost":   func(a, b status.CloudCost) int { return cmp.Compare(a.USD, b.USD) },
	"jobs":   func(a, b status.CloudCost) int { return cmp.Compare(a.Jobs, b.Jobs) },
	"empty":  func(a, b status.CloudCost) int { return cmp.Compare(a.Empty, b.Empty) },
	"idle":   func(a, b status.CloudCost) int { return cmp.Compare(a.Idle, b.Idle) },
	"unused": func(a, b status.CloudCost) int { return cmp.Compare(a.Unused(), b.Unused()) },
}

// costOrder returns the column that counts in the table of the costs, and whether the largest value is first.
func (o overview) costOrder() (name string, down bool) {
	name = cmp.Or(o.Period.Costs, "cost")
	return name, falls(name, o.Period.CostsDir)
}

// CostColumns are those of the table of the costs.
func (o overview) CostColumns() []column {
	where := "Cloud"
	if o.OutsidePriced() {
		where = "Where"
	}
	all := []column{
		{Name: "name", Title: where}, {Name: "hours", Title: "VM hours"}, {Name: "cost", Title: "Cost"},
		{Name: "jobs", Title: "Jobs", Help: "The slots that had a job"},
		{Name: "empty", Title: "Empty slots", Help: "Of VMs that had a job in another slot"},
		{Name: "idle", Title: "Idle VMs", Help: "VMs without a job: while they started, waited for a job or were deleted"},
		{Name: "unused", Title: "Unused", Help: "Empty slots and VMs without a job"},
	}
	for i := range all {
		all[i].Table = "costs"
	}
	name, down := o.costOrder()
	return sortable(all, name, down, func(name, dir string) string {
		p := o.Period
		p.Costs, p.CostsDir = name, dir
		return p.Query()
	})
}

// sortCosts puts lines of the table of the costs in its order. The clouds of the fleet and the places outside it are sorted apart, so the sum of the fleet
// stays below its clouds. Of equal ones the most expensive is first, then the configuration decides.
func sortCosts[T any](o overview, all []T, cost func(T) status.CloudCost) []T {
	name, down := o.costOrder()
	slices.SortStableFunc(all, func(a, b T) int {
		x, y := cost(a), cost(b)
		n := costOrders[name](x, y)
		if down {
			n = -n
		}
		return cmp.Or(n, cmp.Compare(y.USD, x.USD))
	})
	return all
}
