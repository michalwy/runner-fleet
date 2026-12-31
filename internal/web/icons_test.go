package web_test

import (
	"html"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/michalwy/runner-fleet/internal/config"
	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

func TestIcons(t *testing.T) {
	dir := t.TempDir()
	file := func(name, text string) string {
		name = filepath.Join(dir, name)
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return name
	}
	const picture = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><script>alert(1)</script><circle cx="8" cy="8" r="7" fill="#c51a4a"/></svg>`
	var lines strings.Builder
	icons := web.Icons([]config.Place{
		{Name: "The Lab & more", IconFile: file("lab.svg", picture)}, {Name: "Workshop", Icon: "🛠️"}, {Name: "Desk", Icon: "D2"}, {Name: "Plain"},
		{Name: "Missing", IconFile: dir + "/no.svg"}, {Name: "Page", IconFile: file("page.html", "<p>no picture</p>")}, {Name: "Big", IconFile: file("big.svg", picture+strings.Repeat(" ", 300<<10))},
	}, slog.New(slog.NewTextHandler(&lines, nil)))
	if n := strings.Count(lines.String(), "level=WARN"); n != 3 || len(icons) != 3 {
		t.Errorf("%d icons, log: %s", len(icons), lines.String())
	}
	f, log := full()
	f.Elsewhere = &status.Elsewhere{Places: []string{"The Lab & more", "Workshop", "Desk", "Plain", "Missing", "GitHub"}, Priced: true}
	for _, name := range f.Elsewhere.Places {
		f.Elsewhere.Ended = append(f.Elsewhere.Ended, status.Job{Name: "on " + name, Repository: "example/app", Place: name, Result: "succeeded", Ended: f.Now, Ran: 1e9, Free: true})
	}
	h := web.New(func() status.Fleet { return f }, log, "test")
	h.Icons = icons
	_, page := get(t, h, "/")
	if dir := os.Getenv("RUNNER_FLEET_TEST_CHARTS"); dir != "" { // to look at it
		_ = os.WriteFile(dir+"/icons.html", []byte(page), 0o600)
		_ = os.WriteFile(dir+"/lab.svg", []byte(picture), 0o600)
	}
	for _, want := range []string{
		`<span class="emoji" role="img" aria-label="Workshop" title="Workshop, not in the fleet">🛠️</span>`, `not in the fleet">D2</span>`, `<span class="letter" role="img" aria-label="Missing" title="Missing, not in the fleet">M</span>`,
		`title="Free: its price is 0"`, `title="Free: a standard runner of GitHub in a public repository"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	link := regexp.MustCompile(`<img class="picture" src="(icon[^"]*)"`).FindStringSubmatch(page)
	if link == nil {
		t.Fatal("the page has no picture")
	}
	ask := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", path, nil))
		return w
	}
	w := ask("/" + html.UnescapeString(link[1]))
	if w.Code != 200 || w.Body.String() != picture || w.Header().Get("Content-Type") != "image/svg+xml" || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("status %d, %v", w.Code, w.Header())
	}
	// Whoever opens it alone must not run what is in it.
	if p := w.Header().Get("Content-Security-Policy"); !strings.Contains(p, "default-src 'none'") || !strings.Contains(p, "sandbox") || strings.Contains(p, "script-src") {
		t.Errorf("policy: %s", p)
	}
	for _, path := range []string{"/icon", "/icon?place=Workshop", "/icon?place=../lab.svg"} {
		if w := ask(path); w.Code != 404 {
			t.Errorf("%s: status %d", path, w.Code)
		}
	}
}

// A provider that the program knows has its logo, unless the configuration says otherwise.
func TestLogos(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	places := []config.Place{{Name: "Ubicloud"}, {Name: "sengi"}, {Name: "Elsewhere else"}}
	icons := web.Icons(places, log)
	if len(icons) != 2 || !icons["Ubicloud"].Picture() || !icons["sengi"].Picture() {
		t.Errorf("icons: %v", icons)
	}
	f, lines := full()
	h := web.New(func() status.Fleet { return f }, lines, "test")
	h.Icons = icons
	for _, p := range places[:2] {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/"+icons[p.Name].Link(p.Name), nil))
		if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" {
			t.Errorf("%s: status %d, %v", p.Name, w.Code, w.Header())
		}
	}
	own := web.Icons([]config.Place{{Name: "Ubicloud", Icon: "U"}}, log)
	if own["Ubicloud"].Text != "U" || own["Ubicloud"].Picture() {
		t.Errorf("the icon of the configuration does not win: %v", own)
	}
}
