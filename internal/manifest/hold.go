package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	// DefaultHoldDir holds rollback records on a managed bootc host. It lives
	// under /var/lib (shared across bootc deployments) rather than /etc
	// (per-deployment), so a hold survives `bootc rollback` and rebooting into
	// the previous deployment.
	DefaultHoldDir = "/var/lib/remora"
	// HoldFile is the rollback hold filename.
	HoldFile = "rollback.json"
	// HoldFormat is the only hold record schema version this remora reads.
	// Records with any other format fail closed.
	HoldFormat = 1

	maxHoldRecordSize = 64 << 10
)

// HoldRecord persists the rejected build identity after a rollback so
// scheduled timer/uupd rebuilds do not immediately re-apply the bad build.
type HoldRecord struct {
	Format         int    `json:"format"`
	Created        string `json:"created"`
	DerivedDigest  string `json:"derived_digest"`
	Base           string `json:"base,omitempty"`
	ManifestDigest string `json:"manifest_digest,omitempty"`
}

// HoldPath returns the rollback hold path for state dir. For the default host
// state directory (/etc/remora), the hold lives in /var/lib/remora so it
// persists across bootc deployment rollbacks and reboots; custom --dir paths
// (tests and CI) keep the hold inside dir.
func HoldPath(dir string) string {
	if filepath.Clean(dir) == DefaultDir {
		return filepath.Join(DefaultHoldDir, HoldFile)
	}
	return filepath.Join(dir, HoldFile)
}

// Matches reports whether a candidate build matches the rejected build identity
// recorded by this hold.
func (h *HoldRecord) Matches(derivedDigest, base, manifestDigest string) (bool, string) {
	if h == nil {
		return false, ""
	}
	if derivedDigest != "" && derivedDigest == h.DerivedDigest {
		return true, fmt.Sprintf("derived image %s was rejected by rollback", h.DerivedDigest)
	}
	if h.Base != "" && base == h.Base && h.ManifestDigest != "" && manifestDigest == h.ManifestDigest {
		return true, fmt.Sprintf("base %s and manifest inputs are unchanged since rollback from %s", h.Base, h.DerivedDigest)
	}
	return false, ""
}

// LoadHold reads and validates the rollback hold record for dir. It returns
// (nil, nil) when no hold exists. Any unreadable, non-regular, symlinked, or
// malformed record returns an error so callers fail closed.
func LoadHold(dir string) (*HoldRecord, error) {
	data, err := ReadHoldBytes(dir)
	if err != nil || data == nil {
		return nil, err
	}
	var rec HoldRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("rollback hold %s is malformed: %w", HoldPath(dir), err)
	}
	if err := validateHoldRecord(HoldPath(dir), &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// SaveHold validates rec and writes it atomically to HoldPath(dir).
func SaveHold(dir string, rec HoldRecord) error {
	if rec.Format == 0 {
		rec.Format = HoldFormat
	}
	if rec.Created == "" {
		rec.Created = time.Now().UTC().Format(time.RFC3339)
	}
	if err := validateHoldRecord(HoldPath(dir), &rec); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding rollback hold: %w", err)
	}
	return WriteHoldBytes(dir, append(data, '\n'))
}

// ClearHold removes the rollback hold file if present and reports whether a
// record existed. Symlinks and non-regular files are refused; malformed or
// unreadable regular files are removed so operators can clear corruption.
func ClearHold(dir string) (bool, error) {
	path := HoldPath(dir)
	exists, err := checkHoldDir(filepath.Dir(path))
	if err != nil || !exists {
		return false, err
	}
	found, err := regularFileExists(path)
	if err != nil || !found {
		return false, err
	}
	if err := os.Remove(path); err != nil {
		return false, fmt.Errorf("removing rollback hold %s: %w", path, err)
	}
	return true, nil
}

// ReadHoldBytes reads raw bytes from HoldPath(dir), returning (nil, nil) when
// absent. Symlinks, non-regular files, and oversized files are rejected.
func ReadHoldBytes(dir string) ([]byte, error) {
	path := HoldPath(dir)
	exists, err := checkHoldDir(filepath.Dir(path))
	if err != nil || !exists {
		return nil, err
	}
	found, err := regularFileExists(path)
	if err != nil || !found {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("opening rollback hold %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, maxHoldRecordSize+1))
	if err != nil {
		return nil, fmt.Errorf("reading rollback hold %s: %w", path, err)
	}
	if len(data) > maxHoldRecordSize {
		return nil, fmt.Errorf("rollback hold %s exceeds %d bytes", path, maxHoldRecordSize)
	}
	return data, nil
}

// WriteHoldBytes atomically writes raw hold bytes after verifying that neither
// the hold directory nor any existing hold file is a symlink or special file.
func WriteHoldBytes(dir string, data []byte) error {
	path := HoldPath(dir)
	holdDir := filepath.Dir(path)
	exists, err := checkHoldDir(holdDir)
	if err != nil {
		return err
	}
	if !exists {
		if err := os.MkdirAll(holdDir, 0o755); err != nil {
			return fmt.Errorf("creating rollback hold directory %s: %w", holdDir, err)
		}
	}
	if _, err := regularFileExists(path); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(holdDir, ".rollback-*.tmp")
	if err != nil {
		return fmt.Errorf("creating temp rollback hold: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing temp rollback hold: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("setting rollback hold permissions: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing temp rollback hold: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replacing rollback hold %s: %w", path, err)
	}
	cleanup = false
	return nil
}

func checkHoldDir(holdDir string) (bool, error) {
	info, err := os.Lstat(holdDir)
	switch {
	case err == nil && info.IsDir():
		return true, nil
	case err == nil:
		return false, fmt.Errorf("rollback hold directory %s is not a directory (mode %s)", holdDir, info.Mode().Type())
	case os.IsNotExist(err):
		return false, nil
	default:
		return false, fmt.Errorf("checking rollback hold directory %s: %w", holdDir, err)
	}
}

func regularFileExists(path string) (bool, error) {
	info, err := os.Lstat(path)
	switch {
	case err == nil && info.Mode().IsRegular():
		return true, nil
	case err == nil:
		return false, fmt.Errorf("rollback hold %s is not a regular file (mode %s)", path, info.Mode().Type())
	case os.IsNotExist(err):
		return false, nil
	default:
		return false, fmt.Errorf("checking rollback hold %s: %w", path, err)
	}
}

func validateHoldRecord(path string, rec *HoldRecord) error {
	if rec.Format != HoldFormat {
		return fmt.Errorf("rollback hold %s has unsupported format %d", path, rec.Format)
	}
	if !validDigest(rec.DerivedDigest) {
		return fmt.Errorf("rollback hold %s has missing or invalid derived_digest %q", path, rec.DerivedDigest)
	}
	if rec.Created == "" {
		return fmt.Errorf("rollback hold %s is missing created timestamp", path)
	}
	if _, err := time.Parse(time.RFC3339, rec.Created); err != nil {
		return fmt.Errorf("rollback hold %s has invalid created timestamp %q: %w", path, rec.Created, err)
	}
	if rec.Base != "" && strings.ContainsAny(rec.Base, " \t\r\n") {
		return fmt.Errorf("rollback hold %s has invalid base %q", path, rec.Base)
	}
	if rec.ManifestDigest != "" && !validDigest(rec.ManifestDigest) {
		return fmt.Errorf("rollback hold %s has invalid manifest_digest %q", path, rec.ManifestDigest)
	}
	return nil
}

func validDigest(d string) bool {
	if strings.ContainsAny(d, " \t\r\n") {
		return false
	}
	algo, val, ok := strings.Cut(d, ":")
	return ok && algo != "" && val != ""
}

// InputsDigest hashes the manifest's build-affecting fields plus any custom
// build_files/ and system_files/ under dir. Timer-only fields (schedule) and
// the .gitkeep placeholder do not affect the digest.
func InputsDigest(dir string, m *Manifest) (string, error) {
	if m == nil {
		loaded, err := Load(dir)
		if err != nil {
			if !os.IsNotExist(err) {
				return "", err
			}
			m = &Manifest{}
		} else {
			m = loaded
		}
	}
	buildSpec := struct {
		Base           string   `json:"base,omitempty"`
		PackageManager string   `json:"package_manager,omitempty"`
		Packages       []string `json:"packages,omitempty"`
		Remove         []string `json:"remove,omitempty"`
		LockBase       bool     `json:"lock_base,omitempty"`
		ExtraRun       []string `json:"extra_run,omitempty"`
		Image          string   `json:"image,omitempty"`
		Lockfile       *bool    `json:"lockfile,omitempty"`
		Nix            *Nix     `json:"nix,omitempty"`
	}{
		Base:           m.Base,
		PackageManager: m.PackageManager,
		Packages:       m.Packages,
		Remove:         m.Remove,
		LockBase:       m.LockBase,
		ExtraRun:       m.ExtraRun,
		Image:          m.Image,
		Lockfile:       m.Lockfile,
		Nix:            m.Nix,
	}
	specJSON, err := json.Marshal(buildSpec)
	if err != nil {
		return "", err
	}

	h := sha256.New()
	_, _ = fmt.Fprintf(h, "manifest:%d:%s\n", len(specJSON), specJSON)

	for _, sub := range []string{"build_files", "system_files"} {
		if err := hashTree(h, sub, filepath.Join(dir, sub)); err != nil {
			return "", err
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func hashTree(w io.Writer, label, root string) error {
	if _, err := os.Lstat(root); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspecting %s: %w", root, err)
	}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if rel == "." || (label == "system_files" && rel == ".gitkeep") {
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		mode := info.Mode()
		switch {
		case mode&os.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(w, "%s:%s:L:%s\n", label, rel, target)
		case mode.IsDir():
			_, _ = fmt.Fprintf(w, "%s:%s:D:%o\n", label, rel, mode.Perm())
		case mode.IsRegular():
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(w, "%s:%s:F:%o:%d:", label, rel, mode.Perm(), len(data))
			_, _ = w.Write(data)
			_, _ = w.Write([]byte{'\n'})
		default:
			_, _ = fmt.Fprintf(w, "%s:%s:O:%s\n", label, rel, mode.Type())
		}
		return nil
	})
}
