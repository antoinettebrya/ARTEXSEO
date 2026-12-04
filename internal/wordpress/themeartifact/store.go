package themeartifact

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const maxSourceBytes = 24 << 20

// Store owns a single theme's durable generation directory. WordPress loads
// current through a preconfigured filesystem link. This process never loads PHP.
type Store struct {
	Root   string
	Policy Policy
	Key    []byte
}

type Receipt struct {
	Operation string `json:"operation_id"`
	Source    string `json:"source_manifest_sha256"`
	Target    string `json:"target_manifest_sha256"`
	Payload   string `json:"payload_sha256"`
	State     string `json:"status"`
}

func (s Store) Initialize(source string) error {
	template, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer template.Close()
	files, _, digest, err := readThemeFiles(template)
	if err != nil {
		return err
	}
	return s.locked(func(root *os.Root) error {
		if _, err := root.Lstat("current"); !errors.Is(err, os.ErrNotExist) {
			return ErrConflict
		}
		if err := materialize(root, digest, files); err != nil {
			return err
		}
		return setCurrent(root, digest)
	})
}

func (s Store) Apply(artifact Artifact, proof string, now time.Time) (Receipt, error) {
	started := time.Now()
	var receipt Receipt
	if err := artifact.Authorize(s.Policy, s.Key, now, proof); err != nil {
		return receipt, err
	}
	raw, err := json.Marshal(artifact)
	if err != nil {
		return receipt, err
	}
	payload := Digest(raw)
	err = s.locked(func(root *os.Root) error {
		if err := artifact.Authorize(s.Policy, s.Key, now.Add(time.Since(started)), proof); err != nil {
			return err
		}
		existing, err := loadReceipt(root, artifact.ID)
		if err == nil {
			if existing.Payload != payload || existing.Source != artifact.Source || existing.Target != artifact.Target {
				return ErrConflict
			}
			if existing.State != "prepared" {
				receipt = existing
				return nil
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		active, err := current(root)
		if err != nil {
			return err
		}
		switch {
		case existing.State == "prepared" && active == existing.Target:
			if _, err := verifyVersion(root, existing.Target); err != nil {
				return err
			}
			existing.State = "applied"
			receipt = existing
			return saveReceipt(root, receipt)
		case active != artifact.Source:
			return ErrConflict
		}
		files, err := verifyVersion(root, artifact.Source)
		if err != nil {
			return err
		}
		for _, changed := range artifact.Changes {
			before, ok := files[changed.Path]
			if !ok || Digest(before) != changed.Before {
				return ErrConflict
			}
			files[changed.Path] = changed.Data
		}
		after, err := digestThemeFiles(files)
		if err != nil {
			return err
		}
		if after != artifact.Target {
			return ErrIdentity
		}
		if err := materialize(root, after, files); err != nil {
			return err
		}
		receipt = Receipt{Operation: artifact.ID, Source: artifact.Source, Target: after, Payload: payload, State: "prepared"}
		if err := saveReceipt(root, receipt); err != nil {
			return err
		}
		if err := setCurrent(root, after); err != nil {
			return err
		}
		receipt.State = "applied"
		return saveReceipt(root, receipt)
	})
	return receipt, err
}

// Status preserves the legacy receipt interface. New remote callers observe
// the receipt and verified generation together without losing either fact.
func (s Store) Status(id string) (Receipt, error) {
	snapshot, err := s.observeOperation(id, "")
	if err != nil {
		return Receipt{}, err
	}
	if snapshot.Receipt == nil {
		return Receipt{}, ErrAbsent
	}
	receipt := *snapshot.Receipt
	if receipt.State != "restored" && !(receipt.State == "prepared" && snapshot.Version == receipt.Source) &&
		snapshot.Version != receipt.Target {
		receipt.State = "conflict"
	}
	return receipt, nil
}

type operationSnapshot struct {
	Version    string
	ObservedAt time.Time
	Receipt    *Receipt
}

// The version, absence or receipt and observation time are read under the
// deployment lock. A prepared receipt is settled when its switch already
// happened. No observation switches the active pointer.
func (s Store) observeOperation(id, payload string) (operationSnapshot, error) {
	var snapshot operationSnapshot
	err := s.locked(func(root *os.Root) error {
		receipt, err := loadReceipt(root, id)
		if err == nil {
			if receipt.Operation != id || !validDigest(receipt.Payload) || payload != "" && payload != receipt.Payload ||
				!validDigest(receipt.Source) || !validDigest(receipt.Target) || !validStoredReceiptState(receipt.State) {
				return ErrIdentity
			}
			stored := receipt
			snapshot.Receipt = &stored
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		active, err := current(root)
		if err != nil {
			return err
		}
		if _, err := verifyVersion(root, active); err != nil {
			return err
		}
		if snapshot.Receipt != nil {
			switch {
			case receipt.State == "prepared" && active == receipt.Target:
				receipt.State = "applied"
			case receipt.State == "restoring" && active == receipt.Source:
				receipt.State = "restored"
			}
			if receipt != *snapshot.Receipt {
				if err := saveReceipt(root, receipt); err != nil {
					return err
				}
				snapshot.Receipt = &receipt
			}
		}
		snapshot.Version, snapshot.ObservedAt = active, time.Now().UTC()
		return nil
	})
	if err != nil {
		return operationSnapshot{}, err
	}
	return snapshot, nil
}

func validStoredReceiptState(state string) bool {
	switch state {
	case "prepared", "applied", "restoring", "restored":
		return true
	default:
		return false
	}
}

// Restore is a trusted deployment-worker operation. The caller verifies the
// release transition's authorization. The store enforces exact current bytes.
func (s Store) Restore(id, payload string) (Receipt, error) {
	var receipt Receipt
	err := s.locked(func(root *os.Root) error {
		var err error
		receipt, err = loadReceipt(root, id)
		if err != nil {
			return err
		}
		if receipt.Payload != payload {
			return ErrIdentity
		}
		if receipt.State == "restored" {
			return nil
		}
		active, err := current(root)
		if err != nil {
			return err
		}
		if active == receipt.Source && receipt.State == "restoring" {
			receipt.State = "restored"
			return saveReceipt(root, receipt)
		}
		if active != receipt.Target {
			return ErrConflict
		}
		for _, version := range []string{receipt.Target, receipt.Source} {
			if _, err := verifyVersion(root, version); err != nil {
				return err
			}
		}
		receipt.State = "restoring"
		if err := saveReceipt(root, receipt); err != nil {
			return err
		}
		if err := setCurrent(root, receipt.Source); err != nil {
			return err
		}
		receipt.State = "restored"
		return saveReceipt(root, receipt)
	})
	return receipt, err
}

func (s Store) locked(fn func(*os.Root) error) error {
	root, err := os.OpenRoot(s.Root)
	if err != nil {
		return err
	}
	defer root.Close()
	lock, err := root.OpenFile(".deploy-lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	return fn(root)
}

func current(root *os.Root) (string, error) {
	target, err := root.Readlink("current")
	if err != nil {
		return "", err
	}
	hash, ok := strings.CutPrefix(target, "versions/")
	if !ok || !validDigest(hash) {
		return "", ErrConflict
	}
	return hash, nil
}

func verifyVersion(root *os.Root, expected string) (map[string][]byte, error) {
	if !validDigest(expected) {
		return nil, ErrIdentity
	}
	dir, err := root.OpenRoot("versions/" + expected)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	files, _, digest, err := readThemeFiles(dir)
	if err == nil && digest != expected {
		err = ErrConflict
	}
	return files, err
}

func readThemeFiles(root *os.Root) (map[string][]byte, int, string, error) {
	files := make(map[string][]byte)
	total := 0
	err := fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, fault error) error {
		if fault != nil {
			return fault
		}
		if entry.IsDir() {
			if path != "." && !validPath(path) {
				return ErrScope
			}
			return nil
		}
		if !entry.Type().IsRegular() || !validPath(path) || len(files) >= maxFiles {
			return ErrScope
		}
		data, err := readLimit(root, path, maxSourceBytes-total)
		if err != nil {
			return err
		}
		total += len(data)
		files[path] = data
		return nil
	})
	if err != nil {
		return nil, 0, "", err
	}
	digest, err := digestThemeFiles(files)
	return files, total, digest, err
}

func readLimit(root *os.Root, name string, max int) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(max+1)))
	if err == nil && len(data) > max {
		err = ErrScope
	}
	return data, err
}

func digestThemeFiles(files map[string][]byte) (string, error) {
	manifest := make([]File, 0, len(files))
	for key, data := range files {
		manifest = append(manifest, File{Path: key, Hash: Digest(data)})
	}
	return Manifest(manifest)
}

func materialize(root *os.Root, sha string, files map[string][]byte) error {
	if err := root.MkdirAll("versions", 0755); err != nil {
		return err
	}
	target := "versions/" + sha
	if _, err := root.Lstat(target); err == nil {
		_, err := verifyVersion(root, sha)
		return err
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir, err := os.MkdirTemp(filepath.Join(root.Name(), "versions"), ".staging-")
	if err != nil {
		return err
	}
	staged := "versions/" + filepath.Base(dir)
	defer root.RemoveAll(staged)
	for path, data := range files {
		name := staged + "/" + path
		if err := root.MkdirAll(filepath.Dir(name), 0755); err != nil {
			return err
		}
		if err := writeSynced(root, name, data, 0644); err != nil {
			return err
		}
	}
	if err := root.Chmod(staged, 0755); err != nil {
		return err
	}
	if err := root.Rename(staged, target); err != nil {
		return err
	}
	return syncDir(root, "versions")
}

func setCurrent(root *os.Root, sha string) error {
	const temp = ".next-current"
	if err := root.Remove(temp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := root.Symlink("versions/"+sha, temp); err != nil {
		return err
	}
	if err := root.Rename(temp, "current"); err != nil {
		return err
	}
	return syncDir(root, ".")
}

func loadReceipt(root *os.Root, id string) (Receipt, error) {
	var out Receipt
	if !opaqueID.MatchString(id) {
		return out, ErrIdentity
	}
	raw, err := readLimit(root, "receipts/"+id+".json", 4096)
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	return out, err
}

func saveReceipt(root *os.Root, item Receipt) error {
	if err := root.MkdirAll("receipts", 0700); err != nil {
		return err
	}
	body, err := json.Marshal(item)
	if err != nil {
		return err
	}
	if err := writeSynced(root, "receipts/.pending", body, 0600); err != nil {
		return err
	}
	if err := root.Rename("receipts/.pending", "receipts/"+item.Operation+".json"); err != nil {
		return err
	}
	return syncDir(root, "receipts")
}

func writeSynced(root *os.Root, name string, body []byte, mode os.FileMode) error {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(body)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

func syncDir(root *os.Root, directory string) error {
	f, err := root.Open(directory)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
