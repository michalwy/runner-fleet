package web

import (
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

type duration struct {
	Hours int // 0: no end
	Text  string
}

var durations = []duration{
	{0, "Until somebody switches again"}, {1, "1 hour"}, {2, "2 hours"}, {4, "4 hours"}, {8, "8 hours"}, {24, "1 day"}, {72, "3 days"}, {168, "7 days"},
}

type switchPage struct {
	Now       time.Time
	Fleet     string
	Profile   status.Profile
	Chosen    string
	Hours     int
	Durations []duration
	Failure   string
}

// form shows what can be chosen. The page of the fleet loads itself again every few seconds, so the form has a page of its own.
func (s *Server) form(w http.ResponseWriter, r *http.Request) {
	if p := s.switchable(w, r.URL.Query().Get("profile")); p != nil {
		p.Chosen = p.Profile.Active
		s.show(w, http.StatusOK, "switch.html", p)
	}
}

// switchable answers the request itself and returns nil if there is nothing to switch.
func (s *Server) switchable(w http.ResponseWriter, profile string) *switchPage {
	f := s.fleet()
	i := slices.IndexFunc(f.Profiles, func(p status.Profile) bool { return p.Name == profile && p.Default != "" })
	if s.Switch == nil || i < 0 {
		http.Error(w, "There is nothing to switch here.", http.StatusNotFound)
		return nil
	}
	return &switchPage{Now: f.Now, Fleet: f.Name, Profile: f.Profiles[i], Durations: durations}
}

// change and set are the only requests that change something. They come only from somebody who has signed in: see admit.
func (s *Server) change(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<14)
	p := s.switchable(w, r.PostFormValue("profile"))
	if p == nil {
		return
	}
	p.Chosen = r.PostFormValue("variant")
	p.Hours, _ = strconv.Atoi(r.PostFormValue("hours"))
	if !slices.ContainsFunc(durations, func(d duration) bool { return d.Hours == p.Hours }) {
		http.Error(w, "There is no such duration.", http.StatusBadRequest)
		return
	}
	var until time.Time
	if p.Hours > 0 {
		until = time.Now().Add(time.Duration(p.Hours) * time.Hour)
	}
	if err := s.Switch(r.Context(), p.Profile.Name, p.Chosen, until); err != nil {
		// The state may have changed meanwhile, so it is read again.
		if again := s.switchable(w, p.Profile.Name); again != nil {
			again.Chosen, again.Hours, again.Failure = p.Chosen, p.Hours, "Not switched: "+err.Error()
			s.show(w, http.StatusConflict, "switch.html", again)
		}
		return
	}
	http.Redirect(w, r, "./", http.StatusSeeOther)
}
