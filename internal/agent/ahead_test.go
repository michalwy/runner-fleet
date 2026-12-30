package agent

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadAhead(t *testing.T) {
	root := t.TempDir()
	for name, size := range map[string]int{"/bin/big": 5<<20 + 1, "/bin/small": 10, "/bin/empty": 0, "/bin/libLLVM.so": 3 << 20, "/image/1/fs/deep/er": 2 << 20} {
		if err := os.MkdirAll(filepath.Dir(root+name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(root+name, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A link that leads nowhere, and one to a file that has been read.
	for name, to := range map[string]string{"/bin/broken": "nowhere", "/bin/again": "big"} {
		if err := os.Symlink(to, root+name); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	readAhead(root, []step{
		{"first", []string{"/bin/*", "/missing/*"}, 4, "libLLVM"},
		{"rest", []string{"/bin", "/image/*/fs"}, 2, ""},
	}, log)
	for _, want := range []string{"what=first files=3 mb=5", "what=rest files=2 mb=5"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
}

func TestReadAheadPatterns(t *testing.T) {
	for _, s := range steps {
		if s.readers < 1 {
			t.Errorf("%s: no readers", s.name)
		}
		for _, pattern := range s.paths {
			if _, err := filepath.Match(pattern, ""); err != nil {
				t.Errorf("%s: %s: %v", s.name, pattern, err)
			}
		}
	}
}
