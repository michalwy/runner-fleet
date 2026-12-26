package status

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"
)

// Kept is how many lines of the log can be read back.
const Kept = 200

// Log passes the lines of a log on, keeps the last ones and counts the errors. Every decision is such a line.
type Log struct {
	next   slog.Handler
	attrs  []slog.Attr
	shared *lines
}

type lines struct {
	mu     sync.Mutex
	last   []Line
	errors map[string]int
}

// Line is one line of the log.
type Line struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
	Details []Detail  `json:"details,omitempty"`
}

// Detail is a value of a line.
type Detail struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// NewLog returns a handler in front of another one.
func NewLog(next slog.Handler) *Log {
	return &Log{next: next, shared: &lines{errors: map[string]int{}}}
}

// Enabled is part of slog.Handler.
func (l *Log) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo || l.next.Enabled(ctx, level)
}

// Handle is part of slog.Handler.
func (l *Log) Handle(ctx context.Context, r slog.Record) error {
	line := Line{Time: r.Time, Level: r.Level.String(), Message: r.Message}
	add := func(a slog.Attr) bool {
		if value := a.Value.Resolve().String(); value != "" {
			line.Details = append(line.Details, Detail{a.Key, value})
		}
		return true
	}
	for _, a := range l.attrs {
		add(a)
	}
	r.Attrs(add)
	s := l.shared
	s.mu.Lock()
	if len(s.last) == Kept {
		s.last = slices.Delete(s.last, 0, 1)
	}
	s.last = append(s.last, line)
	if r.Level >= slog.LevelError {
		s.errors[r.Message]++
	}
	s.mu.Unlock()
	if !l.next.Enabled(ctx, r.Level) {
		return nil
	}
	return l.next.Handle(ctx, r)
}

// WithAttrs is part of slog.Handler.
func (l *Log) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &Log{l.next.WithAttrs(attrs), slices.Concat(l.attrs, attrs), l.shared}
}

// WithGroup is part of slog.Handler. The lines that are kept do not show the group.
func (l *Log) WithGroup(name string) slog.Handler {
	return &Log{l.next.WithGroup(name), l.attrs, l.shared}
}

// Last returns the newest lines, the newest first.
func (l *Log) Last(n int) []Line {
	s := l.shared
	s.mu.Lock()
	defer s.mu.Unlock()
	last := slices.Clone(s.last[max(0, len(s.last)-n):])
	slices.Reverse(last)
	return last
}

// Errors counts the errors since the start by their message.
func (l *Log) Errors() map[string]int {
	s := l.shared
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.errors)
}
