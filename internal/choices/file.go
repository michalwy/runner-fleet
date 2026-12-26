package choices

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// File keeps the choices in one file, for a controller that always runs on the same machine.
type File struct{ Path string }

// Load is part of Store.
func (f File) Load(context.Context) (Choices, error) {
	b, err := os.ReadFile(f.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return Choices{Profiles: map[string]Choice{}}, nil
	}
	if err != nil {
		return Choices{}, err
	}
	var texts map[string]string
	if err := json.Unmarshal(b, &texts); err != nil {
		return Choices{}, fmt.Errorf("%s: %w", f.Path, err)
	}
	sum := sha256.Sum256(b)
	return Choices{decode(texts), hex.EncodeToString(sum[:])}, nil
}

// Save is part of Store. The file is always complete: a new one takes the place of the old one.
func (f File) Save(ctx context.Context, c Choices) error {
	old, err := f.Load(ctx)
	if err != nil {
		return err
	}
	if old.Revision != c.Revision {
		return ErrConflict
	}
	b, err := json.MarshalIndent(encode(c.Profiles), "", "  ")
	if err != nil {
		return err
	}
	t, err := os.CreateTemp(filepath.Dir(f.Path), ".choices-*")
	if err != nil {
		return err
	}
	defer os.Remove(t.Name()) // does nothing after the renaming
	_, err = t.Write(append(b, '\n'))
	if err = errors.Join(err, t.Sync(), t.Close()); err != nil {
		return err
	}
	return os.Rename(t.Name(), f.Path)
}
