package main

import (
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/michalwy/runner-fleet/internal/choices"
	"github.com/michalwy/runner-fleet/internal/config"
	"github.com/michalwy/runner-fleet/internal/policy"
)

// shortest is how long the password must be at least. It is the only thing between a person and the switch, and a cookie lets somebody try guesses without asking the controller.
const shortest = 12

// store returns where the chosen variants are kept. Another place needs a case here, a setting and a choices.Store.
func store(c *config.Choices) (choices.Store, error) {
	if c.Kubernetes != nil {
		return choices.InCluster(c.Kubernetes.ConfigMap)
	}
	return choices.File{Path: c.File.Path}, nil
}

// keep returns the keeper of the chosen variants and changed settings, or nil if the configuration has no place for them.
func keep(c *config.Config, changed func(), log *slog.Logger) (*choices.Keeper, error) {
	if c.Choices == nil {
		return nil, nil
	}
	s, err := store(c.Choices)
	if err != nil {
		return nil, err
	}
	variants := map[string]choices.Variants{}
	for name, p := range c.Profiles {
		if len(p.Variants) > 0 {
			variants[name] = choices.Variants{Default: p.DefaultVariant, Names: slices.Sorted(maps.Keys(p.Variants))}
		}
	}
	return choices.NewKeeper(s, choices.Rules{Variants: variants, Setting: c.Policy().Change}, changed, log), nil
}

// chosen returns the choices as the policy wants them.
func chosen(k *choices.Keeper) func() (map[string]policy.Choice, bool) {
	return func() (map[string]policy.Choice, bool) {
		all, known, _ := k.State()
		result := map[string]policy.Choice{}
		for profile, c := range all.Profiles {
			result[profile] = policy.Choice(c)
		}
		return result, known
	}
}

// changes returns the settings that a person changed. Before they are known, those of the configuration count.
func changes(k *choices.Keeper) func() map[string]string {
	return func() map[string]string {
		all, _, _ := k.State()
		return all.Settings
	}
}

func readPassword(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("status.password_file: %w", err)
	}
	password := strings.TrimRight(string(b), "\r\n")
	if len(password) < shortest {
		return "", fmt.Errorf("status.password_file: the password needs %d characters or more", shortest)
	}
	return password, nil
}
