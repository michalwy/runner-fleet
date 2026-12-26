package web

import (
	"bytes"
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// How many lines of the log are on the page. All that are kept have a page of their own.
const (
	shown   = 12
	trouble = 5 // older warnings and errors
)

var functions = template.FuncMap{
	"clock": func(t time.Time) string { return t.UTC().Format("15:04:05 UTC") },
	"hours": func(h float64) string { return fmt.Sprintf("%.1f", h) },
	"day":   func(t time.Time) string { return t.UTC().Format("Mon 2 Jan, 15:04 UTC") },
	"inc":   func(i int) int { return i + 1 },
	"span":  span,
	"plain": strings.NewReplacer("h0m0s", "h", "m0s", "m").Replace, // a duration within a text
	"exact": func(d time.Duration) string { return d.Round(time.Second).String() },
	"until": func(t time.Time) string { return t.Add(status.Step).UTC().Format("15:04") },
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
	Log        []entry
	Trouble    []entry
	CanSwitch  bool
	Prometheus bool
}

func (o overview) Waiting() int { n, _ := o.Jobs(); return n }

func (o overview) Running() int { _, n := o.Jobs(); return n }

func (o overview) Charts() []chart { return charts(o.Fleet) }

func (o overview) Obstacles() []string { return o.Fleet.Obstacles() }

func (o overview) Left(t time.Time) string { return span(t.Sub(o.Now)) }

func (o overview) Ago(t time.Time) string { return span(o.Now.Sub(t)) }

// Short leaves out the owner of a repository if all have the same.
func (o overview) Short(repository string) string {
	owner, name, _ := strings.Cut(repository, "/")
	for _, q := range o.Queues {
		if other, _, _ := strings.Cut(q.Repository, "/"); other != owner {
			return repository
		}
	}
	return name
}

type vm struct{ status.VM }

// Oldest returns the VMs in an order in which they keep their places while others come.
func (o overview) Oldest() []vm {
	var all []vm
	for _, v := range o.VMs {
		all = append(all, vm{v})
	}
	slices.SortStableFunc(all, func(a, b vm) int { return a.Created.Compare(b.Created) })
	return all
}

// Free has an element for each slot that can take a job.
func (v vm) Free() []struct{} {
	if v.State != status.Ready || v.Drained != "" {
		return nil
	}
	return make([]struct{}, max(0, v.Slots-len(v.Runners)))
}

// entry is a line of the log with its most important details apart.
type entry struct {
	status.Line
	VM, Repository, Reason string
	Rest                   []status.Detail
}

func entries(lines []status.Line) []entry {
	var all []entry
	for _, l := range lines {
		e := entry{Line: l}
		for _, d := range l.Details {
			switch d.Key {
			case "vm":
				e.VM = d.Value
			case "repository":
				e.Repository = d.Value
			case "reason":
				e.Reason = d.Value
			default:
				e.Rest = append(e.Rest, d)
			}
		}
		all = append(all, e)
	}
	return all
}

func (s *Server) overview(w http.ResponseWriter, _ *http.Request) {
	o := overview{Fleet: s.fleet(), Log: entries(s.log.Last(status.Kept)), CanSwitch: s.Switch != nil, Prometheus: s.Prometheus}
	if len(o.Log) > shown {
		for _, e := range o.Log[shown:] {
			if e.Level != "INFO" && len(o.Trouble) < trouble {
				o.Trouble = append(o.Trouble, e)
			}
		}
		o.Log = o.Log[:shown]
	}
	s.show(w, http.StatusOK, "page.html", o)
}

// decisions shows all lines of the log that are kept.
func (s *Server) decisions(w http.ResponseWriter, _ *http.Request) {
	s.show(w, http.StatusOK, "log.html", overview{Fleet: s.fleet(), Log: entries(s.log.Last(status.Kept))})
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
