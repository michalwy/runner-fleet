package web_test

import (
	"strings"
	"testing"

	"github.com/michalwy/runner-fleet/internal/status"
	"github.com/michalwy/runner-fleet/internal/web"
)

// The title of each page that renews itself says how many jobs run and wait.
func TestTitle(t *testing.T) {
	f, log := full()
	h := web.New(func() status.Fleet { return f }, log, "test")
	h.Past = &past{}
	want := func(what, short string) {
		t.Helper()
		for path, name := range map[string]string{"/": "", "/jobs": "Jobs · ", "/statistics": "Statistics · "} {
			if _, page := get(t, h, path); !strings.Contains(page, "<title>"+short+name+f.Name+" · runner-fleet</title>") {
				_, page, _ = strings.Cut(page, "<title>")
				page, _, _ = strings.Cut(page, "</title>")
				t.Errorf("%s, %s: the title is %q", what, path, page)
			}
		}
	}
	want("busy", "►22 ○9 · ")
	f.Clouds = []status.Cloud{{Name: "aws", Problem: "no token"}}
	want("a cloud is silent", "▲ ►22 ○9 · ")
	f.Clouds, f.Queues, f.Current, f.VMs = nil, nil, nil, nil
	want("nothing to do", "idle · ")
	f.Active, f.Starting = false, true
	want("just started", "")
}
