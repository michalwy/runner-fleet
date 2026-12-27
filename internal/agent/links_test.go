package agent_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/agent"
	"github.com/michalwy/runner-fleet/internal/cloud"
)

func TestLinksFile(t *testing.T) {
	for _, bad := range []string{"", "{}", `{"orders":"https://example.com/"}`} {
		if _, err := agent.NewLinks([]byte(bad), http.DefaultClient); err == nil {
			t.Errorf("no error for %q", bad)
		}
	}
}

// TestSimpleStore: a store that knows no If-None-Match gives the same orders again and again, and they count once.
func TestSimpleStore(t *testing.T) {
	answers := []string{`{"seq":1}`, `{"seq":1}`, `{"seq":2}`}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(answers[0]))
		if len(answers) > 1 {
			answers = answers[1:]
		}
	}))
	defer server.Close()
	links, err := agent.NewLinks([]byte(`{"orders":"`+server.URL+`/orders","report":"`+server.URL+`/report"}`), server.Client())
	if err != nil {
		t.Fatal(err)
	}
	for want := int64(1); want <= 2; want++ {
		if o, err := links.Orders(t.Context()); err != nil || int64(o.Seq) != want {
			t.Errorf("orders %+v, %v; want %d", o, err, want)
		}
	}
}

// TestLinksStaySecret: whoever has a link can use it, and errors go into the log.
func TestLinksStaySecret(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	client := &http.Client{Timeout: time.Second}
	for _, address := range []string{server.URL, "http://127.0.0.1:1", "http://a b"} {
		links, err := agent.NewLinks([]byte(`{"orders":"`+address+`/?very-secret","report":"`+address+`/?very-secret"}`), client)
		if err != nil {
			t.Fatal(err)
		}
		_, err = links.Orders(t.Context())
		if other := links.Report(t.Context(), cloud.Report{}); err == nil || other == nil || strings.Contains(err.Error()+other.Error(), "very-secret") {
			t.Errorf("%v, %v", err, other)
		}
	}
	server.Close()
}
