package google_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/cloud"
	"github.com/michalwy/runner-fleet/internal/pretend"
)

func TestSpotPrices(t *testing.T) {
	w := pretend.NewWorld(t, nil)
	asked := 0
	w.Google.Prices = func(machine, region string) float64 {
		asked++
		return map[string]float64{"n4d-standard-4 europe-west1": 0.0512, "big europe-west1": 2.25}[machine+" "+region]
	}
	b, c, big := cloud.Kind{Type: "n4d-standard-4", Zone: "europe-west1-b"}, cloud.Kind{Type: "n4d-standard-4", Zone: "europe-west1-c"}, cloud.Kind{Type: "big", Zone: "europe-west1-b"}
	got, err := provider(w, "example").SpotPrices(t.Context(), []cloud.Kind{b, c, big})
	if err != nil || len(got) != 3 || got[b].USD != 0.0512 || got[c] != got[b] || got[big].USD != 2.25 || asked != 2 {
		t.Errorf("%v, %v after %d questions", got, err, asked)
	}

	if ago := time.Since(got[b].Since); ago < 11*time.Hour || ago > 13*time.Hour {
		t.Errorf("the price holds since %v", got[b].Since)
	}

	// One that is not known does not hide the others.
	got, err = provider(w, "example").SpotPrices(t.Context(), []cloud.Kind{{Type: "strange", Zone: "europe-west1-b"}, b})
	if err == nil || !strings.Contains(err.Error(), "strange in europe-west1") || got[b].USD != 0.0512 {
		t.Errorf("%v, %v", got, err)
	}

	w.Google.Prices = nil
	got, err = provider(w, "example").SpotPrices(t.Context(), []cloud.Kind{b, big})
	if !errors.Is(err, cloud.ErrForbidden) || !strings.Contains(err.Error(), "permission compute.advice.capacityHistory") || len(got) > 0 {
		t.Errorf("without the permission: %v, %v", got, err)
	}
}

func TestSpotHistory(t *testing.T) {
	w := pretend.NewWorld(t, nil)
	w.Google.Prices = func(string, string) float64 { return 0.05 }
	b, c := cloud.Kind{Type: "n4d-standard-4", Zone: "europe-west1-b"}, cloud.Kind{Type: "n4d-standard-4", Zone: "europe-west1-c"}
	for ago, want := range map[time.Duration][]float64{100 * time.Hour: {0.001, 9.5, 0.05}, 60 * time.Hour: {0.001, 9.5, 0.05}, 24 * time.Hour: {9.5, 0.05}, time.Hour: {0.05}} {
		got, err := provider(w, "example").SpotHistory(t.Context(), []cloud.Kind{b, c}, time.Now().Add(-ago))
		var usd []float64
		for _, change := range got[c] {
			usd = append(usd, change.USD)
		}
		if err != nil || len(got[b]) != len(want) || !slices.Equal(usd, want) {
			t.Errorf("%v ago: %v, %v", ago, got, err)
		}
	}
	w.Google.Prices = nil
	if _, err := provider(w, "example").SpotHistory(t.Context(), []cloud.Kind{b}, time.Now()); !errors.Is(err, cloud.ErrForbidden) {
		t.Errorf("without the permission: %v", err)
	}
}
