package web_test

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/web"
)

const password = "correct horse battery"

type reply struct {
	StatusCode int
	Header     http.Header
	cookies    []*http.Cookie
}

func (r reply) Cookies() []*http.Cookie { return r.cookies }

// request is one from a page of here, with what the browser remembers.
func request(t *testing.T, h http.Handler, method, path string, form url.Values, cookies ...*http.Cookie) reply {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(form.Encode()))
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	result := w.Result()
	defer result.Body.Close()
	return reply{result.StatusCode, result.Header, result.Cookies()}
}

func enter(t *testing.T, h http.Handler, next string) reply {
	t.Helper()
	return request(t, h, http.MethodPost, "/login", url.Values{"password": {password}, "next": {next}})
}

func protect(t *testing.T, s *web.Server, reading bool) {
	t.Helper()
	if err := s.Protect("example", password, reading); err != nil {
		t.Fatal(err)
	}
}

// signedIn is the server as somebody sees it who has signed in.
func signedIn(t *testing.T, s *web.Server) http.Handler {
	t.Helper()
	protect(t, s, false)
	cookies := enter(t, s, "").Cookies()
	if len(cookies) != 1 {
		t.Fatalf("%d cookies", len(cookies))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.AddCookie(cookies[0])
		s.ServeHTTP(w, r)
	})
}

func TestLoginToRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(fleet)
		protect(t, s, true)
		pages := []string{"/", "/jobs", "/log", "/history", "/statistics", "/switch", "/settings", "/icon?of=x", "/a-page-of-later", "//metrics", "/metrics/"}
		for _, path := range pages {
			if got := request(t, s, http.MethodGet, path, nil); got.StatusCode != 303 || !strings.HasPrefix(got.Header.Get("Location"), "login") {
				t.Errorf("%s without a login: %d, to %q", path, got.StatusCode, got.Header.Get("Location"))
			}
		}
		if got := request(t, s, http.MethodGet, "/jobs?state=failed&name=a+b", nil).Header.Get("Location"); got != "login?next=jobs%3Fstate%3Dfailed%26name%3Da%2Bb" {
			t.Errorf("the login forgets the page: %q", got)
		}
		for _, path := range []string{"/metrics", "/healthz", "/style.css", "/login"} { // programs go on as before
			if got := request(t, s, http.MethodGet, path, nil); got.StatusCode != 200 {
				t.Errorf("%s: %d", path, got.StatusCode)
			}
		}
		if got := request(t, s, http.MethodGet, "/mcp", nil); got.StatusCode == 303 || got.StatusCode == 403 {
			t.Errorf("/mcp: %d", got.StatusCode)
		}

		got := enter(t, s, "jobs?state=failed&name=a+b")
		if got.StatusCode != 303 || got.Header.Get("Location") != "./jobs?name=a+b&state=failed" || len(got.Cookies()) != 1 {
			t.Fatalf("signed in: %d, to %q, %d cookies", got.StatusCode, got.Header.Get("Location"), len(got.Cookies()))
		}
		c := got.Cookies()[0]
		if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 7*24*3600 || c.Secure || c.Path != "" {
			t.Errorf("the cookie: %+v", c)
		}
		if got := request(t, s, http.MethodGet, "/", nil, c); got.StatusCode != 200 {
			t.Errorf("signed in: %d", got.StatusCode)
		}
		if _, page := get(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.AddCookie(c); s.ServeHTTP(w, r) }), "/"); !strings.Contains(page, `action="logout"`) {
			t.Error("nobody can sign out")
		}

		next := newServer(fleet) // an update of the controller
		protect(t, next, true)
		if got := request(t, next, http.MethodGet, "/", nil, c); got.StatusCode != 200 {
			t.Errorf("after an update: %d", got.StatusCode)
		}
		for name, change := range map[string][2]string{"another password": {"example", "another password"}, "another fleet": {"other", password}} {
			other := newServer(fleet)
			if err := other.Protect(change[0], change[1], true); err != nil {
				t.Fatal(err)
			}
			name2 := enter(t, other, "").Cookies()
			forged := *c
			if len(name2) == 1 {
				forged.Name = name2[0].Name // the value alone must not fit
			}
			if got := request(t, other, http.MethodGet, "/", nil, c, &forged); got.StatusCode != 303 {
				t.Errorf("%s: %d", name, got.StatusCode)
			}
		}
		end, mac, _ := strings.Cut(c.Value, ".")
		for _, value := range []string{"", ".", end, end + ".", "9" + end + "." + mac, "99999999999." + mac, "." + mac} {
			if got := request(t, s, http.MethodGet, "/", nil, &http.Cookie{Name: c.Name, Value: value}); got.StatusCode != 303 {
				t.Errorf("the cookie %q: %d", value, got.StatusCode)
			}
		}

		time.Sleep(7*24*time.Hour - time.Second)
		if got := request(t, s, http.MethodGet, "/", nil, c); got.StatusCode != 200 {
			t.Errorf("just before 7 days: %d", got.StatusCode)
		}
		time.Sleep(time.Second)
		if got := request(t, s, http.MethodGet, "/", nil, c); got.StatusCode != 303 {
			t.Errorf("after 7 days: %d", got.StatusCode)
		}
		if got := request(t, s, http.MethodPost, "/logout", nil, c); got.StatusCode != 303 || len(got.Cookies()) != 1 || got.Cookies()[0].MaxAge >= 0 || got.Cookies()[0].Name != c.Name {
			t.Errorf("signed out: %d, %v", got.StatusCode, got.Cookies())
		}
	})
}

func TestWrongPassword(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(fleet)
		protect(t, s, true)
		wrong := func() (int, string) {
			w := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/login", strings.NewReader("next=jobs&password=guess"))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			s.ServeHTTP(w, r)
			return w.Code, w.Body.String()
		}
		code, page := wrong()
		if code != 403 || !strings.Contains(page, "The password is wrong") || strings.Contains(page, "guess") || !strings.Contains(page, `name="next" value="jobs"`) {
			t.Errorf("a wrong password: %d, %s", code, page)
		}
		if got := enter(t, s, ""); got.StatusCode != 429 || len(got.Cookies()) != 0 {
			t.Errorf("right after a wrong password: %d", got.StatusCode)
		}
		time.Sleep(2 * time.Second)
		if got := enter(t, s, ""); got.StatusCode != 303 {
			t.Errorf("two seconds later: %d", got.StatusCode)
		}
	})
}

func TestLoginFromElsewhere(t *testing.T) {
	s := newServer(fleet)
	protect(t, s, false)
	for _, path := range []string{"/login", "/logout"} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(url.Values{"password": {password}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 403 || len(w.Result().Cookies()) != 0 {
			t.Errorf("%s from another web page: %d", path, w.Code)
		}
	}
	for next, want := range map[string]string{
		"": "./", "statistics?last=7d": "./statistics?last=7d", "switch?profile=fleet": "./switch?profile=fleet",
		"https://example.com/": "./", "//example.com": "./", "/example": "./", `\\example.com`: "./", "javascript:alert(1)": "./", "../x": "./", "a/b": "./", "logout": "./", "login": "./", "jobs\r\nX: y": "./", "%2f%2fexample.com": "./",
	} {
		if got := enter(t, s, next).Header.Get("Location"); got != want {
			t.Errorf("%q leads to %q, want %q", next, got, want)
		}
	}
	for name, set := range map[string]func(*http.Request){"TLS": func(r *http.Request) { r.TLS = new(tls.ConnectionState) }, "a proxy": func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") }} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/login", strings.NewReader(url.Values{"password": {password}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		set(r)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if c := w.Result().Cookies(); len(c) != 1 || !c[0].Secure {
			t.Errorf("with %s: %d, %v", name, w.Code, c)
		}
	}
}

// Without login_to_read everybody can look, and only a change needs the login.
func TestLoginToChange(t *testing.T) {
	s := newServer(fleet)
	if got := request(t, s, http.MethodGet, "/login", nil); got.StatusCode != 404 {
		t.Errorf("a login without a password: %d", got.StatusCode)
	}
	switched := 0
	s.Switch = func(context.Context, string, string, time.Time) error { switched++; return nil }
	form := url.Values{"profile": {"fleet"}, "variant": {"cheap"}, "hours": {"4"}, "password": {""}}
	if got := request(t, s, http.MethodPost, "/switch?profile=fleet", form); got.StatusCode != 403 { // nobody has set one
		t.Errorf("switched without a password: %d", got.StatusCode)
	}
	protect(t, s, false)
	if code, page := get(t, s, "/"); code != 200 || strings.Contains(page, `action="logout"`) {
		t.Errorf("only looking: %d, or it offers to sign out", code)
	}
	if got := request(t, s, http.MethodGet, "/switch?profile=fleet", nil); got.StatusCode != 303 || got.Header.Get("Location") != "login?next=switch%3Fprofile%3Dfleet" {
		t.Errorf("the form: %d, to %q", got.StatusCode, got.Header.Get("Location"))
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/switch?profile=fleet", strings.NewReader(form.Encode()))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "Nothing was changed") || !strings.Contains(w.Body.String(), `value="switch?profile=fleet"`) {
		t.Errorf("a login that has ended: %d, %s", w.Code, w.Body)
	}
	if switched != 0 {
		t.Error("switched without a login")
	}
}

// An open page loads itself again when it gets the login instead of its content: the script compares these two.
func TestLoginOnOpenPage(t *testing.T) {
	s := newServer(fleet)
	protect(t, s, true)
	if _, page := get(t, s, "/login"); !strings.Contains(page, `data-seen="never" data-look="login"`) || strings.Contains(page, "data-starting") {
		t.Error("an open page would say that there is no connection")
	}
}
