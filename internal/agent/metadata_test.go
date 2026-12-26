package agent

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The VM image can be older than the controller, or newer: docs/design.md, "Earlier versions".
func TestOrdersOfOtherVersions(t *testing.T) {
	for name, text := range map[string]string{
		"newer": `{"seq": 7, "new": {"a": 1}, "limits": {"memory": 1024, "new": 1}, "runners": [{"name": "r", "repository": "example/app", "id": 1, "config": "c", "new": "b"}]}`,
		"first": `{"seq": 7, "limits": {"memory": 1024}, "runners": [{"name": "r", "id": 1, "config": "c"}]}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, text) }))
		o, err := NewGoogle(server.URL, server.Client()).Orders(t.Context())
		server.Close()
		if err != nil || o.Seq != 7 || o.Limits.Memory != 1024 || len(o.Runners) != 1 || o.Runners[0].Name != "r" || o.Runners[0].Config != "c" {
			t.Errorf("%s: %+v, %v", name, o, err)
		}
	}
}
