package google

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
)

// permission is what reading the prices needs. A fleet without it works, but does not know what its VMs cost.
const permission = "compute.advice.capacityHistory"

type price struct {
	Interval struct {
		Start time.Time `json:"startTime"`
	} `json:"interval"`
	List struct {
		Currency string `json:"currencyCode"`
		Units    string `json:"units"` // left out if it is 0
		Nanos    int64  `json:"nanos"`
	} `json:"listPrice"`
}

// usd returns the price in USD.
func (p price) usd() (float64, error) {
	units := int64(0)
	if p.List.Units != "" {
		var err error
		if units, err = strconv.ParseInt(p.List.Units, 10, 64); err != nil {
			return 0, err
		}
	}
	usd := float64(units) + float64(p.List.Nanos)/1e9
	if p.List.Currency != "USD" || usd <= 0 {
		return 0, fmt.Errorf("%g %s is not a price in USD", usd, p.List.Currency)
	}
	return usd, nil
}

// SpotPrices is part of cloud.Pricer. Google has one price for all zones of a region, and says it only in the beta of its API.
func (g *Google) SpotPrices(ctx context.Context, kinds []cloud.Kind) (map[cloud.Kind]cloud.Price, error) {
	return pricesOf(ctx, g, kinds, func(all []price) (cloud.Price, error) {
		last := all[len(all)-1]
		usd, err := last.usd()
		return cloud.Price{USD: usd, Since: last.Interval.Start}, err
	})
}

// SpotHistory is part of cloud.Historian. Google tells a year, whatever is asked for.
func (g *Google) SpotHistory(ctx context.Context, kinds []cloud.Kind, since time.Time) (map[cloud.Kind][]cloud.Change, error) {
	return pricesOf(ctx, g, kinds, func(all []price) (changes []cloud.Change, _ error) {
		for i, p := range all {
			if i+1 < len(all) && !all[i+1].Interval.Start.After(since) {
				continue // the next one holds at that time
			}
			if usd, err := p.usd(); err == nil {
				changes = append(changes, cloud.Change{At: p.Interval.Start, USD: usd})
			}
		}
		return changes, nil
	})
}

// pricesOf asks once for each machine and region, and makes something of the prices so far, the oldest first. There is at least one.
func pricesOf[T any](ctx context.Context, g *Google, kinds []cloud.Kind, of func([]price) (T, error)) (map[cloud.Kind]T, error) {
	type place struct{ machine, region string }
	known, failed := map[place]T{}, map[place]bool{}
	all := map[cloud.Kind]T{}
	var errs []error
	for _, k := range kinds {
		at := place{k.Type, k.Zone[:strings.LastIndex(k.Zone, "-")]}
		if _, ok := known[at]; !ok && !failed[at] {
			prices, err := g.spotPrices(ctx, at.machine, at.region)
			var one T
			if err == nil {
				one, err = of(prices)
			}
			if err != nil {
				failed[at] = true
				errs = append(errs, fmt.Errorf("price of %s in %s: %w", at.machine, at.region, err))
				if errors.Is(err, cloud.ErrForbidden) {
					break // it is the same for all
				}
				continue
			}
			known[at] = one
		}
		if one, ok := known[at]; ok {
			all[k] = one
		}
	}
	return all, errors.Join(errs...)
}

func (g *Google) spotPrices(ctx context.Context, machine, region string) ([]price, error) {
	var reply struct {
		Prices []price `json:"priceHistory"`
	}
	err := g.callAt(ctx, strings.TrimSuffix(g.base, "/v1")+"/beta", http.MethodPost, "/regions/"+region+"/advice/capacityHistory", map[string]any{
		"instanceProperties": map[string]any{"machineType": machine, "scheduling": scheduling{ProvisioningModel: "SPOT"}},
		"types":              []string{"PRICE"},
	}, &reply)
	if isStatus(err, http.StatusForbidden) {
		return nil, &cloud.MissingPermission{Permission: permission, Err: err}
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	all := slices.DeleteFunc(reply.Prices, func(p price) bool { return p.Interval.Start.After(now) })
	if len(all) == 0 {
		return nil, errors.New("none is known")
	}
	slices.SortStableFunc(all, func(a, b price) int { return a.Interval.Start.Compare(b.Interval.Start) })
	return all, nil
}
