package web_test

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

var repositoryLine = regexp.MustCompile(`(?s)<table class="repositories">.*?<tbody>(.*?)</tbody>`)

// repositoryNames are the names in the table of repositories, in its order, each with its profile.
func repositoryNames(page string) (all []string) {
	for _, m := range regexp.MustCompile(`<tr>\s*<td title="[^"]*">(?:<a[^>]*>)?([^<]*?)(?: <code>([^<]*)</code>)?\s*<`).FindAllStringSubmatch(repositoryLine.FindStringSubmatch(page)[1], -1) {
		all = append(all, strings.TrimSpace(m[1]+" "+m[2]))
	}
	return all
}

func TestSortRepositories(t *testing.T) {
	plain, _ := full()
	f := elsewhere(plain)
	f.Profiles = append(slices.Clone(f.Profiles), status.Profile{Name: "large", Variants: f.Profiles[0].Variants})
	f.Elsewhere.Watched = []string{"example/docs"}
	queue := func(name, profile string, cost float64, failed int, waited float64) status.Queue {
		return status.Queue{Repository: "example/" + name, Profile: profile, Listening: true, Cost: cost, Day: status.Count{Finished: map[string]int{"failed": failed}, Waited: waited}}
	}
	f.Queues = []status.Queue{queue("shop-frontend", "fleet", 0.2, 1, 5), queue("shop-frontend", "large", 0.9, 0, 0), queue("app", "fleet", 0.5, 7, 80), queue("empty", "fleet", 0, 0, 0), queue("Zoo", "fleet", 0, 0, 0)}
	h := newServer(func() status.Fleet { return f })
	byCost := []string{"shop-frontend large", "app fleet", "shop-frontend fleet", "empty fleet", "Zoo fleet", "Others (1)"}
	for query, want := range map[string][]string{
		"":                             byCost,
		"?sort=no&dir=up":              byCost,
		"?sort=cost&dir=down":          byCost,
		"?sort=cost&dir=up":            {"empty fleet", "Zoo fleet", "shop-frontend fleet", "app fleet", "shop-frontend large", "Others (1)"},
		"?sort=name":                   {"app fleet", "empty fleet", "shop-frontend fleet", "shop-frontend large", "Zoo fleet", "Others (1)"},
		"?sort=failed":                 {"app fleet", "shop-frontend fleet", "shop-frontend large", "empty fleet", "Zoo fleet", "Others (1)"},
		"?sort=waited":                 {"app fleet", "shop-frontend fleet", "shop-frontend large", "empty fleet", "Zoo fleet", "Others (1)"},
		"?sort=elsewhere_ended&dir=up": {"empty fleet", "Zoo fleet", "shop-frontend fleet", "shop-frontend large", "app fleet", "Others (1)"},
	} {
		_, page := get(t, h, "/"+query)
		if got := repositoryNames(page); !slices.Equal(got, want) {
			t.Errorf("%q gives %q, want %q", query, got, want)
		}
		if n := strings.Count(page, "aria-sort"); n != 1 {
			t.Errorf("%q: %d columns say that the table is sorted by them", query, n)
		}
		// The first line of a repository has what it did elsewhere, wherever that line is.
		for _, name := range []string{"example/app", "example/shop-frontend"} {
			lines := strings.Split(repositoryLine.FindStringSubmatch(page)[1], "</tr>")
			first := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, `title="`+name+`"`) })
			if !strings.Contains(lines[first], `<td class="n">20</td>`) || strings.Count(page, `<td class="n">20</td>`) != 2 {
				t.Errorf("%q: %s", query, lines[first])
			}
		}
	}

	// The choice stays in all links, and a second click turns the order round.
	_, page := get(t, h, "/?last=6h&jobs=fleet&sort=failed")
	for _, link := range []string{
		`<a id="sort-failed" href="?dir=up&amp;jobs=fleet&amp;last=6h&amp;sort=failed">Failed <span>↓</span></a>`, `<a id="sort-name" href="?jobs=fleet&amp;last=6h&amp;sort=name">Repository</a>`,
		`<a href="?last=1h&amp;jobs=fleet&amp;sort=failed">1h</a>`, `<a href="?last=6h&amp;sort=failed">All</a>`, `href="jobs?jobs=fleet&amp;last=6h&amp;sort=failed"`,
	} {
		if !strings.Contains(page, link) {
			t.Errorf("the page lacks %s", link)
		}
	}
	if _, page := get(t, h, "/?sort=failed&dir=up"); !strings.Contains(page, `<a id="sort-failed" href="?sort=failed">Failed <span>↑</span></a>`) {
		t.Error("the third click does not turn it back")
	}

	// Without prices the configuration has the order.
	f.Elsewhere = nil
	for i := range f.Queues {
		f.Queues[i].Cost = 0
	}
	f.Profiles = []status.Profile{{Name: "fleet", Variants: make([]status.Variant, 1)}, {Name: "large", Variants: make([]status.Variant, 1)}}
	_, page = get(t, h, "/")
	if got, want := repositoryNames(page), []string{"shop-frontend fleet", "shop-frontend large", "app fleet", "empty fleet", "Zoo fleet"}; !slices.Equal(got, want) || strings.Contains(page, "aria-sort") {
		t.Errorf("without prices: %q", got)
	}
}

// The table of the costs has the places outside the fleet too, apart from the fleet and with the same numbers as the table of repositories.
func TestCostsElsewhere(t *testing.T) {
	plain, _ := full()
	fleet := withCosts(plain)
	table := func(f status.Fleet) string {
		_, page := get(t, newServer(func() status.Fleet { return f }), "/")
		if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" && strings.Contains(page, "Quiet") { // to look at it
			_ = os.WriteFile(dir+"/costs-elsewhere.html", []byte(page), 0o600)
		}
		_, rest, _ := strings.Cut(page, "<h2>Estimated cost in 24 hours</h2>")
		rest, _, _ = strings.Cut(rest, "</section>")
		return rest
	}
	if page := table(fleet); strings.Contains(page, "Fleet") || strings.Contains(page, "utside") || strings.Count(page, "<tr") != 1+2+1 {
		t.Errorf("without a look elsewhere: %s", page)
	}

	f := elsewhere(fleet)
	f.Elsewhere.Places = []string{"Ubicloud", "Quiet", "GitHub"}
	for i := range f.Elsewhere.Ended {
		if j := &f.Elsewhere.Ended[i]; j.Place == "Other" {
			j.Cost = 0
		}
	}
	f.Elsewhere.Ended[0].Cost = 1.5
	f.Elsewhere.Ended[3].Cost, f.Elsewhere.Ended[3].Ran = 0, 0 // cancelled at once
	f.Elsewhere.Ended[6].Cost = 0
	sum := 0.0
	for _, j := range f.Elsewhere.Ended {
		sum += j.Cost
	}
	sum += f.Elsewhere.Current[1].Cost
	page := table(f)
	for _, want := range []string{
		`<td>Fleet</td>`, `Ubicloud <small title="Their label has no price in the configuration, so they are not in the cost">1 job without a price</small></td><td></td><td class="n now-n">$1.54</td>`,
		`GitHub</td><td></td><td class="n now-n">$0.058</td>`, `Quiet</td><td></td><td class="n now-n">–</td>`, `13 jobs without a price</small></td><td></td><td class="n now-n">–</td>`,
		fmt.Sprintf(`<td>All</td><td></td><td class="n">$%.2f</td>`, fleet.Costs.Sum().USD+sum), "without free minutes and discounts.",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the table lacks %q", want)
		}
	}
	if strings.Contains(page, "▲") {
		t.Error("a gap although nothing is missing")
	}
	if t.Failed() {
		t.Log(page)
	}
	f.Elsewhere.Ended[1].Cost, f.Elsewhere.Ended[1].Free = 0, true
	if page := table(f); !strings.Contains(page, `GitHub</td><td></td><td class="n now-n" title="1 free: standard runners of GitHub in public repositories">$0.054</td>`) {
		t.Errorf("a job that was free: %s", page)
	}
	if _, page := get(t, newServer(func() status.Fleet { return f }), "/"); strings.Count(page, `<td class="n" title="Free: a standard runner of GitHub in a public repository">–</td>`) != 1 {
		t.Error("the list does not say why the job has no cost")
	}
	f.Elsewhere.Unread = 3
	if page := table(f); !strings.Contains(page, "▲ Outside the fleet, 3 workflow runs are still to be read.</span>") {
		t.Errorf("runs that are not read yet: %s", page)
	}

	// The fleet can be without a price.
	f = elsewhere(plain)
	f.Now = f.Now.Add(time.Second)
	f.Profiles = []status.Profile{{Name: "fleet", Variants: make([]status.Variant, 1)}}
	if page := table(f); !strings.Contains(page, "<td>All</td>") {
		t.Errorf("without a price in the fleet: %s", page)
	}
}
