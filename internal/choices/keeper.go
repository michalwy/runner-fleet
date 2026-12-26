package choices

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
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

// Keeper knows the choices, also while the store does not answer, and is the only one who changes them.
type Keeper struct {
	store    Store
	variants map[string]Variants // by profile
	changed  func()
	log      *slog.Logger

	saving  sync.Mutex // one change after the other
	mu      sync.Mutex
	known   bool
	choices Choices
	trouble error // of the last call of the store
}

// NewKeeper returns a Keeper that knows nothing yet. It calls changed after every change; that function must not wait.
func NewKeeper(s Store, variants map[string]Variants, changed func(), log *slog.Logger) *Keeper {
	return &Keeper{store: s, variants: variants, changed: changed, log: log}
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
func (k *Keeper) State() (all map[string]Choice, known bool, trouble error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return maps.Clone(k.choices.Profiles), k.known, k.trouble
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
		k.log.Error("the chosen variants cannot be read; what was known last counts", "known", k.known, "error", err)
		return err
	}
	if !k.known || !maps.Equal(k.choices.Profiles, c.Profiles) {
		for _, profile := range slices.Sorted(maps.Keys(c.Profiles)) {
			if choice := c.Profiles[profile]; !slices.Contains(k.variants[profile].Names, choice.Variant) {
				k.log.Warn("a choice does not count, because the configuration has no such variant", "profile", profile, "choice", choice.String())
			} else if k.choices.Profiles[profile] != choice {
				k.log.Info("chosen variant read", "profile", profile, "choice", choice.String())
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
	v := k.variants[profile]
	if !slices.Contains(v.Names, variant) {
		return fmt.Errorf("there is no variant %q of %q", variant, profile)
	}
	if left := time.Until(until); !until.IsZero() && (left <= 0 || left > longest) {
		return fmt.Errorf("the end must be in the next %d days", int(longest.Hours()/24))
	}
	k.saving.Lock()
	defer k.saving.Unlock()
	if _, known, _ := k.State(); !known {
		if err := k.load(ctx); err != nil {
			return err
		}
	}
	k.mu.Lock()
	next := Choices{Profiles: maps.Clone(k.choices.Profiles), Revision: k.choices.Revision}
	k.mu.Unlock()
	if next.Profiles == nil {
		next.Profiles = map[string]Choice{}
	}
	old, chosen := next.Profiles[profile], Choice{variant, until.UTC().Truncate(time.Second)}
	next.Profiles[profile] = chosen
	if old.Variant == "" {
		old.Variant = v.Default
	}
	if variant == v.Default {
		chosen.Until = time.Time{}
		delete(next.Profiles, profile) // so it follows the configuration if the default changes there
	}
	if err := k.store.Save(ctx, next); err != nil {
		k.log.Error("variant not switched", "profile", profile, "to", chosen.String(), "error", err)
		if errors.Is(err, ErrConflict) {
			_ = k.load(ctx)
		}
		return err
	}
	k.log.Info("variant switched", "profile", profile, "from", old.String(), "to", chosen.String())
	k.mu.Lock()
	k.choices = next
	k.mu.Unlock()
	k.changed()
	_ = k.load(ctx) // for the new revision
	return nil
}
