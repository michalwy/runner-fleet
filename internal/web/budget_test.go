package web_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

func TestBudget(t *testing.T) {
	f, log := full()
	f = routed(f)
	h := web.New(func() status.Fleet { return f }, log, "test")
	github, other := &f.Route.Places[0], &f.Route.Places[1]
	check := func(name string, day int, want ...string) {
		t.Helper()
		f.Now = time.Date(2027, 1, day, 0, 0, 0, 0, time.UTC)
		_, page := get(t, h, "/")
		if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
			_ = os.WriteFile(dir+"/budget-"+name+".html", []byte(page), 0o600)
		}
		_, page, there := strings.Cut(page, `id="section-budget"`)
		page, _, _ = strings.Cut(page, "</section>")
		if there != (len(want) > 0) {
			t.Fatalf("%s: the block is there: %t", name, there)
		}
		if there && strings.Count(page, "<li") != 2 {
			t.Errorf("%s: want each place with a limit of minutes once:\n%s", name, page)
		}
		for _, w := range want {
			if !strings.Contains(page, w) {
				t.Errorf("%s: the block lacks %q:\n%s", name, w, page)
			}
		}
	}
	check("used", 11, "Free minutes in January <small>left of our limits, new ones on 1 Feb</small>", `<li class="out"`, "<span title=\"Used part of the limit\">99%</span>", "<b>6</b> <small>min left</small></p><small>1,594 of 1,600 used<br>used up</small>",
		">41%</span>", "<b>588</b> <small>min left</small></p><small>412 of 1,000 used<br>used up about 25 Jan</small>")
	check("slow", 21, "412 of 1,000 used<br>lasts the month")
	check("early", 3, "412 of 1,000 used<br>pace not known yet")
	github.Minutes, github.MaxMinutes, other.Minutes = 2578, 1, 0
	check("above", 11, ">257,800%</span>", "<b>0</b>", "2,578 used, limit 1<br>used up", "<b>1,000</b>", "0 of 1,000 used<br>lasts the month")
	github.Minutes, github.MaxMinutes, github.Unknown = 700, 1600, "nobody knows"
	check("unknown", 11, "Not known, because nobody knows.", ">–</span>", "<b>–</b>", "limit 1,600<br>use not known")
	f.Route.Starting = true
	check("starting", 11, `limit 1,600<br><i class="works"></i> counting`)
	github.MaxMinutes, other.MaxMinutes = 0, 0
	check("none", 11)
}
