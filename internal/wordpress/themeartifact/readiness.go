package themeartifact

import "os"

// InspectPreviewSource verifies an immutable mirror generation without taking
// the deployment lock or creating files. An empty source uses the active
// generation at the moment it is observed.
func (s Store) InspectPreviewSource(source string) (string, error) {
	if source != "" && !validDigest(source) {
		return "", ErrIdentity
	}
	root, err := os.OpenRoot(s.Root)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if source == "" {
		source, err = current(root)
		if err != nil {
			return "", err
		}
	}
	if _, err := verifyVersion(root, source); err != nil {
		return "", err
	}
	return source, nil
}
