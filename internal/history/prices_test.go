package history_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

func TestSpotPrices(t *testing.T) {
	file := database(t)
	p, other := open(t, "example", file), open(t, "other", file)
	migrate(t, p)
	m := status.Machine{Cloud: "verda", Type: "slow-8", Zone: "FIN-01", Spot: true}
	save := func(usd ...float64) { // one a day, the last one now
		t.Helper()
		var line []status.PriceChange
		for i, v := range usd {
			line = append(line, status.PriceChange{At: now.AddDate(0, 0, i+1-len(usd)), USD: v})
		}
		if err := p.SavePrices(t.Context(), map[status.Machine][]status.PriceChange{m: line}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		past, err := p.Day(t.Context(), now)
		got := ""
		for _, c := range past.Lines[m] {
			got += fmt.Sprintf("%g %v ago, ", c.USD, now.Sub(c.At))
		}
		if err != nil || got != want {
			t.Errorf("%s, %v, want %s", got, err, want)
		}
	}
	save(0.1, 0.2, 0.2, 0.3, 0.3)
	save(0.3) // after a restart
	const first, rest = "0.1 96h0m0s ago, ", "0.2 72h0m0s ago, 0.3 24h0m0s ago, "
	check(first + rest)
	if past, err := other.Day(t.Context(), now); err != nil || len(past.Lines) > 0 {
		t.Errorf("another fleet: %+v, %v", past, err)
	}
	forget := func(ago time.Duration) {
		t.Helper()
		if err := p.Forget(t.Context(), now.Add(-ago)); err != nil {
			t.Fatal(err)
		}
	}
	forget(80 * time.Hour) // the first price still held at that time
	check(first + rest)
	forget(60 * time.Hour)
	check(rest)
	forget(0)
	check("0.3 24h0m0s ago, ")
}
