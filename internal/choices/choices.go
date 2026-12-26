// Package choices keeps what a person chose on the status page: the active variant of each profile, and settings that differ from the
// configuration. Everything else about the fleet is in the configuration, in the cloud or at GitHub.
package choices

import (
	"context"
	"errors"
	"strings"
	"time"
)

// Store is the place where the choices are kept. It decides nothing: whether a variant exists and when a choice ends is not its
// business.
type Store interface {
	// Load reads all choices. It is no error if nothing was ever saved.
	Load(ctx context.Context) (Choices, error)
	// Save replaces all choices. It fails with ErrConflict if somebody else changed them since the Load that they come from.
	Save(ctx context.Context, c Choices) error
}

// ErrConflict means that the choices are not those any more that were loaded.
var ErrConflict = errors.New("somebody else has changed the choices")

// Choices are those of all profiles, and the changed settings.
type Choices struct {
	Profiles map[string]Choice // a profile that is missing uses its default variant
	Settings map[string]string // a setting that is missing is as in the configuration
	Revision string            // of the store, for ErrConflict; without meaning for everybody else
}

// Choice is the variant of one profile.
type Choice struct {
	Variant string
	Until   time.Time // zero: until somebody changes it
}

const (
	until = " until "
	// setting begins the keys of settings. No profile can have such a name. Versions that do not know settings warn and leave them alone.
	setting = "setting."
)

// String is how every store writes a choice, so that a person can read and write it: "fast" or "fast until 2026-12-01T18:00:00Z".
func (c Choice) String() string {
	if c.Until.IsZero() {
		return c.Variant
	}
	return c.Variant + until + c.Until.UTC().Format(time.RFC3339)
}

// parse reads what String wrote. Anything else becomes the name of a variant that does not exist, and is treated and reported as such.
func parse(text string) Choice {
	text = strings.TrimSpace(text)
	if variant, end, ok := strings.Cut(text, until); ok {
		if t, err := time.Parse(time.RFC3339, end); err == nil {
			return Choice{variant, t.UTC()}
		}
	}
	return Choice{Variant: text}
}

func decode(texts map[string]string, revision string) Choices {
	c := Choices{map[string]Choice{}, map[string]string{}, revision}
	for key, text := range texts {
		if name, ok := strings.CutPrefix(key, setting); ok {
			c.Settings[name] = strings.TrimSpace(text)
		} else {
			c.Profiles[key] = parse(text)
		}
	}
	return c
}

func encode(c Choices) map[string]string {
	texts := map[string]string{}
	for profile, choice := range c.Profiles {
		texts[profile] = choice.String()
	}
	for name, text := range c.Settings {
		texts[setting+name] = text
	}
	return texts
}
