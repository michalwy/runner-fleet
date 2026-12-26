package prometheus

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/status"
)

var noon = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func matrix(pairs ...any) string {
	var values []string
	for i := 0; i < len(pairs); i += 2 {
		values = append(values, fmt.Sprintf(`[%d,"%v"]`, pairs[i].(time.Time).Unix(), pairs[i+1]))
	}
	return `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[` + strings.Join(values, ",") + `]}]}}`
}

func TestHistory(t *testing.T) {
	const nothing = `{"status":"success","data":{"resultType":"matrix","result":[]}}`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, begin := r.URL.Query().Get("query"), noon.Add(time.Minute-24*time.Hour)
		if strings.Contains(q, "vm_price") {
			begin = noon
		}
		if r.URL.Path != "/prefix/api/v1/query_range" || r.FormValue("step") != "60" || r.FormValue("end") != fmt.Sprint(noon.Unix()) ||
			r.FormValue("start") != fmt.Sprint(begin.Unix()) || !strings.Contains(q, `job="fleet"`) {
			t.Errorf("a wrong question: %s", r.URL)
		}
		answer := nothing
		switch {
		case strings.Contains(q, "by (profile, variant)"):
			answer = strings.Replace(matrix(noon, 1.5), `"metric":{}`, `"metric":{"profile":"fleet","variant":"fast"}`, 1)
		case strings.Contains(q, "runner_fleet_vm_price_usd_per_hour{"):
			answer = strings.Replace(matrix(noon, 0.12), `"metric":{}`, `"metric":{"vm":"fleet-1","slots":"4"}`, 1)
		case strings.Contains(q, "runner_fleet_vms{"):
			answer = matrix(noon.Add(-20*time.Minute), 3, noon, 5)
		case strings.Contains(q, "waiting"):
			answer = matrix(noon.Add(-20*time.Minute), "NaN", noon, 2)
		case strings.Contains(q, "vm_hours"):
			answer = matrix(noon, 1.5)
		}
		fmt.Fprint(w, answer)
	}))
	defer s.Close()
	past, err := Server{s.URL + "/prefix/", `job="fleet"`, s.Client()}.History(t.Context(), noon.Add(30*time.Second))
	want := []status.Point{
		{Start: noon.Add(-21 * time.Minute), VMs: 3},
		{Start: noon.Add(-time.Minute), VMs: 5, Waiting: 2, VMHours: 1.5},
	}
	if err != nil || !reflect.DeepEqual(past.Points, want) {
		t.Errorf("got %+v, %v", past.Points, err)
	}
	if want := []status.Share{{Start: noon.Add(-time.Minute), Profile: "fleet", Variant: "fast", VMs: 1.5}}; !reflect.DeepEqual(past.Shares, want) {
		t.Errorf("variants: %+v", past.Shares)
	}
	if want := []status.VMPrice{{VM: "fleet-1", USD: 0.12, Slots: 4}}; !reflect.DeepEqual(past.Prices, want) {
		t.Errorf("prices: %+v", past.Prices)
	}
}

func TestErrors(t *testing.T) {
	answer, code := "", 200
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		fmt.Fprint(w, answer)
	}))
	for _, test := range []struct {
		code         int
		answer, want string
	}{
		{400, `{"status":"error","errorType":"bad_data","error":"parse error"}`, "status 400: parse error"},
		{502, "<html>", "status 502"},
		{200, "<html>a page to sign in</html>", "not JSON"},
	} {
		code, answer = test.code, test.answer
		if _, err := (Server{s.URL, "", s.Client()}).History(t.Context(), noon); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v", test.answer, err)
		}
	}
	s.Close()
	if _, err := (Server{s.URL, "", s.Client()}).History(t.Context(), noon); err == nil || strings.Contains(err.Error(), "query=") {
		t.Errorf("no server: %v", err)
	}
}

type transport func() (*http.Response, error)

func (f transport) RoundTrip(*http.Request) (*http.Response, error) { return f() }

func TestFollow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		begin := time.Now()
		client := &http.Client{Transport: transport(func() (*http.Response, error) {
			if time.Since(begin) < 150*time.Second {
				return nil, errors.New("no route")
			}
			w := httptest.NewRecorder()
			fmt.Fprint(w, matrix(time.Now(), 1))
			return w.Result(), nil
		})}
		var added []time.Duration
		var reports []error
		done := make(chan struct{})
		ctx, stop := context.WithCancel(t.Context())
		go func() {
			defer close(done)
			Server{"http://prometheus", "", client}.Follow(ctx, func(status.Past) { added = append(added, time.Since(begin)) },
				func(err error) { reports = append(reports, err) })
		}()
		time.Sleep(20 * time.Minute)
		stop()
		<-done
		if want := []time.Duration{3 * time.Minute, 13 * time.Minute}; !reflect.DeepEqual(added, want) {
			t.Errorf("history at %v, want %v", added, want)
		}
		if len(reports) != 2 || reports[0] == nil || reports[1] != nil {
			t.Errorf("reports: %v", reports)
		}
	})
}
