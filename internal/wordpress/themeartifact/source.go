package themeartifact

import (
	"os"
	"slices"
	"strings"
	"unicode/utf8"
)

type SourceSnapshot struct {
	Version  string
	Manifest []File
	Sources  map[string]string
}

// Source reads the checked active generation through the configured store.
// Only explicitly permitted source files leave the local deployment boundary.
func (s Store) Source(approved []string) (SourceSnapshot, error) {
	var out SourceSnapshot
	if len(approved) < 1 || len(approved) > maxChanges {
		return out, ErrScope
	}
	err := s.locked(func(root *os.Root) error {
		active, err := current(root)
		if err != nil {
			return err
		}
		files, err := verifyVersion(root, active)
		if err != nil {
			return err
		}
		out.Version, out.Sources = active, make(map[string]string, len(approved))
		for path, body := range files {
			out.Manifest = append(out.Manifest, File{Path: path, Hash: Digest(body)})
		}
		slices.SortFunc(out.Manifest, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
		for _, path := range approved {
			body, ok := files[path]
			if !ok || !validChangePath(path) || !slices.Contains(s.Policy.Files, path) || len(body) > maxFileBytes || !utf8.Valid(body) {
				return ErrScope
			}
			out.Sources[path] = string(body)
		}
		return nil
	})
	return out, err
}
