// Package pretend holds a GitHub, a Google Cloud, an AWS and a Verda that exist only in memory. They speak the real protocols, are as slow as the
// real ones were in milestone 0, and can fail. In a testing/synctest bubble hours pass in milliseconds.
package pretend

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"
)

// state is a lock whose holders can wait for the next change.
type state struct {
	sync.Mutex
	next chan struct{}
}

// change wakes everybody who waits. The lock must be held.
func (s *state) change() {
	if s.next != nil {
		close(s.next)
		s.next = nil
	}
}

// wait gives the lock away until something changes, the time is over (false) or the context ends (false).
func (s *state) wait(ctx context.Context, limit <-chan time.Time) bool {
	if s.next == nil {
		s.next = make(chan struct{})
	}
	next := s.next
	s.Unlock()
	defer s.Lock()
	select {
	case <-next:
		return true
	case <-limit:
		return false
	case <-ctx.Done():
		return false
	}
}

func respond(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func read[T any](r *http.Request) T {
	var v T
	_ = json.NewDecoder(r.Body).Decode(&v)
	return v
}

// Trouble is what happens to one request.
type Trouble int

// A request can work, be refused, or work without anybody hearing of it.
const (
	None Trouble = iota
	Refused
	AnswerLost
)

// Unreliable puts a server behind a bad connection.
func Unreliable(h http.Handler, trouble func(*http.Request) Trouble) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch trouble(r) {
		case Refused:
			respond(w, http.StatusBadGateway, nil)
		case AnswerLost:
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			_, _ = io.Copy(io.Discard, rec.Result().Body)
			respond(w, http.StatusBadGateway, nil)
		default:
			h.ServeHTTP(w, r)
		}
	})
}
