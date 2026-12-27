package web

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

const priceDays = int(status.PricesFor / (24 * time.Hour))

// priceDay returns the first of the days in UTC that the small charts of the prices show. The last one is today.
func priceDay(now time.Time) time.Time {
	y, m, d := now.UTC().Date()
	return time.Date(y, m, d+1-priceDays, 0, 0, 0, 0, time.UTC)
}

// PriceDays are the names of these days.
func (o overview) PriceDays() string {
	first := priceDay(o.Now)
	all := make([]string, priceDays)
	for i := range all {
		all[i] = first.AddDate(0, 0, i).Format("Mon 2 Jan")
	}
	return strings.Join(all, "|")
}

// pricePast is what a kind of Spot VM cost at the end of each day, and today what it costs now. 0: not known.
type pricePast []float64

// pastOf returns nil if nothing is known, or if the price is not from the cloud.
func (o overview) pastOf(c status.Candidate) pricePast {
	line := o.Prices[c.Machine].Changes
	if c.PriceFrom.IsZero() || len(line) == 0 {
		return nil
	}
	first, all := priceDay(o.Now), make(pricePast, priceDays)
	for i := range all {
		for _, change := range line {
			if change.At.Before(first.AddDate(0, 0, i+1)) {
				all[i] = change.USD + c.PriceExtra
			}
		}
	}
	return all
}

// since is the first day with a price.
func (p pricePast) since() int {
	for i, usd := range p {
		if usd > 0 {
			return i
		}
	}
	return 0
}

// Values are for the script, which shows them beside the pointer.
func (p pricePast) Values() string {
	all := make([]string, len(p))
	for i, usd := range p {
		if usd > 0 {
			all[i] = fmt.Sprintf("%.4f", usd)
		}
	}
	return strings.Join(all, "|")
}

// Path is the line, 100 wide and 20 high. Its scale has at least a fifth of the price, so that a change of nearly nothing does not look large.
func (p pricePast) Path() string {
	lowest, highest := math.Inf(1), 0.0
	for _, usd := range p[p.since():] {
		lowest, highest = min(lowest, usd), max(highest, usd)
	}
	middle := (lowest + highest) / 2
	scale := max(highest-lowest, middle/5)
	x := func(i int) float64 { return math.Round(1000*float64(i)/float64(len(p))) / 10 }
	var path strings.Builder
	last := math.NaN()
	for i := p.since(); i < len(p); i++ {
		if y := math.Round(10*(10-16*(p[i]-middle)/scale)) / 10; math.IsNaN(last) {
			fmt.Fprintf(&path, "M%g %g", x(i), y)
			last = y
		} else if y != last {
			fmt.Fprintf(&path, "H%gV%g", x(i), y)
			last = y
		}
	}
	fmt.Fprintf(&path, "H100")
	return path.String()
}

// Change is that of the price since the first day, or nothing if only today is known.
func (p pricePast) Change() string {
	first := p.since()
	if first == len(p)-1 {
		return ""
	}
	switch change := math.Round(100 * (p[len(p)-1]/p[first] - 1)); {
	case change > 0:
		return fmt.Sprintf("+%.0f %%", change)
	case change < 0:
		return fmt.Sprintf("−%.0f %%", -change)
	}
	return "0 %"
}
