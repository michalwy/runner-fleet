package controller

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/status"
)

const (
	pricesEvery = time.Hour
	// pricesSoon is when to ask again after the first failure. The pause doubles up to pricesAgain.
	pricesSoon  = 10 * time.Second
	pricesAgain = 5 * time.Minute
	// pricesLate is how long a failure lasts before people are told. Right after the start it is usual: the key for a cloud may come later.
	pricesLate = 3 * time.Minute
)

// priceless is why the prices of a cloud cannot be read.
type priceless struct {
	since time.Time
	err   error
	told  bool // in the log
}

// lasting tells whether it does not end by itself soon.
func (p *priceless) lasting(now time.Time) bool {
	return errors.Is(p.err, cloud.ErrForbidden) || now.Sub(p.since) >= pricesLate
}

// reason says it in a few words. The log has the rest.
func (p *priceless) reason() string {
	if missing, ok := errors.AsType[*cloud.MissingPermission](p.err); ok {
		return "the permission " + missing.Permission + " is missing"
	}
	return "the log says why"
}

// price is what a cloud said last.
type price struct {
	cloud.Price
	read time.Time
}

// priceOf returns what a VM costs in an hour, with everything. The time of the reading is zero if it is from the configuration.
// The price is 0 if nobody knows it. The lock must be held.
func (c *Controller) priceOf(m Candidate) price {
	if p, ok := c.prices[cloud.Kind{Type: m.Type, Zone: m.Zone}]; ok && m.Spot {
		p.USD += m.Extra
		return p
	}
	if m.Price == 0 {
		return price{}
	}
	return price{Price: cloud.Price{USD: m.Price + m.Extra}}
}

// pricedKinds returns the Spot VMs of a cloud whose price matters.
func (c *Controller) pricedKinds(in string) (kinds []cloud.Kind) {
	for _, id := range c.candidates {
		m := c.settings.Profiles[id.Profile][id.Variant].Candidates[id.Index]
		k := cloud.Kind{Type: m.Type, Zone: m.Zone}
		if m.Cloud == in && m.Spot && c.settings.Policy.Profiles[id.Profile].ChooseOf(id.Variant).By != "" && !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	return kinds
}

// watchPrices asks a cloud for its prices again and again. Nothing waits for it: until the first answer, and for what the cloud does not
// say, the configuration counts, and later the last price that is known.
func (c *Controller) watchPrices(ctx context.Context, in string) {
	kinds := c.pricedKinds(in)
	from, ok := c.clouds[in].(cloud.Pricer)
	if !ok || len(kinds) == 0 {
		return
	}
	before, _ := from.(cloud.Historian) // nil once it has told everything
	for wait := pricesSoon; ; {
		call, cancel := context.WithTimeout(ctx, callTime)
		found, err := from.SpotPrices(call, kinds)
		cancel()
		if ctx.Err() != nil {
			return
		}
		c.learnPrices(in, found, err)
		if before != nil && len(found) > 0 && c.learnPast(ctx, in, before, kinds) {
			before = nil
		}
		next := pricesEvery
		if err == nil {
			wait = pricesSoon
		} else if !errors.Is(err, cloud.ErrForbidden) {
			next, wait = wait, min(2*wait, pricesAgain)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(next):
		case <-c.reach[in].back:
			wait = pricesSoon
		}
	}
}

// learnPast asks a cloud once for its earlier prices. They are only for people. It tells whether that is done.
func (c *Controller) learnPast(ctx context.Context, in string, from cloud.Historian, kinds []cloud.Kind) bool {
	ctx, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()
	found, err := from.SpotHistory(ctx, kinds, time.Now().Add(-status.PricesFor))
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, changes := range found {
		line := make([]status.PriceChange, len(changes))
		for i, one := range changes {
			line[i] = status.PriceChange(one)
		}
		c.addPrices(k, time.Now(), line...)
	}
	if err != nil && ctx.Err() == nil {
		c.log.Info("not all earlier prices can be read; the page shows those that are known, and everything else goes on", "cloud", in, "error", err)
	}
	return err == nil
}

// addPrices adds prices to those that are known. The lock must be held.
func (c *Controller) addPrices(k cloud.Kind, now time.Time, more ...status.PriceChange) {
	all := slices.Concat(c.past[k], more)
	slices.SortStableFunc(all, func(a, b status.PriceChange) int { return a.At.Compare(b.At) })
	all = slices.CompactFunc(all, func(a, b status.PriceChange) bool { return a.USD == b.USD })
	from := now.Add(-status.PricesFor)
	for len(all) > 1 && !all[1].At.After(from) {
		all = all[1:]
	}
	c.past[k] = all
}

// priceLines returns the prices of the last 30 days for the status. The lock must be held.
func (c *Controller) priceLines() map[status.Machine]status.PriceLine {
	all := map[status.Machine]status.PriceLine{}
	for in, from := range c.clouds {
		_, tells := from.(cloud.Historian)
		for _, k := range c.pricedKinds(in) {
			if line := c.past[k]; len(line) > 0 {
				all[status.Machine{Cloud: in, Type: k.Type, Zone: k.Zone, Spot: true}] = status.PriceLine{Changes: line, Own: !tells}
			}
		}
	}
	return all
}

func (c *Controller) learnPrices(in string, found map[cloud.Kind]cloud.Price, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for k, p := range found {
		c.prices[k] = price{p, now}
		line := c.past[k]
		if n := len(line); n == 0 || line[n-1].USD != p.USD {
			at := p.Since
			if at.IsZero() || n > 0 && !at.After(line[n-1].At) {
				at = now
			}
			c.addPrices(k, now, status.PriceChange{At: at, USD: p.USD})
		}
	}
	p := c.priceless[in]
	if err == nil {
		if delete(c.priceless, in); p != nil && p.told {
			c.log.Info("the prices can be read again", "cloud", in)
		}
		return
	}
	if p == nil {
		p = &priceless{since: now}
		c.priceless[in] = p
	}
	p.err = err
	if !p.told && p.lasting(now) { // it says the same each time
		p.told = true
		c.log.Warn("not all prices can be read; the last known ones count, then the configuration", "cloud", in, "error", err)
	}
}
