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
func (a *AWS) SpotPrices(ctx context.Context, kinds []cloud.Kind) (map[cloud.Kind]cloud.Price, error) {
	all := map[cloud.Kind]cloud.Price{}
	// From now on means: the last change before now, for each type and zone.
	err := a.spotPrices(ctx, kinds, time.Now(), func(k cloud.Kind, c cloud.Change) {
		if all[k].Since.IsZero() || c.At.After(all[k].Since) {
			all[k] = cloud.Price{USD: c.USD, Since: c.At}
		}
	})
	if err != nil {
		return all, err
	}
	var errs []error
	for _, k := range kinds {
		if _, ok := all[k]; !ok {
			errs = append(errs, fmt.Errorf("AWS knows no Spot price of %s in %s", k.Type, k.Zone))
		}
	}
	return all, errors.Join(errs...)
}

// SpotHistory is part of cloud.Historian. AWS remembers 90 days.
func (a *AWS) SpotHistory(ctx context.Context, kinds []cloud.Kind, since time.Time) (map[cloud.Kind][]cloud.Change, error) {
	all := map[cloud.Kind][]cloud.Change{}
	err := a.spotPrices(ctx, kinds, since, func(k cloud.Kind, c cloud.Change) { all[k] = append(all[k], c) })
	return all, err
}

func (a *AWS) spotPrices(ctx context.Context, kinds []cloud.Kind, since time.Time, add func(cloud.Kind, cloud.Change)) error {
	regions := map[string][]cloud.Kind{}
	for _, k := range kinds {
		regions[regionOf(k.Zone)] = append(regions[regionOf(k.Zone)], k)
	}
	var errs []error
	for _, region := range slices.Sorted(maps.Keys(regions)) {
		if err := a.spotPricesIn(ctx, region, regions[region], since, add); err != nil {
			errs = append(errs, fmt.Errorf("prices in %s: %w", region, err))
		}
	}
	return errors.Join(errs...)
}

func (a *AWS) spotPricesIn(ctx context.Context, region string, kinds []cloud.Kind, since time.Time, add func(cloud.Kind, cloud.Change)) error {
	var machines []types.InstanceType
	var zones []string
	for _, k := range kinds {
		if t := types.InstanceType(k.Type); !slices.Contains(machines, t) {
			machines = append(machines, t)
		}
		if !slices.Contains(zones, k.Zone) {
			zones = append(zones, k.Zone)
		}
	}
	pages := ec2.NewDescribeSpotPriceHistoryPaginator(a.ec2[region], &ec2.DescribeSpotPriceHistoryInput{
		InstanceTypes: machines, ProductDescriptions: []string{"Linux/UNIX"}, StartTime: &since,
		Filters: []types.Filter{{Name: new("availability-zone"), Values: zones}},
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
			if usd, err := strconv.ParseFloat(sdk.ToString(p.SpotPrice), 64); err == nil && usd > 0 && slices.Contains(kinds, k) {
				add(k, cloud.Change{At: sdk.ToTime(p.Timestamp), USD: usd})
			}
		}
	}
	return nil
}
