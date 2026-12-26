// Package choices keeps what a person chose on the status page: the active variant of each profile. Everything else about the fleet is
// in the configuration, in the cloud or at GitHub.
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

// Choices are those of all profiles.
type Choices struct {
	Profiles map[string]Choice // a profile that is missing uses its default variant
	Revision string            // of the store, for ErrConflict; without meaning for everybody else
}

// Choice is the variant of one profile.
type Choice struct {
	Variant string
	Until   time.Time // zero: until somebody changes it
}

const until = " until "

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

func decode(texts map[string]string) map[string]Choice {
	all := map[string]Choice{}
	for profile, text := range texts {
		all[profile] = parse(text)
	}
	return all
}

func encode(all map[string]Choice) map[string]string {
	texts := map[string]string{}
	for profile, c := range all {
		texts[profile] = c.String()
	}
	return texts
}
