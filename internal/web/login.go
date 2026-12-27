package web

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// wrongPause is how long nobody can sign in after a wrong password, so that nobody can try many.
	wrongPause = 2 * time.Second
	// remembered is how long a browser stays signed in.
	remembered = 7 * 24 * time.Hour
	// rounds make it slow to guess the password from a cookie. It is calculated once, at the start.
	rounds = 600_000
)

// open are the paths that never need a login: those for programs, and what the login itself needs. Every other path is a page.
var open = map[string]bool{"/healthz": true, "/metrics": true, "/mcp": true, "/style.css": true, "/login": true, "/logout": true}

// door knows who is signed in. It keeps no list: the cookie says until when it is valid, signed with a key that comes from the password. So a
// login survives a restart and is valid for every controller of the fleet, and a new password ends all of them.
type door struct {
	password [sha256.Size]byte
	key      []byte
	cookie   string // its name: browsers do not separate the ports of a host, and each may have a fleet
	reading  bool   // looking needs a login too
}

// Protect sets the password for everything that changes something, and with reading also for looking at the pages.
func (s *Server) Protect(fleet, password string, reading bool) error {
	key, err := pbkdf2.Key(sha256.New, password, []byte("runner-fleet login "+fleet), rounds, sha256.Size)
	if err != nil {
		return err
	}
	name := sha256.Sum256([]byte(fleet))
	s.door = &door{password: sha256.Sum256([]byte(password)), key: key, cookie: "runner-fleet-" + hex.EncodeToString(name[:4]), reading: reading}
	return nil
}

// sign returns what the cookie says for a login that ends then.
func (d *door) sign(end string) string {
	mac := hmac.New(sha256.New, d.key)
	mac.Write([]byte(end))
	return end + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) signedIn(r *http.Request) bool {
	if s.door == nil {
		return false
	}
	for _, c := range r.CookiesNamed(s.door.cookie) {
		end, _, _ := strings.Cut(c.Value, ".")
		if !hmac.Equal([]byte(c.Value), []byte(s.door.sign(end))) {
			continue
		}
		if at, err := strconv.ParseInt(end, 10, 64); err == nil && time.Now().Unix() < at {
			return true
		}
	}
	return false
}

// admit tells whether the request may go on, and otherwise answers it with the way to the login.
func (s *Server) admit(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	changes := s.Switch != nil && path == "/switch" || s.Set != nil && path == "/settings"
	if open[path] || !changes && (s.door == nil || !s.door.reading) || s.signedIn(r) {
		return true
	}
	next := strings.TrimPrefix(r.URL.RequestURI(), "/")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.show(w, http.StatusForbidden, "login.html", loginPage{Fleet: s.fleet().Name, Next: next, Failure: "Nothing was changed, because you are not signed in any more. Sign in and try again."})
		return false
	}
	to := "login"
	if next != "" {
		to += "?next=" + url.QueryEscape(next)
	}
	goTo(w, to)
	return false
}

// goTo leads to a page beside this one, also behind a proxy that puts all of them below a path of its own.
func goTo(w http.ResponseWriter, page string) {
	w.Header().Set("Location", page)
	w.WriteHeader(http.StatusSeeOther)
}

type loginPage struct {
	Fleet, Next, Failure string
}

var pageName = regexp.MustCompile(`^[a-z]*$`)

// after is the page to go to after the login. It comes from an address, so it can only be one of here.
func after(next string) string {
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Opaque != "" || !pageName.MatchString(u.Path) || open["/"+u.Path] {
		return "./"
	}
	if q := u.Query().Encode(); q != "" {
		return "./" + u.Path + "?" + q
	}
	return "./" + u.Path
}

// login shows the form.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	next := r.URL.Query().Get("next")
	switch {
	case s.door == nil:
		http.NotFound(w, r)
	case s.signedIn(r):
		goTo(w, after(next))
	default:
		s.show(w, http.StatusOK, "login.html", loginPage{Fleet: s.fleet().Name, Next: next})
	}
}

// enter checks the password. This is the only place that does.
func (s *Server) enter(w http.ResponseWriter, r *http.Request) {
	if s.door == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<14)
	next := r.PostFormValue("next")
	if code, failure := s.check(r.PostFormValue("password")); failure != "" {
		slog.New(s.log).Warn("nobody signed in", "from", r.RemoteAddr, "reason", failure)
		s.show(w, code, "login.html", loginPage{Fleet: s.fleet().Name, Next: next, Failure: failure})
		return
	}
	slog.New(s.log).Info("somebody signed in", "from", r.RemoteAddr)
	http.SetCookie(w, s.door.pass(r, s.door.sign(strconv.FormatInt(time.Now().Add(remembered).Unix(), 10)), int(remembered.Seconds())))
	goTo(w, after(next))
}

// leave makes the browser forget the login.
func (s *Server) leave(w http.ResponseWriter, r *http.Request) {
	if s.door == nil {
		http.NotFound(w, r)
		return
	}
	http.SetCookie(w, s.door.pass(r, "", -1))
	goTo(w, "./")
}

// pass is the cookie. It has no path, so it counts for the directory of the page, also behind a proxy. Over a connection without encryption browsers
// would not keep one that is Secure.
func (d *door) pass(r *http.Request, value string, seconds int) *http.Cookie {
	return &http.Cookie{
		Name: d.cookie, Value: value, MaxAge: seconds, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https"),
	}
}

func (s *Server) check(password string) (code int, failure string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.wrong) < wrongPause {
		return http.StatusTooManyRequests, "Somebody has just sent a wrong password. Try again in some seconds."
	}
	if got := sha256.Sum256([]byte(password)); subtle.ConstantTimeCompare(got[:], s.door.password[:]) != 1 {
		s.wrong = time.Now()
		return http.StatusForbidden, "The password is wrong."
	}
	return 0, ""
}
