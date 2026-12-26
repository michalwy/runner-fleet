package web_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/michalwy/runner-fleet/internal/status"
)

func TestMCP(t *testing.T) {
	for name, f := range map[string]func() status.Fleet{"busy": fleet, "empty": func() status.Fleet { return status.Fleet{} }} {
		t.Run(name, func(t *testing.T) {
			s := httptest.NewServer(server(f))
			defer s.Close()
			client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: s.URL + "/mcp"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			tools, err := session.ListTools(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, tool := range tools.Tools {
				if !tool.Annotations.ReadOnlyHint {
					t.Errorf("%s does not say that it only reads", tool.Name)
				}
			}
			call := func(tool string, args map[string]any) string {
				t.Helper()
				r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
				if err != nil || r.IsError {
					t.Fatalf("%s: %v, %+v", tool, err, r)
				}
				b, _ := json.Marshal(r.StructuredContent)
				return string(b)
			}
			state := call("get_fleet", nil)
			if name == "busy" && (!strings.Contains(state, `max_vms is 2`) || !strings.Contains(state, `"type":"n4d-standard-4"`)) {
				t.Errorf("the state lacks something: %s", state)
			}
			if lines := call("list_decisions", map[string]any{"text": "example-1a"}); strings.Count(lines, "create VM") != 1 || strings.Contains(lines, "lost") {
				t.Errorf("the lines of one VM: %s", lines)
			}
			if lines := call("list_decisions", map[string]any{"limit": 1}); strings.Count(lines, `"message"`) != 1 {
				t.Errorf("one line: %s", lines)
			}
		})
	}
}

func TestMCPRefusesOtherPages(t *testing.T) {
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", strings.NewReader("{}"))
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	server(fleet).ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("status %d", w.Code)
	}
}
