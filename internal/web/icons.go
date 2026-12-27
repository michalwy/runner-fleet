package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"unicode"

	"github.com/michalwy/runner-fleet/internal/config"
)

// largest is what the file of an icon may have. It is shown 16 pixels wide.
const largest = 200 << 10

// Icon stands for a place outside the fleet: a text or a picture.
type Icon struct {
	Text string

	kind string
	data []byte
	mark string // changes with the picture
}

// Picture tells whether it is one.
func (i Icon) Picture() bool { return len(i.data) > 0 }

// Link is the address of the picture. It changes with the picture, so a browser can keep it.
func (i Icon) Link(place string) string {
	return "icon?" + url.Values{"place": {place}, "v": {i.mark}}.Encode()
}

// Plain tells whether the text brings its own colours, like an emoji.
func (i Icon) Plain() bool {
	return i.Text != "" && !strings.ContainsFunc(i.Text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
}

// Icons reads those that the configuration has. An icon that cannot be read is no reason to stop: the place gets its first letter.
func Icons(places []config.Place, log *slog.Logger) map[string]Icon {
	all := map[string]Icon{}
	for _, p := range places {
		if p.Icon != "" {
			all[p.Name] = Icon{Text: p.Icon}
		}
		if p.IconFile == "" {
			continue
		}
		icon, err := readIcon(p.IconFile)
		if err != nil {
			log.Warn("the icon of a place outside the fleet cannot be shown; it gets its first letter", "place", p.Name, "error", err)
			continue
		}
		all[p.Name] = icon
	}
	return all
}

func readIcon(file string) (Icon, error) {
	f, err := os.Open(file) //nolint:gosec // the configuration names it
	if err != nil {
		return Icon{}, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, largest+1))
	if err != nil {
		return Icon{}, err
	}
	if len(data) > largest {
		return Icon{}, fmt.Errorf("%s has more than %d KB", file, largest>>10)
	}
	kind := http.DetectContentType(data)
	switch {
	case kind == "image/png", kind == "image/webp":
	case bytes.Contains(data, []byte("<svg")):
		kind = "image/svg+xml"
	default:
		return Icon{}, errors.New(file + " is no SVG, PNG or WebP picture")
	}
	sum := sha256.Sum256(data)
	return Icon{kind: kind, data: data, mark: base64.RawURLEncoding.EncodeToString(sum[:6])}, nil
}

// icon answers with a picture. In a page a picture cannot run a script or load anything. This policy says the same to a browser that opens it alone.
func (s *Server) icon(w http.ResponseWriter, r *http.Request) {
	i := s.Icons[r.FormValue("place")]
	if !i.Picture() {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; sandbox")
	h.Set("Content-Type", i.kind)
	if r.FormValue("v") == i.mark {
		h.Set("Cache-Control", "private, max-age=604800, immutable")
	}
	_, _ = w.Write(i.data)
}
