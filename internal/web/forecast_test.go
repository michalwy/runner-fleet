package web_test

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

var forecasts = regexp.MustCompile(`<p class="forecast" title="([^"]*)">(.*?)</p>`)

// TestForecast: working days cost 1 USD in each hour from 8 to 18 and 0.1 in the others, weekends 0.1 in all. That is 11.4 and 2.4 for a day.
func TestForecast(t *testing.T) {
	f, log := full()
	f.Now = time.Date(2026, 12, 23, 12, 30, 0, 0, time.UTC) // Wednesday
	midnight := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	cost := func(from time.Time) (all []history.Hour) {
		for at := from.Truncate(time.Hour); at.Before(f.Now); at = at.Add(time.Hour) {
			h := history.Hour{At: at, Cost: 0.1}
			if d := at.Weekday(); d != time.Saturday && d != time.Sunday && at.Hour() >= 8 && at.Hour() < 18 {
				h.Cost = 1
			}
			if left := f.Now.Sub(at); left < time.Hour {
				h.Cost *= left.Hours()
			}
			all = append(all, h)
		}
		return all
	}
	look := func(p *past) (day, month, why string) {
		t.Helper()
		h := web.New(func() status.Fleet { return f }, log, "test")
		h.Past = p
		_, page := get(t, h, "/")
		found := forecasts.FindAllStringSubmatch(page, -1)
		if len(found) != 2 {
			t.Fatalf("%d forecasts", len(found))
		}
		plain := strings.NewReplacer("<span>", "", "</span>", "").Replace
		return plain(found[0][2]), plain(found[1][2]), found[0][1] + " " + found[1][1]
	}
	for _, c := range []struct {
		name             string
		first            time.Time
		day, month, says string
	}{
		// 0.8 + 4.5 until now, 5.5 + 0.6 until midnight. The month has 3.74, and then 6 days more of the week and 2 of a weekend.
		{"four weeks", f.Now.AddDate(0, 0, -40), "Today ~$11, forecast", "Dec ~$83, forecast", "at that time of the day, working days and weekends apart, from the last 28 days."},
		{"a week", f.Now.Add(-7*24*time.Hour - 30*time.Minute), "Today ~$11, forecast", "Dec ~$83, forecast", "from the last 7 days."},
		// Without a weekend all days are like these.
		{"two days", midnight.AddDate(0, 0, -2), "Today ~$11, rough forecast", "Dec ~$101, rough forecast", "at that time of the day, from the last 2 days. It is rough"},
		// The average of 0.8 + 4 USD in 12 hours: 0.4.
		{"half a day", midnight, "Today ~$9.9, rough forecast", "Dec ~$85, rough forecast", "that is left the average, from the last 12 hours. It is rough"},
		{"too little", midnight.Add(time.Hour), "No forecast yet", "No forecast yet", "It needs 12 hours of history"},
		{"nothing", time.Time{}, "No forecast yet", "No forecast yet", "It needs 12 hours of history"},
	} {
		p := &past{first: c.first}
		if !c.first.IsZero() {
			p.hours = cost(c.first)
		}
		day, month, why := look(p)
		if day != c.day || month != c.month || !strings.Contains(why, c.says) {
			t.Errorf("%s: %q, %q, want %q, %q\n%s", c.name, day, month, c.day, c.month, why)
		}
	}
	if day, month, why := look(&past{err: errors.New("down")}); day != "No forecast yet" || month != day || !strings.Contains(why, "The database does not answer.") {
		t.Errorf("without an answer: %q, %q, %s", day, month, why)
	}
	// Hours without VMs count too: one hour of 2.4 USD in the first of two idle days.
	if day, _, _ := look(&past{first: midnight.AddDate(0, 0, -2), hours: []history.Hour{{At: midnight.AddDate(0, 0, -1).Add(20 * time.Hour), Cost: 2.4}}}); day != "Today ~$1.2, rough forecast" {
		t.Errorf("after idle days: %q", day)
	}
}
