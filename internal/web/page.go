package web

import (
	"bytes"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// shown is how many lines of the log are on the page.
const shown = 50

var functions = template.FuncMap{
	"clock": func(t time.Time) string { return t.UTC().Format("15:04:05 UTC") },
	"hours": func(h float64) string { return fmt.Sprintf("%.1f", h) },
	"day":   func(t time.Time) string { return t.UTC().Format("Mon 2 Jan, 15:04 UTC") },
	"inc":   func(i int) int { return i + 1 },
	"span":  span,
	"size": func(n int64) string {
		if n%(1<<30) == 0 {
			return fmt.Sprintf("%d GB", n>>30)
		}
		return fmt.Sprintf("%d MB", n>>20)
	},
}

// span writes a duration for people: 45s, 5m, 2h 10m.
func span(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(max(0, d).Seconds()))
	}
	text := strings.TrimSuffix(d.Truncate(time.Minute).String(), "0s")
	return strings.TrimSuffix(strings.Replace(text, "h", "h ", 1), " 0m")
}

type overview struct {
	status.Fleet
	Log       []status.Line
	CanSwitch bool
}

func (o overview) Waiting() (n int) {
	for _, q := range o.Queues {
		n += q.Waiting
	}
	return n
}

func (o overview) Running() (n int) {
	for _, q := range o.Queues {
		n += q.Running
	}
	return n
}

func (o overview) Obstacles() []string { return o.Fleet.Obstacles() }

func (o overview) Left(t time.Time) string { return span(t.Sub(o.Now)) }

func (o overview) Ago(t time.Time) string { return span(o.Now.Sub(t)) }

func (s *Server) overview(w http.ResponseWriter, _ *http.Request) {
	s.show(w, http.StatusOK, "page.html", overview{s.fleet(), s.log.Last(shown), s.Switch != nil})
}

// show writes a whole page or an error, never half a page.
func (s *Server) show(w http.ResponseWriter, code int, name string, data any) {
	var b bytes.Buffer
	if err := s.page.ExecuteTemplate(&b, name, data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(b.Bytes())
}
