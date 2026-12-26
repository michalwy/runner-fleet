package controller

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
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
	usd float64
	at  time.Time
}

// priceOf returns what a VM costs in an hour, with everything, and when its cloud said that. The time is zero if it is from the
// configuration. The price is 0 if nobody knows it. The lock must be held.
func (c *Controller) priceOf(m Candidate) (float64, time.Time) {
	if p, ok := c.prices[cloud.Kind{Type: m.Type, Zone: m.Zone}]; ok && m.Spot {
		return p.usd + m.Extra, p.at
	}
	if m.Price == 0 {
		return 0, time.Time{}
	}
	return m.Price + m.Extra, time.Time{}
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
	for wait := pricesSoon; ; {
		call, cancel := context.WithTimeout(ctx, callTime)
		found, err := from.SpotPrices(call, kinds)
		cancel()
		if ctx.Err() != nil {
			return
		}
		c.learnPrices(in, found, err)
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

func (c *Controller) learnPrices(in string, found map[cloud.Kind]float64, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for k, usd := range found {
		c.prices[k] = price{usd, now}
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
