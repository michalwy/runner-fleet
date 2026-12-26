package web_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(fleet)
		if code, _ := get(t, s, "/switch?profile=fleet"); code != 404 {
			t.Errorf("a page that only reads has a form: %d", code)
		}
		type choice struct {
			profile, variant string
			until            time.Time
		}
		var got []choice
		var fails error
		s.Password = "correct horse"
		s.Switch = func(_ context.Context, profile, variant string, until time.Time) error {
			if fails != nil {
				return fails
			}
			got = append(got, choice{profile, variant, until})
			return nil
		}
		if _, page := get(t, s, "/"); strings.Count(page, `href="switch?profile=`) != 1 {
			t.Error("the page must offer to switch the one profile that has variants")
		}
		code, form := get(t, s, "/switch?profile=fleet")
		if path := os.Getenv("RUNNER_FLEET_TEST_FORM"); path != "" { // to look at it
			_ = os.WriteFile(path, []byte(form), 0o600)
		}
		for _, want := range []string{`value="fast" required checked`, "<td>e2-standard-4</td><td>on demand</td>", "<dt>of which Docker's data</dt><dd>4 GB</dd>", "● active</b>", "default</span>"} {
			if code != 200 || !strings.Contains(form, want) {
				t.Errorf("the form (%d) lacks %q", code, want)
			}
		}
		if code, _ := get(t, s, "/switch?profile=fleet-release"); code != 404 {
			t.Errorf("a profile without variants: %d", code)
		}

		post := func(site string, values ...string) (int, string) {
			t.Helper()
			v := url.Values{"profile": {"fleet"}, "variant": {"cheap"}, "hours": {"4"}, "password": {s.Password}}
			for i := 0; i < len(values); i += 2 {
				v.Set(values[i], values[i+1])
			}
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/switch", strings.NewReader(v.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Sec-Fetch-Site", site)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			b, _ := io.ReadAll(w.Body)
			return w.Code, string(b)
		}
		if code, _ := post("cross-site"); code != 403 {
			t.Errorf("from another web page: %d", code)
		}
		if code, page := post("same-origin", "password", "guess"); code != 403 || !strings.Contains(page, "The password is wrong") || strings.Contains(page, "guess") {
			t.Errorf("a wrong password: %d", code)
		}
		if code, _ := post("same-origin"); code != 429 {
			t.Errorf("right after a wrong password: %d", code)
		}
		time.Sleep(2 * time.Second)
		if code, _ := post("same-origin", "hours", "5000"); code != 400 {
			t.Errorf("a duration that is not offered: %d", code)
		}
		if code, _ := post("same-origin", "profile", "fleet-release"); code != 404 {
			t.Errorf("a profile without variants: %d", code)
		}
		if len(got) != 0 {
			t.Fatalf("switched by a request that was refused: %+v", got)
		}
		if code, _ := post("same-origin"); code != 303 || len(got) != 1 || got[0] != (choice{"fleet", "cheap", time.Now().Add(4 * time.Hour)}) {
			t.Errorf("%d, switched to %+v", code, got)
		}
		if code, _ := post("same-origin", "hours", "0"); code != 303 || !got[1].until.IsZero() {
			t.Errorf("%d, without an end: %+v", code, got)
		}
		fails = errors.New("the store is on fire")
		if code, page := post("same-origin"); code != 409 || !strings.Contains(page, "Not switched: the store is on fire") {
			t.Errorf("a store that does not save: %d", code)
		}

		s.Password = "" // it must never fit an empty one
		if code, _ := post("same-origin"); code != 403 {
			t.Errorf("without a password: %d", code)
		}
	})
}
