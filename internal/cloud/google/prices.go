package google

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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

// SpotPrices is part of cloud.Pricer. Google has one price for all zones of a region, and says it only in the beta of its API.
func (g *Google) SpotPrices(ctx context.Context, kinds []cloud.Kind) (map[cloud.Kind]float64, error) {
	type place struct{ machine, region string }
	known, failed := map[place]float64{}, map[place]bool{}
	all := map[cloud.Kind]float64{}
	var errs []error
	for _, k := range kinds {
		at := place{k.Type, k.Zone[:strings.LastIndex(k.Zone, "-")]}
		if _, ok := known[at]; !ok && !failed[at] {
			usd, err := g.spotPrice(ctx, at.machine, at.region)
			if err != nil {
				failed[at] = true
				errs = append(errs, fmt.Errorf("price of %s in %s: %w", at.machine, at.region, err))
				if errors.Is(err, cloud.ErrForbidden) {
					break // it is the same for all
				}
				continue
			}
			known[at] = usd
		}
		if usd, ok := known[at]; ok {
			all[k] = usd
		}
	}
	return all, errors.Join(errs...)
}

func (g *Google) spotPrice(ctx context.Context, machine, region string) (float64, error) {
	var reply struct {
		Prices []price `json:"priceHistory"`
	}
	err := g.callAt(ctx, strings.TrimSuffix(g.base, "/v1")+"/beta", http.MethodPost, "/regions/"+region+"/advice/capacityHistory", map[string]any{
		"instanceProperties": map[string]any{"machineType": machine, "scheduling": scheduling{ProvisioningModel: "SPOT"}},
		"types":              []string{"PRICE"},
	}, &reply)
	if isStatus(err, http.StatusForbidden) {
		return 0, fmt.Errorf("%w, it needs the permission %s: %w", cloud.ErrForbidden, permission, err)
	}
	if err != nil {
		return 0, err
	}
	var last *price
	for i, p := range reply.Prices {
		if !p.Interval.Start.After(time.Now()) && (last == nil || p.Interval.Start.After(last.Interval.Start)) {
			last = &reply.Prices[i]
		}
	}
	if last == nil {
		return 0, errors.New("none is known")
	}
	units := int64(0)
	if last.List.Units != "" {
		if units, err = strconv.ParseInt(last.List.Units, 10, 64); err != nil {
			return 0, err
		}
	}
	usd := float64(units) + float64(last.List.Nanos)/1e9
	if last.List.Currency != "USD" || usd <= 0 {
		return 0, fmt.Errorf("%g %s is not a price in USD", usd, last.List.Currency)
	}
	return usd, nil
}
