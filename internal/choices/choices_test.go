package choices_test

import (
	"errors"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/michalwy/runner-fleet/internal/choices"
	"github.com/michalwy/runner-fleet/internal/pretend"
)

func configMap(t *testing.T, k *pretend.Kubernetes) *choices.ConfigMap {
	s := httptest.NewServer(k.Handler())
	t.Cleanup(s.Close)
	return &choices.ConfigMap{
		Name: "runner-fleet-choices", Namespace: "ci", URL: s.URL, Client: s.Client(), Token: func() (string, error) { return pretend.Token, nil },
	}
}

// Every store must pass this.
func TestStores(t *testing.T) {
	for name, s := range map[string]choices.Store{
		"file":       choices.File{Path: filepath.Join(t.TempDir(), "choices.json")},
		"config map": configMap(t, pretend.NewKubernetes()),
	} {
		t.Run(name, func(t *testing.T) {
			load := func() choices.Choices {
				t.Helper()
				c, err := s.Load(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				return c
			}
			empty := load()
			if len(empty.Profiles) != 0 {
				t.Errorf("before the first choice: %+v", empty)
			}
			first := map[string]choices.Choice{
				"fleet":         {Variant: "fast", Until: time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC)},
				"fleet-release": {Variant: "large"},
			}
			settings := map[string]string{"limits.size": "3", "profiles.fleet.idle_timeout": "2m"}
			if err := s.Save(t.Context(), choices.Choices{Profiles: first, Settings: settings, Revision: empty.Revision}); err != nil {
				t.Fatal(err)
			}
			saved := load()
			if !maps.Equal(saved.Profiles, first) || !maps.Equal(saved.Settings, settings) {
				t.Errorf("saved %+v and %v, loaded %+v", first, settings, saved)
			}
			if err := s.Save(t.Context(), empty); !errors.Is(err, choices.ErrConflict) {
				t.Errorf("saving over a choice that was not seen: %v", err)
			}
			second := map[string]choices.Choice{"fleet": {Variant: "cheap"}}
			if err := s.Save(t.Context(), choices.Choices{Profiles: second, Revision: saved.Revision}); err != nil {
				t.Fatal(err)
			}
			if err := s.Save(t.Context(), saved); !errors.Is(err, choices.ErrConflict) {
				t.Errorf("saving over a newer choice: %v", err)
			}
			if last := load(); !maps.Equal(last.Profiles, second) || len(last.Settings) > 0 {
				t.Errorf("at the end: %+v", last)
			}
		})
	}
}

func TestConfigMapKeepsTheRest(t *testing.T) {
	k := pretend.NewKubernetes()
	k.NoCreate = true
	s := configMap(t, k)
	if err := s.Save(t.Context(), choices.Choices{}); err == nil || !strings.Contains(err.Error(), "may not create") {
		t.Errorf("without the permission to create it: %v", err)
	}
	k.Put(s.Name, map[string]string{"app": "example"}, nil)
	c, err := s.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	c.Profiles["fleet"] = choices.Choice{Variant: "fast"}
	if err := s.Save(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if labels := k.Get(s.Name)["metadata"].(map[string]any)["labels"].(map[string]any); labels["app"] != "example" {
		t.Errorf("labels %v", labels)
	}
}

// A person may write into the store too.
func TestWrittenByHand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "choices.json")
	if err := os.WriteFile(path, []byte(`{"a": " fast\n", "b": "fast until tomorrow", "setting.profiles.a.idle_timeout": " 2m\n"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := choices.File{Path: path}.Load(t.Context())
	want := map[string]choices.Choice{"a": {Variant: "fast"}, "b": {Variant: "fast until tomorrow"}}
	if err != nil || !maps.Equal(c.Profiles, want) || !maps.Equal(c.Settings, map[string]string{"profiles.a.idle_timeout": "2m"}) {
		t.Errorf("%+v, %v", c, err)
	}
}
