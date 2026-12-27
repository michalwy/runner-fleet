package web

import (
	"log/slog"
	"net/http"
	"slices"
	"strings"

	rules "github.com/michalwy/runner-fleet/internal/policy"
	"github.com/michalwy/runner-fleet/internal/status"
)

// about says for people what a setting does, by the last part of its name.
var about = map[string]struct{ title, help string }{
	"soft_max_vms": {
		"Soft limit of VMs",
		"With this many VMs of a variant or more, its jobs wait for a slot. Only a job that has waited for the longest wait gets another VM. 0: no soft limit.",
	},
	"soft_max_wait": {"Longest wait at the soft limit", "After this time a job may get a VM above the soft limit, up to max_vms. For example 15m."},
	"idle_timeout":  {"Idle timeout", "How long a VM stays without a job, such as 90s or 5m. The next job starts at once on a VM that is still there."},
	"wait_for_slot": {
		"Wait for a slot",
		"How long jobs that would not fill a new VM wait for a slot of the others, such as 10m. 0s: not at all. forever: as long as the others work.",
	},
}

// shared is the title of the settings below limits. They hold for all variants that have none of their own.
const shared = "Each variant of all profiles"

type field struct {
	status.Setting
	Title, Help string
	Typed       string // what a person has typed, or the value
}

type group struct {
	Title  string
	Fields []field
}

type settingsPage struct {
	Fleet   status.Fleet
	Groups  []group
	Lost    []status.Setting // those that the configuration does not have
	Failure string
}

func (p *settingsPage) AnyChanged() bool {
	return len(p.Lost) > 0 || slices.ContainsFunc(p.Fleet.Settings, func(s status.Setting) bool { return s.Changed() || s.Problem != "" })
}

// settable answers the request itself and returns nil if nothing can be changed. The typed values are optional.
func (s *Server) settable(w http.ResponseWriter, typed func(name string) (string, bool)) *settingsPage {
	p := &settingsPage{Fleet: s.fleet()}
	if s.Set == nil || len(p.Fleet.Settings) == 0 {
		http.Error(w, "There is nothing to change here.", http.StatusNotFound)
		return nil
	}
	for _, one := range p.Fleet.Settings {
		at := strings.LastIndex(one.Name, ".")
		words, known := about[one.Name[at+1:]]
		if one.Value == "" || !known {
			p.Lost = append(p.Lost, one)
			continue
		}
		title := shared
		if profile, ok := strings.CutPrefix(one.Name[:at], "profiles."); ok {
			profile, variant, ok := strings.Cut(profile, ".variants.")
			if title = "Profile " + profile; ok {
				title += ", variant " + variant
			}
		}
		if one.Value == rules.Default || one.Configuration == rules.Default {
			words.help += " default: as for each variant of all profiles."
		}
		f := field{Setting: one, Title: words.title, Help: words.help, Typed: one.Value}
		if text, ok := typed(one.Name); ok {
			f.Typed = text
		}
		if n := len(p.Groups); n == 0 || p.Groups[n-1].Title != title {
			p.Groups = append(p.Groups, group{Title: title})
		}
		last := &p.Groups[len(p.Groups)-1]
		last.Fields = append(last.Fields, f)
	}
	return p
}

func (s *Server) settings(w http.ResponseWriter, _ *http.Request) {
	if p := s.settable(w, func(string) (string, bool) { return "", false }); p != nil {
		s.show(w, http.StatusOK, "settings.html", p)
	}
}

// set saves what a person has changed in the form. It leaves alone what somebody else has changed meanwhile.
func (s *Server) set(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	_ = r.ParseForm() // what is missing is missing
	typed := func(name string) (string, bool) { return strings.TrimSpace(r.PostForm.Get(name)), r.PostForm.Has(name) }
	p := s.settable(w, typed)
	if p == nil {
		return
	}
	changes := map[string]string{}
	for _, one := range p.Fleet.Settings {
		if r.PostForm.Get("do") == "reset" {
			changes[one.Name] = ""
		} else if text, ok := typed(one.Name); ok && text != r.PostForm.Get("was "+one.Name) {
			changes[one.Name] = text
		}
	}
	if code, failure := s.signIn(r.PostForm.Get("password")); failure != "" {
		slog.New(s.log).Warn("settings not changed", "from", r.RemoteAddr, "reason", failure)
		p.Failure = failure
		s.show(w, code, "settings.html", p)
		return
	}
	if len(changes) > 0 {
		if err := s.Set(r.Context(), changes); err != nil {
			if again := s.settable(w, typed); again != nil { // the state may have changed meanwhile
				again.Failure = "Not saved: " + err.Error()
				s.show(w, http.StatusConflict, "settings.html", again)
			}
			return
		}
	}
	http.Redirect(w, r, "./", http.StatusSeeOther)
}
