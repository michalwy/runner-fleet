package aws

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	sdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/michalwy/runner-fleet/internal/cloud"
)

// SpotPrices is part of cloud.Pricer. AWS has a price for each zone.
func (a *AWS) SpotPrices(ctx context.Context, kinds []cloud.Kind) (map[cloud.Kind]float64, error) {
	regions := map[string][]cloud.Kind{}
	for _, k := range kinds {
		regions[regionOf(k.Zone)] = append(regions[regionOf(k.Zone)], k)
	}
	all := map[cloud.Kind]float64{}
	var errs []error
	for _, region := range slices.Sorted(maps.Keys(regions)) {
		if err := a.spotPrices(ctx, region, regions[region], all); err != nil {
			errs = append(errs, fmt.Errorf("prices in %s: %w", region, err))
		}
	}
	for _, k := range kinds {
		if _, ok := all[k]; !ok && len(errs) == 0 {
			errs = append(errs, fmt.Errorf("AWS knows no Spot price of %s in %s", k.Type, k.Zone))
		}
	}
	return all, errors.Join(errs...)
}

func (a *AWS) spotPrices(ctx context.Context, region string, kinds []cloud.Kind, all map[cloud.Kind]float64) error {
	var machines []types.InstanceType
	for _, k := range kinds {
		if t := types.InstanceType(k.Type); !slices.Contains(machines, t) {
			machines = append(machines, t)
		}
	}
	newest := map[cloud.Kind]time.Time{}
	// From now on means: the last change before now, for each type and zone.
	pages := ec2.NewDescribeSpotPriceHistoryPaginator(a.ec2[region], &ec2.DescribeSpotPriceHistoryInput{
		InstanceTypes: machines, ProductDescriptions: []string{"Linux/UNIX"}, StartTime: new(time.Now()),
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			if err = explain(err); errors.Is(err, cloud.ErrForbidden) {
				return &cloud.MissingPermission{Permission: "ec2:DescribeSpotPriceHistory", Err: err}
			}
			return err
		}
		for _, p := range page.SpotPriceHistory {
			k := cloud.Kind{Type: string(p.InstanceType), Zone: sdk.ToString(p.AvailabilityZone)}
			usd, err := strconv.ParseFloat(sdk.ToString(p.SpotPrice), 64)
			at := sdk.ToTime(p.Timestamp)
			if err != nil || usd <= 0 || !slices.Contains(kinds, k) || !newest[k].IsZero() && !at.After(newest[k]) {
				continue
			}
			all[k], newest[k] = usd, at
		}
	}
	return nil
}
