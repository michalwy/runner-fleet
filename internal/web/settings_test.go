package web_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

func TestSettings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const idle, wait, lost = "profiles.fleet.idle_timeout", "profiles.fleet.wait_for_slot", "profiles.gone.idle_timeout"
		f := fleet()
		f.Settings = []status.Setting{
			{Name: "limits.soft_max_vms", Value: "1", Configuration: "0"}, {Name: "limits.soft_max_wait", Value: "15m", Configuration: "15m"},
			{Name: idle, Value: "2m", Configuration: "5m"}, {Name: wait, Value: "0s", Configuration: "0s"}, {Name: "profiles.fleet.variants.cheap.soft_max_vms", Value: "default", Configuration: "default"},
			{Name: lost, Problem: "no such setting"},
		}
		s := newServer(func() status.Fleet { return f })
		if code, _ := get(t, s, "/settings"); code != 404 {
			t.Errorf("a page that only reads has a form: %d", code)
		}
		if _, page := get(t, s, "/"); strings.Contains(page, `href="settings"`) || !strings.Contains(page, "<small>changed, 5m in the configuration</small>") ||
			!strings.Contains(page, "<code>"+lost+"</code> does not count: no such setting") {
			t.Error("the page must say what was changed, and not offer to change it")
		}
		var got map[string]string
		var fails error
		s.Password = "correct horse"
		s.Set = func(_ context.Context, values map[string]string) error {
			if fails == nil {
				got = values
			}
			return fails
		}
		if _, page := get(t, s, "/"); !strings.Contains(page, `href="settings"`) {
			t.Error("the page does not offer to change settings")
		}
		code, form := get(t, s, "/settings")
		if path := os.Getenv("RUNNER_FLEET_TEST_FORM"); path != "" { // to look at it
			_ = os.WriteFile(path, []byte(form), 0o600)
		}
		for _, want := range []string{"<h2>Each variant of all profiles</h2>", "<h2>Profile fleet, variant cheap</h2>", `value="default"`, "default: as for each variant of all profiles.", "<h2>Profile fleet</h2>", `name="` + idle + `" value="2m"`, "The configuration says 5m", "As in the configuration: 0s", lost + ": no such setting", "max_vms is 2"} {
			if code != 200 || !strings.Contains(form, want) {
				t.Errorf("the form (%d) lacks %q", code, want)
			}
		}

		post := func(site string, values ...string) (int, string) {
			t.Helper()
			got = nil
			v := url.Values{idle: {"2m"}, "was " + idle: {"2m"}, wait: {"0s"}, "was " + wait: {"0s"}, "do": {"save"}, "password": {s.Password}}
			for i := 0; i < len(values); i += 2 {
				v.Set(values[i], values[i+1])
			}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/settings", strings.NewReader(v.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Sec-Fetch-Site", site)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			return w.Code, w.Body.String()
		}
		if code, _ := post("cross-site", wait, "10m"); code != 403 || got != nil {
			t.Errorf("from another web page: %d, %v", code, got)
		}
		if code, page := post("same-origin", wait, "10m", "password", "guess"); code != 403 || got != nil || !strings.Contains(page, `value="10m"`) || strings.Contains(page, "guess") {
			t.Errorf("a wrong password: %d, %v", code, got)
		}
		time.Sleep(2 * time.Second)
		if code, _ := post("same-origin", wait, " 10m "); code != 303 || !maps.Equal(got, map[string]string{wait: "10m"}) {
			t.Errorf("%d, saved %v, want only what was changed", code, got)
		}
		if code, _ := post("same-origin"); code != 303 || got != nil {
			t.Errorf("nothing was changed: %d, %v", code, got)
		}
		if code, _ := post("same-origin", wait, "10m", "limits.max_vms", "100"); code != 303 || !maps.Equal(got, map[string]string{wait: "10m"}) {
			t.Errorf("%d, saved %v, want only what the form has", code, got)
		}
		if code, _ := post("same-origin", "do", "reset"); code != 303 || !maps.Equal(got, map[string]string{"limits.soft_max_vms": "", "limits.soft_max_wait": "", idle: "", wait: "", "profiles.fleet.variants.cheap.soft_max_vms": "", lost: ""}) {
			t.Errorf("back to the configuration: %d, %v", code, got)
		}
		fails = errors.New("the store is on fire")
		if code, page := post("same-origin", wait, "10m"); code != 409 || !strings.Contains(page, "Not saved: the store is on fire") || !strings.Contains(page, `value="10m"`) {
			t.Errorf("a store that does not save: %d", code)
		}
	})
}
