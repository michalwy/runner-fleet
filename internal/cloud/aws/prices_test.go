package aws_test

import (
	"errors"
	"strings"
	"testing"
	"time"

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
	if err != nil || len(got) != 2 || got[a].USD != 0.061 || got[west].USD != 0.05 {
		t.Errorf("%v, %v", got, err)
	}
	if ago := time.Since(got[a].Since); ago < 59*time.Minute || ago > 61*time.Minute {
		t.Errorf("the price holds since %v", got[a].Since)
	}
	got, err = provider(w).SpotPrices(t.Context(), []cloud.Kind{a, {Type: "c7i.large", Zone: "eu-central-1a"}})
	if err == nil || !strings.Contains(err.Error(), "c7i.large in eu-central-1a") || got[a].USD != 0.061 {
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

func TestSpotHistory(t *testing.T) {
	w := pretend.NewWorld(t, nil)
	w.AWS.Prices = func(string, string) float64 { return 0.05 }
	a, west := cloud.Kind{Type: "m7a.xlarge", Zone: "eu-central-1a"}, cloud.Kind{Type: "m7a.xlarge", Zone: "eu-west-1b"}
	got, err := provider(w).SpotHistory(t.Context(), []cloud.Kind{a, west}, time.Now().Add(-30*24*time.Hour))
	if err != nil || len(got) != 2 || len(got[a]) != 3 || len(got[west]) != 3 {
		t.Fatalf("%v, %v", got, err)
	}
	for _, c := range got[a] {
		if want := map[int]float64{0: 0.05, 10: 0.1, 60: 0.15}[int(time.Since(c.At).Hours()/24)]; c.USD < want-1e-6 || c.USD > want+1e-6 {
			t.Errorf("%v since %v", c.USD, c.At)
		}
	}
	w.AWS.Silent = "eu-west-1"
	if got, err = provider(w).SpotHistory(t.Context(), []cloud.Kind{a, west}, time.Now().Add(-30*24*time.Hour)); err == nil || len(got) != 1 {
		t.Errorf("one region does not answer: %v, %v", got, err)
	}
}
