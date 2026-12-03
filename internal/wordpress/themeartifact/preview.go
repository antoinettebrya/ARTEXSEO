package themeartifact

import (
	"os"
	"path/filepath"
	"slices"
	"unicode/utf8"
)

type PreviewGeneration struct {
	Source    string
	Target    string
	Directory string
}

// PreparePreview builds the candidate generation without setting the active
// pointer or creating a receipt. Only a separate verified Apply can activate it.
func (s Store) PreparePreview(source, target string, changes []Change) (PreviewGeneration, error) {
	var result PreviewGeneration
	if !validDigest(source) || !validDigest(target) || source == target || len(changes) == 0 || len(changes) > maxChanges {
		return result, ErrIdentity
	}
	previous, total := "", 0
	for _, item := range changes {
		total += len(item.Data)
		if item.Path <= previous || !validChangePath(item.Path) || !slices.Contains(s.Policy.Files, item.Path) ||
			!validDigest(item.Before) || item.After != Digest(item.Data) || len(item.Data) == 0 || len(item.Data) > maxFileBytes ||
			total > maxBodyBytes || !utf8.Valid(item.Data) {
			return result, ErrScope
		}
		previous = item.Path
	}
	err := s.locked(func(root *os.Root) error {
		active, err := current(root)
		if err != nil {
			return err
		}
		if active != source {
			return ErrConflict
		}
		files, err := verifyVersion(root, source)
		if err != nil {
			return err
		}
		for _, item := range changes {
			if before, ok := files[item.Path]; !ok || Digest(before) != item.Before {
				return ErrConflict
			}
			files[item.Path] = item.Data
		}
		computed, err := digestThemeFiles(files)
		if err != nil {
			return err
		}
		if computed != target {
			return ErrIdentity
		}
		if err := materialize(root, target, files); err != nil {
			return err
		}
		result = PreviewGeneration{Source: source, Target: target, Directory: filepath.Join(root.Name(), "versions", target)}
		return nil
	})
	return result, err
}
