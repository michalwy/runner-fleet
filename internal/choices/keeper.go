package choices

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	loadEvery = time.Minute
	// longest is how far away the end of a choice may be. Who wants longer chooses without an end.
	longest = 30 * 24 * time.Hour
)

// Variants are what can be chosen for one profile.
type Variants struct {
	Default string
	Names   []string
}

// Rules are what can be chosen.
type Rules struct {
	Variants map[string]Variants // by profile
	// Setting checks the new value of a setting and returns how it is written, or nothing if it is what the configuration says.
	Setting func(name, value string) (string, error)
}

// Keeper knows the choices, also while the store does not answer, and is the only one who changes them.
type Keeper struct {
	store   Store
	rules   Rules
	changed func()
	log     *slog.Logger

	saving  sync.Mutex // one change after the other
	mu      sync.Mutex
	known   bool
	choices Choices
	trouble error // of the last call of the store
}

// NewKeeper returns a Keeper that knows nothing yet. It calls changed after every change; that function must not wait.
func NewKeeper(s Store, rules Rules, changed func(), log *slog.Logger) *Keeper {
	return &Keeper{store: s, rules: rules, changed: changed, log: log}
}

// Run reads the store now and then again and again, because a person or another controller may write into it too.
func (k *Keeper) Run(ctx context.Context) {
	tick := time.NewTicker(loadEvery)
	defer tick.Stop()
	for {
		k.saving.Lock()
		_ = k.load(ctx) // it is in the log
		k.saving.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// State returns the choices. They are not known before the store has answered once.
func (k *Keeper) State() (all Choices, known bool, trouble error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.choices.clone(), k.known, k.trouble
}

func (c Choices) clone() Choices {
	next := Choices{map[string]Choice{}, map[string]string{}, c.Revision}
	maps.Copy(next.Profiles, c.Profiles)
	maps.Copy(next.Settings, c.Settings)
	return next
}

func (k *Keeper) load(ctx context.Context) error {
	c, err := k.store.Load(ctx)
	k.mu.Lock()
	defer k.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	k.trouble = err
	if err != nil {
		k.log.Error("the chosen variants and settings cannot be read; what was known last counts", "known", k.known, "error", err)
		return err
	}
	if !k.known || !maps.Equal(k.choices.Profiles, c.Profiles) || !maps.Equal(k.choices.Settings, c.Settings) {
		for _, profile := range slices.Sorted(maps.Keys(c.Profiles)) {
			if choice := c.Profiles[profile]; !slices.Contains(k.rules.Variants[profile].Names, choice.Variant) {
				k.log.Warn("a choice does not count, because the configuration has no such variant", "profile", profile, "choice", choice.String())
			} else if k.choices.Profiles[profile] != choice {
				k.log.Info("chosen variant read", "profile", profile, "choice", choice.String())
			}
		}
		for _, name := range slices.Sorted(maps.Keys(c.Settings)) {
			if _, err := k.rules.Setting(name, c.Settings[name]); err != nil {
				k.log.Warn("a changed setting does not count", "setting", name, "value", c.Settings[name], "error", err)
			} else if k.choices.Settings[name] != c.Settings[name] {
				k.log.Info("changed setting read", "setting", name, "value", c.Settings[name])
			}
		}
		defer k.changed()
	}
	k.choices, k.known = c, true
	return nil
}

// Switch chooses a variant, until a time or, with zero, until somebody changes it. It saves first: after an error nothing has changed,
// as far as is known.
func (k *Keeper) Switch(ctx context.Context, profile, variant string, until time.Time) error {
	v := k.rules.Variants[profile]
	if !slices.Contains(v.Names, variant) {
		return fmt.Errorf("there is no variant %q of %q", variant, profile)
	}
	if left := time.Until(until); !until.IsZero() && (left <= 0 || left > longest) {
		return fmt.Errorf("the end must be in the next %d days", int(longest.Hours()/24))
	}
	var old Choice
	chosen := Choice{variant, until.UTC().Truncate(time.Second)}
	err := k.change(ctx, func(next Choices) {
		old = next.Profiles[profile]
		next.Profiles[profile] = chosen
		if old.Variant == "" {
			old.Variant = v.Default
		}
		if variant == v.Default {
			chosen.Until = time.Time{}
			delete(next.Profiles, profile) // so it follows the configuration if the default changes there
		}
	})
	if err != nil {
		k.log.Error("variant not switched", "profile", profile, "to", chosen.String(), "error", err)
		return err
	}
	k.log.Info("variant switched", "profile", profile, "from", old.String(), "to", chosen.String())
	return nil
}

// Set changes settings, all or none. An empty value, or that of the configuration, goes back to the configuration.
func (k *Keeper) Set(ctx context.Context, values map[string]string) error {
	names := slices.Sorted(maps.Keys(values))
	normal := map[string]string{}
	for _, name := range names {
		if values[name] == "" {
			continue // also the way to get rid of one that the configuration does not have any more
		}
		text, err := k.rules.Setting(name, values[name])
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		normal[name] = text
	}
	var old map[string]string
	err := k.change(ctx, func(next Choices) {
		old = maps.Clone(next.Settings)
		for _, name := range names {
			if normal[name] == "" {
				delete(next.Settings, name)
			} else {
				next.Settings[name] = normal[name]
			}
		}
	})
	if err != nil {
		k.log.Error("settings not changed", "settings", strings.Join(names, ", "), "error", err)
		return err
	}
	const file = "as in the configuration"
	for _, name := range names {
		if from, to := cmp.Or(old[name], file), cmp.Or(normal[name], file); from != to {
			k.log.Info("setting changed", "setting", name, "from", from, "to", to)
		}
	}
	return nil
}

// change saves what edit makes of the choices, and only then lets it count.
func (k *Keeper) change(ctx context.Context, edit func(Choices)) error {
	k.saving.Lock()
	defer k.saving.Unlock()
	next, known, _ := k.State()
	if !known {
		if err := k.load(ctx); err != nil {
			return err
		}
		next, _, _ = k.State()
	}
	edit(next)
	if err := k.store.Save(ctx, next); err != nil {
		if errors.Is(err, ErrConflict) {
			_ = k.load(ctx)
		}
		return err
	}
	k.mu.Lock()
	k.choices = next
	k.mu.Unlock()
	k.changed()
	_ = k.load(ctx) // for the new revision
	return nil
}
