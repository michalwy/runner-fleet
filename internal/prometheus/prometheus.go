// Package prometheus reads the history of a fleet back from a Prometheus that collects the metrics of the controller. So the charts
// survive a restart without a database of our own.
package prometheus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

// Server is a Prometheus or something with the same API.
type Server struct {
	URL      string
	Selector string // labels that pick the fleet, like job="runner-fleet"; empty if there is only one
	Client   *http.Client
}

// question is what fills one number of the points. Every query is asked for the end of each step and looks back over that step.
type question struct {
	query string // %s are the selectors
	put   func(*status.Point, float64)
}

// peak is the highest value in a step. While one controller takes over from another there are two, and the one that waits knows no VMs.
func peak(metric string, labels ...string) string {
	return "max_over_time(max(sum by (instance) (" + metric + "{" + strings.Join(append(labels, "%s"), ",") + "}))[10m:30s])"
}

var questions = []question{
	{peak("runner_fleet_vms"), func(p *status.Point, v float64) { p.VMs = whole(v) }},
	{peak("runner_fleet_jobs", `state="waiting"`), func(p *status.Point, v float64) { p.Waiting = whole(v) }},
	{peak("runner_fleet_jobs", `state="running"`), func(p *status.Point, v float64) { p.Running = whole(v) }},
	{peak("runner_fleet_vm_hours"), func(p *status.Point, v float64) { p.VMHours = v }},
	{"sum(increase(runner_fleet_job_wait_seconds_count{%s}[10m]))", func(p *status.Point, v float64) { p.Started = whole(v) }},
	{"max(last_over_time(runner_fleet_job_wait_recent_max_seconds{%s}[10m]))", func(p *status.Point, v float64) { p.LongestWait = time.Duration(v * float64(time.Second)) }},
}

func whole(v float64) int { return int(math.Round(v)) }

// History returns the last 24 hours, without the step that goes on now.
func (s Server) History(ctx context.Context, now time.Time) ([]status.Point, error) {
	end := now.UTC().Truncate(status.Step)
	points := map[time.Time]*status.Point{}
	for _, q := range questions {
		values, err := s.ask(ctx, fmt.Sprintf(q.query, s.Selector), end.Add(status.Step-status.Remembered), end)
		if err != nil {
			return nil, err
		}
		for at, v := range values {
			start := at.Add(-status.Step)
			if points[start] == nil {
				points[start] = &status.Point{Start: start}
			}
			q.put(points[start], v)
		}
	}
	var all []status.Point
	for _, start := range slices.SortedFunc(maps.Keys(points), time.Time.Compare) {
		p := *points[start]
		if p.LongestWait > 0 {
			p.Started = max(p.Started, 1) // increase() sees nothing in a series that has just begun
		}
		all = append(all, p)
	}
	return all, nil
}

func (s Server) ask(ctx context.Context, query string, start, end time.Time) (map[time.Time]float64, error) {
	form := url.Values{
		"query": {query}, "start": {strconv.FormatInt(start.Unix(), 10)}, "end": {strconv.FormatInt(end.Unix(), 10)},
		"step": {strconv.Itoa(int(status.Step.Seconds()))},
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(s.URL, "/")+"/api/v1/query_range?"+form.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.Client.Do(r)
	if err != nil {
		var failed *url.Error
		if errors.As(err, &failed) {
			err = failed.Err // without the long address
		}
		return nil, fmt.Errorf("prometheus: %w", err)
	}
	defer resp.Body.Close()
	var reply struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			Result []struct {
				Values [][2]any `json:"values"` // seconds, and the number as text
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&reply); err != nil {
		return nil, fmt.Errorf("prometheus: status %d, and the answer is not JSON of its API", resp.StatusCode)
	}
	if reply.Status != "success" {
		return nil, fmt.Errorf("prometheus: status %d: %s", resp.StatusCode, reply.Error)
	}
	values := map[time.Time]float64{}
	for _, series := range reply.Data.Result { // each query gives one at most
		for _, pair := range series.Values {
			at, _ := pair[0].(float64)
			text, _ := pair[1].(string)
			if v, err := strconv.ParseFloat(text, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
				values[time.Unix(int64(at), 0).UTC()] = v
			}
		}
	}
	return values, nil
}

// Follow gives the history to add, now and after every step, until the context ends. While Prometheus does not answer it asks every
// minute, and nobody waits for it. It reports the first of several failures, and nil when Prometheus answers again.
func (s Server) Follow(ctx context.Context, add func([]status.Point), report func(error)) {
	for works := true; ; {
		pause := status.Step
		call, cancel := context.WithTimeout(ctx, 30*time.Second)
		points, err := s.History(call, time.Now())
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			if works {
				report(err)
			}
			works, pause = false, time.Minute
		default:
			if !works {
				report(nil)
			}
			works = true
			add(points)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}
