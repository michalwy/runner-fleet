package verda

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/michalwy/runner-fleet/internal/cloud"
)

// SpotPrices is part of cloud.Pricer. Verda has one price for all locations, and does not say since when.
func (v *Verda) SpotPrices(ctx context.Context, kinds []cloud.Kind) (map[cloud.Kind]cloud.Price, error) {
	var types []struct {
		Type  string `json:"instance_type"`
		Price number `json:"spot_price"`
	}
	if err := v.api.call(ctx, http.MethodGet, "/instance-types?currency=usd", nil, &types); err != nil {
		return nil, fmt.Errorf("prices: %w", err)
	}
	of := map[string]float64{}
	for _, t := range types {
		of[t.Type] = float64(t.Price)
	}
	all := map[cloud.Kind]cloud.Price{}
	var errs []error
	for _, k := range kinds {
		if usd := of[k.Type]; usd > 0 {
			all[k] = cloud.Price{USD: usd}
		} else {
			errs = append(errs, fmt.Errorf("Verda knows no Spot price of %s", k.Type)) //nolint:revive,staticcheck // a name
		}
	}
	return all, errors.Join(errs...)
}
