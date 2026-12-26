package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
	"time"
)

// recorder prints one JSON line per event and keeps the results. Nothing secret may be passed to it.
type recorder struct {
	mu      sync.Mutex
	out     io.Writer
	start   time.Time
	results map[string]any
}

func newRecorder(out io.Writer) *recorder {
	return &recorder{out: out, start: time.Now(), results: map[string]any{}}
}

type fields map[string]any

func (r *recorder) event(what string, f fields) {
	r.mu.Lock()
	defer r.mu.Unlock()
	line := fields{"t": seconds(time.Since(r.start)), "event": what}
	maps.Copy(line, f)
	b, err := json.Marshal(line)
	if err != nil {
		b = fmt.Appendf(nil, `{"event":%q,"unprintable":%q}`, what, err)
	}
	fmt.Fprintln(r.out, string(b))
}

func (r *recorder) result(key string, value any) {
	r.mu.Lock()
	r.results[key] = value
	r.mu.Unlock()
	r.event("result", fields{"key": key, "value": value})
}

func (r *recorder) json() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, err := json.MarshalIndent(r.results, "", "  ")
	if err != nil {
		return fmt.Appendf(nil, `{"unprintable":%q}`, err)
	}
	return b
}

func seconds(d time.Duration) float64 { return float64(d.Milliseconds()) / 1000 }

type spread struct {
	Count  int     `json:"count"`
	Min    float64 `json:"min_s"`
	Median float64 `json:"median_s"`
	P95    float64 `json:"p95_s"`
	Max    float64 `json:"max_s"`
}

func spreadOf(ds []time.Duration) spread {
	if len(ds) == 0 {
		return spread{}
	}
	s := slices.Sorted(slices.Values(ds))
	at := func(p float64) float64 { return seconds(s[int(p*float64(len(s)-1)+0.5)]) }
	return spread{len(s), at(0), at(0.5), at(0.95), at(1)}
}
