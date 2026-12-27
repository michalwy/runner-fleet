package choices_test

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/michalwy/runner-fleet/internal/choices"
)

// broken is a store that can be out of reach.
type broken struct {
	choices.Store
	down atomic.Bool
}

var errDown = errors.New("out of reach")

func (b *broken) Load(ctx context.Context) (choices.Choices, error) {
	if b.down.Load() {
		return choices.Choices{}, errDown
	}
	return b.Store.Load(ctx)
}

func (b *broken) Save(ctx context.Context, c choices.Choices) error {
	if b.down.Load() {
		return errDown
	}
	return b.Store.Save(ctx, c)
}

func TestKeeper(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &broken{Store: choices.File{Path: filepath.Join(t.TempDir(), "choices.json")}}
		s.down.Store(true)
		rules := choices.Rules{Variants: map[string]choices.Variants{"fleet": {Default: "cheap", Names: []string{"cheap", "fast"}}}, Setting: setting}
		var changes atomic.Int32
		start := func() *choices.Keeper {
			k := choices.NewKeeper(s, rules, func() { changes.Add(1) }, slog.New(slog.DiscardHandler))
			go k.Run(t.Context())
			synctest.Wait()
			return k
		}
		want := func(k *choices.Keeper, text string) {
			t.Helper()
			all, known, _ := k.State()
			if !known || all.Profiles["fleet"].String() != text {
				t.Errorf("%q, known %v, want %q", all.Profiles["fleet"], known, text)
			}
		}
		k := start()
		if _, known, trouble := k.State(); known || trouble == nil {
			t.Errorf("known %v, trouble %v without an answer", known, trouble)
		}
		if err := k.Switch(t.Context(), "fleet", "fast", time.Time{}); err == nil {
			t.Error("switched without a store")
		}
		s.down.Store(false)
		time.Sleep(time.Minute)
		synctest.Wait()
		want(k, "")

		for _, bad := range []struct {
			profile, variant string
			until            time.Time
		}{
			{"fleet", "slow", time.Time{}},
			{"other", "fast", time.Time{}},
			{"fleet", "fast", time.Now().Add(-time.Second)},
			{"fleet", "fast", time.Now().Add(31 * 24 * time.Hour)},
		} {
			if err := k.Switch(t.Context(), bad.profile, bad.variant, bad.until); err == nil {
				t.Errorf("switched to %+v", bad)
			}
		}
		before := changes.Load()
		until := time.Now().Add(4 * time.Hour)
		if err := k.Switch(t.Context(), "fleet", "fast", until); err != nil {
			t.Fatal(err)
		}
		if changes.Load() == before {
			t.Error("nobody heard of the change")
		}
		text := "fast until " + until.UTC().Format(time.RFC3339)
		want(k, text)

		other := start() // a restart, or a second controller
		want(other, text)
		s.down.Store(true)
		if err := k.Switch(t.Context(), "fleet", "cheap", time.Time{}); err == nil {
			t.Error("switched without saving")
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait() // both read now too, and must have done it before the next change
		want(k, text)
		s.down.Store(false)
		if err := k.Switch(t.Context(), "fleet", "cheap", time.Time{}); err != nil {
			t.Fatal(err)
		}
		want(k, "")
		if err := other.Switch(t.Context(), "fleet", "fast", time.Time{}); !errors.Is(err, choices.ErrConflict) {
			t.Errorf("the other one has not seen the last change: %v", err)
		}
		want(other, "")
		if err := other.Switch(t.Context(), "fleet", "fast", time.Time{}); err != nil {
			t.Error(err)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		want(k, "fast")
	})
}

// setting knows one setting, which is 5 in the configuration.
func setting(name, value string) (string, error) {
	switch {
	case name != "limits.size":
		return "", errors.New("no such setting")
	case value == "5":
		return "", nil
	case len(value) != 1:
		return "", errors.New("too long")
	}
	return value, nil
}

func TestSettings(t *testing.T) {
	s := &broken{Store: choices.File{Path: filepath.Join(t.TempDir(), "choices.json")}}
	if err := s.Save(t.Context(), choices.Choices{
		Profiles: map[string]choices.Choice{"fleet": {Variant: "fast"}}, Settings: map[string]string{"limits.old": "1"},
	}); err != nil {
		t.Fatal(err)
	}
	k := choices.NewKeeper(s, choices.Rules{Setting: setting}, func() {}, slog.New(slog.DiscardHandler))
	want := func(old, size string) {
		t.Helper()
		all, _, _ := k.State()
		stored, err := s.Store.Load(t.Context())
		if err != nil || !maps.Equal(all.Settings, stored.Settings) {
			t.Errorf("known are %v, and stored are %v, %v", all.Settings, stored.Settings, err)
		}
		if all.Settings["limits.old"] != old || all.Settings["limits.size"] != size || all.Profiles["fleet"].Variant != "fast" {
			t.Errorf("%+v, want %q and %q", all, old, size)
		}
	}
	set := func(values map[string]string, works bool) {
		t.Helper()
		if err := k.Set(t.Context(), values); (err == nil) != works {
			t.Errorf("%v: %v", values, err)
		}
	}
	set(map[string]string{"limits.size": "7"}, true)
	want("1", "7")
	set(map[string]string{"limits.size": "10"}, false)
	set(map[string]string{"limits.size": "8", "limits.other": "1"}, false) // all or none
	want("1", "7")
	s.down.Store(true)
	set(map[string]string{"limits.size": "8"}, false)
	s.down.Store(false)
	want("1", "7")
	set(map[string]string{"limits.size": "5"}, true) // as in the configuration, so it follows it from now on
	want("1", "")
	set(map[string]string{"limits.size": "6"}, true)
	set(map[string]string{"limits.size": "", "limits.old": ""}, true)
	want("", "")
}
