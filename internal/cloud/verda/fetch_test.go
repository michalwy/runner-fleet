package verda_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/pretend"
)

// TestFetch runs the function with which a VM downloads the bundle, with a real curl.
func TestFetch(t *testing.T) {
	install, err := os.ReadFile("../../../images/vm/bundle-install.sh")
	if err != nil {
		t.Fatal(err)
	}
	var script string
	synctest.Test(t, func(t *testing.T) {
		w := pretend.NewWorld(t, nil)
		create(t, provider(w), spec("example-1"))
		script, _ = w.Verda.All()[0].Body["startup_script"].(string)
	})
	function := regexp.MustCompile(`(?s)\nfetch\(\) \{\n.*?\n\}\n`)
	fetch := function.FindString(script)
	if fetch == "" || fetch != function.FindString(string(install)) {
		t.Fatal("the start script and the bundle do not have the same function")
	}

	content := bytes.Repeat([]byte("0123456789abcdef"), 1<<16)
	const part = 300000
	for name, c := range map[string]struct {
		ranges, hangs bool
		refused       int // answers with an error after the first one
		asked         []string
	}{
		"it hangs, and the next one goes on":  {true, true, 0, []string{"", "bytes=300000-"}},
		"it breaks, and the next one goes on": {true, false, 0, []string{"", "bytes=300000-"}},
		"it breaks and is refused then":       {true, false, 1, []string{"", "bytes=300000-", ""}},
		"the server knows no ranges":          {false, false, 0, []string{"", "bytes=300000-", ""}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var asked []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				asked = append(asked, r.Header.Get("Range"))
				n := len(asked)
				mu.Unlock()
				switch {
				case n == 1:
					w.Header().Set("Content-Length", "1048576")
					_, _ = w.Write(content[:part])
					_ = http.NewResponseController(w).Flush()
					if c.hangs {
						<-r.Context().Done()
					}
				case n <= 1+c.refused:
					w.WriteHeader(http.StatusServiceUnavailable)
				case c.ranges:
					http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(content))
				default:
					_, _ = w.Write(content)
				}
			}))
			defer server.Close()
			file := filepath.Join(t.TempDir(), "file")
			began := time.Now()
			call := exec.CommandContext(t.Context(), "bash", "-c", "set -euo pipefail"+fetch+`fetch "$1" "$2"`, "bash", server.URL, file) //nolint:gosec // our own
			if out, err := call.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if took := time.Since(began); took > 20*time.Second {
				t.Errorf("it took %s", took)
			}
			if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, content) { //nolint:gosec // our own
				t.Errorf("%d bytes, %v", len(got), err)
			}
			if !slices.Equal(asked, c.asked) {
				t.Errorf("asked for %q, want %q", asked, c.asked)
			}
		})
	}
}
