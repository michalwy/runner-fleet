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
	return "max_over_time(max(sum by (instance) (" + metric + "{" + strings.Join(append(labels, "%s"), ",") + "}))[1m:30s])"
}

var questions = []question{
	{peak("runner_fleet_vms"), func(p *status.Point, v float64) { p.VMs = whole(v) }},
	{peak("runner_fleet_jobs", `state="waiting"`), func(p *status.Point, v float64) { p.Waiting = whole(v) }},
	{peak("runner_fleet_jobs", `state="running"`), func(p *status.Point, v float64) { p.Running = whole(v) }},
	{peak("runner_fleet_vm_hours"), func(p *status.Point, v float64) { p.VMHours = v }},
}

// shares is how many VMs of each variant there were on average in a step.
const shares = "avg_over_time(max by (profile, variant) (sum by (instance, profile, variant) (runner_fleet_vms{%s}))[1m:30s]) > 0"

// prices is what each VM cost for an hour when it was last seen. It is asked once for the whole time.
const prices = "max by (vm, slots) (last_over_time(runner_fleet_vm_price_usd_per_hour{%s}[24h]))"

// askEvery is how often Follow asks.
const askEvery = 10 * time.Minute

func whole(v float64) int { return int(math.Round(v)) }

// History returns the last 24 hours, without the step that goes on now.
func (s Server) History(ctx context.Context, now time.Time) (past status.Past, err error) {
	end := now.UTC().Truncate(status.Step)
	begin := end.Add(status.Step - status.Remembered)
	points := map[time.Time]*status.Point{}
	for _, q := range questions {
		found, err := s.ask(ctx, fmt.Sprintf(q.query, s.Selector), begin, end)
		if err != nil {
			return past, err
		}
		for _, one := range found { // at most
			for at, v := range one.values {
				start := at.Add(-status.Step)
				if points[start] == nil {
					points[start] = &status.Point{Start: start}
				}
				q.put(points[start], v)
			}
		}
	}
	for _, start := range slices.SortedFunc(maps.Keys(points), time.Time.Compare) {
		past.Points = append(past.Points, *points[start])
	}
	found, err := s.ask(ctx, fmt.Sprintf(shares, s.Selector), begin, end)
	if err != nil {
		return past, err
	}
	for _, one := range found {
		for at, v := range one.values {
			past.Shares = append(past.Shares, status.Share{Start: at.Add(-status.Step), Profile: one.labels["profile"], Variant: one.labels["variant"], VMs: v})
		}
	}
	if found, err = s.ask(ctx, fmt.Sprintf(prices, s.Selector), end, end); err != nil {
		return past, err
	}
	for _, one := range found {
		for _, v := range one.values {
			slots, _ := strconv.Atoi(one.labels["slots"])
			past.Prices = append(past.Prices, status.VMPrice{VM: one.labels["vm"], USD: v, Slots: slots})
		}
	}
	return past, nil
}

type series struct {
	labels map[string]string
	values map[time.Time]float64
}

func (s Server) ask(ctx context.Context, query string, start, end time.Time) ([]series, error) {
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
				Metric map[string]string `json:"metric"`
				Values [][2]any          `json:"values"` // seconds, and the number as text
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&reply); err != nil {
		return nil, fmt.Errorf("prometheus: status %d, and the answer is not JSON of its API", resp.StatusCode)
	}
	if reply.Status != "success" {
		return nil, fmt.Errorf("prometheus: status %d: %s", resp.StatusCode, reply.Error)
	}
	var all []series
	for _, result := range reply.Data.Result {
		values := map[time.Time]float64{}
		for _, pair := range result.Values {
			at, _ := pair[0].(float64)
			text, _ := pair[1].(string)
			if v, err := strconv.ParseFloat(text, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
				values[time.Unix(int64(at), 0).UTC()] = v
			}
		}
		all = append(all, series{result.Metric, values})
	}
	return all, nil
}

// Follow gives the history to add, now and every 10 minutes, until the context ends. While Prometheus does not answer it asks every
// minute, and nobody waits for it. It reports the first of several failures, and nil when Prometheus answers again.
func (s Server) Follow(ctx context.Context, add func(status.Past), report func(error)) {
	for works := true; ; {
		pause := askEvery
		call, cancel := context.WithTimeout(ctx, 30*time.Second)
		past, err := s.History(call, time.Now())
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
			add(past)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}
