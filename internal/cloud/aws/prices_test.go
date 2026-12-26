package aws_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/pretend"
)

func TestSpotPrices(t *testing.T) {
	w := pretend.NewWorld(t, nil)
	w.AWS.Prices = func(machine, zone string) float64 {
		return map[string]float64{"m7a.xlarge eu-central-1a": 0.061, "m7a.xlarge eu-central-1b": 0.072, "m7a.xlarge eu-west-1b": 0.05}[machine+" "+zone]
	}
	a, west := cloud.Kind{Type: "m7a.xlarge", Zone: "eu-central-1a"}, cloud.Kind{Type: "m7a.xlarge", Zone: "eu-west-1b"}
	got, err := provider(w).SpotPrices(t.Context(), []cloud.Kind{a, west})
	if err != nil || !reflect.DeepEqual(got, map[cloud.Kind]float64{a: 0.061, west: 0.05}) {
		t.Errorf("%v, %v", got, err)
	}
	got, err = provider(w).SpotPrices(t.Context(), []cloud.Kind{a, {Type: "c7i.large", Zone: "eu-central-1a"}})
	if err == nil || !strings.Contains(err.Error(), "c7i.large in eu-central-1a") || got[a] != 0.061 {
		t.Errorf("%v, %v", got, err)
	}
	w.AWS.Silent = "eu-west-1"
	if got, err = provider(w).SpotPrices(t.Context(), []cloud.Kind{a, west}); err == nil || len(got) != 1 {
		t.Errorf("one region does not answer: %v, %v", got, err)
	}
	w.AWS.Prices = nil
	if _, err = provider(w).SpotPrices(t.Context(), []cloud.Kind{a}); !errors.Is(err, cloud.ErrForbidden) || !strings.Contains(err.Error(), "ec2:DescribeSpotPriceHistory") {
		t.Errorf("without the permission: %v", err)
	}
}
