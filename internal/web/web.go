// Package web shows the state of the fleet: a page for people, metrics for Prometheus and an MCP server for AI
// assistants. Everybody who reaches the port may read the last two, and the page too unless it needs a login, so it belongs on an internal network.
package web

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/michalwy/runner-fleet/internal/history"
	"github.com/michalwy/runner-fleet/internal/status"
)

// script keeps the page new. It is within the page, so that there is no second answer that could fail alone.
//
//go:embed page.js
var script template.JS

// policy allows this one script and nothing else.
var policy = fmt.Sprintf(
	"default-src 'none'; style-src 'self'; img-src 'self'; script-src 'sha256-%s'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'",
	hash(script))

func hash(s template.JS) string {
	sum := sha256.Sum256([]byte(s))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// look changes with every version that changes the style or the script, so that a page that is open can tell.
var look = hash(script + template.JS(style()))[:12]

func style() []byte {
	b, err := files.ReadFile("style.css")
	if err != nil {
		panic(err) // it is part of the program
	}
	return b
}

//go:embed page.html login.html switch.html settings.html history.html jobs.html log.html statistics.html style.css
var files embed.FS

// Server answers from copies of the state.
type Server struct {
	fleet func() status.Fleet
	log   *status.Log
	mux   *http.ServeMux
	page  *template.Template

	// Switch chooses a variant of a profile until a time, or, with zero, until somebody changes it. Without it the page only reads.
	Switch func(ctx context.Context, profile, variant string, until time.Time) error
	// Set changes settings while the fleet runs. An empty value goes back to the configuration. Without it the page only shows them.
	Set func(ctx context.Context, values map[string]string) error
	// Past answers for the page of the statistics. Without it there is none.
	Past Past
	// Icons are those of the places outside the fleet, by name. A place without one has its first letter.
	Icons map[string]Icon
	// Speed is how fast the machines have been, for the metrics. Nil, or without a result, there are none about it.
	Speed func() *history.Speed
	// Prometheus says that the history does not end at the start of the controller.
	Prometheus bool

	door *door // nil: there is no password, so nobody can change anything

	mu        sync.Mutex
	wrong     time.Time // the last wrong password
	pastFails bool
	used      uses
	asked     time.Time     // when the history was asked for them
	asking    chan struct{} // closed when it has answered; nil: nobody asks
}

// New returns a server for a fleet. The log is where it reads the last decisions and the errors.
func New(fleet func() status.Fleet, log *status.Log, version string) *Server {
	s := &Server{fleet: fleet, log: log, mux: http.NewServeMux()}
	s.page = template.Must(template.New("page.html").Funcs(functions).Funcs(template.FuncMap{"icon": func(place string) Icon { return s.Icons[place] }}).ParseFS(files, "page.html", "login.html", "switch.html", "settings.html", "history.html", "jobs.html", "log.html", "statistics.html"))
	s.mux.HandleFunc("GET /{$}", s.overview)
	s.mux.HandleFunc("GET /login", s.login)
	s.mux.Handle("POST /login", http.NewCrossOriginProtection().Handler(http.HandlerFunc(s.enter)))
	s.mux.Handle("POST /logout", http.NewCrossOriginProtection().Handler(http.HandlerFunc(s.leave)))
	s.mux.HandleFunc("GET /history", s.history)
	s.mux.HandleFunc("GET /jobs", s.jobs)
	s.mux.HandleFunc("GET /statistics", func(w http.ResponseWriter, r *http.Request) {
		if s.Past == nil {
			http.NotFound(w, r)
			return
		}
		s.statistics(w, r)
	})
	s.mux.HandleFunc("GET /log", s.decisions)
	s.mux.HandleFunc("GET /switch", s.form)
	s.mux.Handle("POST /switch", http.NewCrossOriginProtection().Handler(http.HandlerFunc(s.change)))
	s.mux.HandleFunc("GET /settings", s.settings)
	s.mux.Handle("POST /settings", http.NewCrossOriginProtection().Handler(http.HandlerFunc(s.set)))
	s.mux.Handle("GET /style.css", http.FileServerFS(files))
	s.mux.HandleFunc("GET /icon", s.icon)
	s.mux.HandleFunc("GET /metrics", s.metrics)
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	// A web page of somebody else must not read the fleet through the browser of a person who can.
	s.mux.Handle("/mcp", http.NewCrossOriginProtection().Handler(s.mcp(version)))
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", policy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
	if s.admit(w, r) {
		s.mux.ServeHTTP(w, r)
	}
}

// Serve answers on a listener until the context ends.
func (s *Server) Serve(ctx context.Context, l net.Listener, log *slog.Logger) error {
	server := &http.Server{
		Handler: s, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second,
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	if err := server.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
