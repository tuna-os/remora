// Package manifest defines remora's user-facing configuration: what to layer
// on top of the booted bootc image. It is deliberately small — packages, an
// overlay, scripts, and a shell escape hatch cover everything the generated
// Containerfile needs without becoming a build system.
package manifest

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/tuna-os/remora/internal/pkgmgr"
	"gopkg.in/yaml.v3"
)

// DefaultDir is where remora keeps its manifest and build context.
const DefaultDir = "/etc/remora"

// Manifest is remora.yaml.
type Manifest struct {
	// Base is the image to layer on. Empty means "follow the booted image"
	// (resolved from bootc status at generation time).
	Base string `yaml:"base,omitempty"`
	// PackageManager overrides detection: dnf, zypper, pacman, apt,
	// portage, apk. Empty means detect from the base image / host
	// os-release.
	PackageManager string `yaml:"package_manager,omitempty"`
	// Packages are installed with the base's package manager.
	Packages []string `yaml:"packages"`
	// Remove are packages that come with the base image and should not be in
	// the local one. dnf, apt and pacman bases.
	Remove []string `yaml:"remove,omitempty"`
	// LockBase keeps every package in the base image at its version, so the
	// layer can only add packages. A distribution can ship it set in its
	// default manifest. dnf and apt bases.
	LockBase bool `yaml:"lock_base,omitempty"`
	// ExtraRun lines are executed verbatim (shell) before package
	// installation — the escape hatch for extra repos, keys, or exotic
	// builders like BuildStream. Each entry is one shell command.
	ExtraRun []string `yaml:"extra_run,omitempty"`
	// Image is the local tag the factory builds. Defaults to
	// localhost/remora:latest.
	Image string `yaml:"image,omitempty"`
	// Schedule is the systemd OnCalendar expression for automatic rebuilds.
	// Defaults to daily at 04:00.
	Schedule string `yaml:"schedule,omitempty"`
	// Lockfile opts out of resolving packages to a lockfile before
	// building. Unset means "use a lockfile when the package manager has a
	// resolver and it is available"; false forces installing from the
	// package list. There is no reason to set it true — that is already the
	// default where it can work — but it exists as an escape hatch for when
	// resolution misbehaves against a particular base.
	Lockfile *bool `yaml:"lockfile,omitempty"`
	// Nix layers Nix packages onto the image alongside Packages. It is not a
	// PackageManager value: Nix is base-independent and composes with every
	// family. Nil means no Nix layer.
	Nix *Nix `yaml:"nix,omitempty"`
}

// Nix declares the packages baked into the image's /nix store.
type Nix struct {
	// Nixpkgs is the pinned flake reference every package is resolved
	// against, e.g. github:NixOS/nixpkgs/<40-hex rev>. It must name a
	// commit, not a branch: the pin is what makes the layer reproducible.
	Nixpkgs string `yaml:"nixpkgs"`
	// Branch is the nixpkgs branch `remora upgrade` re-pins to. Empty means
	// DefaultNixBranch.
	Branch string `yaml:"branch,omitempty"`
	// Packages are attribute paths in Nixpkgs (ripgrep, python3Packages.requests).
	Packages []string `yaml:"packages"`
	// Inputs are extra pinned flakes, keyed by input name. A package refers to
	// one as <input>#<attrpath>; a bare attribute path still means Nixpkgs.
	Inputs map[string]NixInput `yaml:"inputs,omitempty"`
}

// NixInput is one extra flake input: a commit-pinned github: ref and the
// branch `remora upgrade` follows. Without Branch the input is never re-pinned.
type NixInput struct {
	URL    string `yaml:"url"`
	Branch string `yaml:"branch,omitempty"`
}

// nixInputName is a flake input name; "nixpkgs" is reserved.
var nixInputName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// validNixPackage checks a bare attribute path or <input>#<attrpath> against
// the declared inputs.
func (n *Nix) validNixPackage(p string) error {
	attr := p
	if in, a, ok := strings.Cut(p, "#"); ok {
		if _, found := n.Inputs[in]; !found {
			return fmt.Errorf("nix package %q refers to undeclared input %q", p, in)
		}
		attr = a
	}
	if !nixAttrPath.MatchString(attr) {
		return fmt.Errorf("nix package %q is not a plain attribute path (letters, digits, _, -, and . only)", p)
	}
	return nil
}

// DefaultNixBranch is the nixpkgs branch used when nix.branch is unset.
const DefaultNixBranch = "nixos-unstable"

var (
	// nixBranch is a git branch name, never starting with "-".
	nixBranch = regexp.MustCompile(`^[A-Za-z0-9._/][A-Za-z0-9._/-]*$`)
	// nixpkgsPin accepts a flake reference locked to a full commit.
	nixpkgsPin = regexp.MustCompile(`^github:[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/[0-9a-f]{40}$`)
	// nixAttrPath is a dotted attribute path. The set is narrower than Nix's
	// own because the value is interpolated into a build script.
	nixAttrPath = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*(\.[A-Za-z_][A-Za-z0-9_-]*)*$`)
)

// BranchOrDefault returns the branch to re-pin against.
func (n *Nix) BranchOrDefault() string {
	if n.Branch != "" {
		return n.Branch
	}
	return DefaultNixBranch
}

// Path returns the manifest path inside dir.
func Path(dir string) string { return filepath.Join(dir, "remora.yaml") }

// Load reads and validates the manifest in dir.
func Load(dir string) (*Manifest, error) {
	return load(dir, false)
}

// LoadForRemoval reads a manifest while allowing legacy package entries that
// look like package-manager options, so callers can remove those entries.
func LoadForRemoval(dir string) (*Manifest, error) {
	return load(dir, true)
}

func load(dir string, allowOptionPackages bool) (*Manifest, error) {
	start := time.Now()
	path := Path(dir)
	data, err := os.ReadFile(path)
	if err != nil {
		logFailure("manifest.load", dir, "manifest_read_error", start, err)
		return nil, fmt.Errorf("loading manifest %s: %w", path, err)
	}
	var m Manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		logFailure("manifest.load", dir, "manifest_parse_error", start, err)
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if err := m.validate(allowOptionPackages); err != nil {
		logFailure("manifest.load", dir, "manifest_validation_error", start, err)
		return nil, fmt.Errorf("validating manifest %s: %w", path, err)
	}
	slog.Debug("loaded manifest",
		"phase", "manifest.load",
		"dir", dir,
		"packages", len(m.Packages),
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return &m, nil
}

// Save writes the manifest to dir, creating it if needed.
func (m *Manifest) Save(dir string) error {
	start := time.Now()
	if err := m.Validate(); err != nil {
		logFailure("manifest.save", dir, "manifest_validation_error", start, err)
		return fmt.Errorf("validating manifest: %w", err)
	}
	path := Path(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logFailure("manifest.save", dir, "manifest_write_error", start, err)
		return fmt.Errorf("saving manifest %s: %w", path, err)
	}
	data, err := yaml.Marshal(m)
	if err != nil {
		logFailure("manifest.save", dir, "manifest_encode_error", start, err)
		return fmt.Errorf("encoding manifest: %w", err)
	}
	header := "# remora manifest — packages and customizations layered on the booted image.\n" +
		"# Rebuilds happen locally (podman) and apply via bootc switch; see remora(1).\n"
	if err := os.WriteFile(path, append([]byte(header), data...), 0o644); err != nil {
		logFailure("manifest.save", dir, "manifest_write_error", start, err)
		return fmt.Errorf("saving manifest %s: %w", path, err)
	}
	slog.Debug("saved manifest",
		"phase", "manifest.save",
		"dir", dir,
		"packages", len(m.Packages),
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return nil
}

func logFailure(phase, dir, category string, start time.Time, err error) {
	slog.Debug("manifest operation failed",
		"phase", phase,
		"dir", dir,
		"error_category", category,
		"duration_ms", time.Since(start).Milliseconds(),
		"err", err,
	)
}

// ImageTag returns the local image tag the factory builds.
func (m *Manifest) ImageTag() string {
	if m.Image != "" {
		return m.Image
	}
	return "localhost/remora:latest"
}

// OnCalendar returns the rebuild schedule.
func (m *Manifest) OnCalendar() string {
	if m.Schedule != "" {
		return m.Schedule
	}
	return "*-*-* 04:00:00"
}

// AddPackages appends packages, deduplicating; returns the ones actually added.
func (m *Manifest) AddPackages(pkgs []string) []string {
	var added []string
	for _, p := range pkgs {
		if p == "" || slices.Contains(m.Packages, p) {
			continue
		}
		m.Packages = append(m.Packages, p)
		added = append(added, p)
	}
	slices.Sort(m.Packages)
	return added
}

// RemovePackages removes packages; returns the ones actually removed.
func (m *Manifest) RemovePackages(pkgs []string) []string {
	var removed []string
	for _, p := range pkgs {
		if i := slices.Index(m.Packages, p); i >= 0 {
			m.Packages = slices.Delete(m.Packages, i, i+1)
			removed = append(removed, p)
		}
	}
	return removed
}

// AddNixPackages appends Nix attribute paths to the nix section, skipping
// duplicates, and returns the ones added. Every path is validated before
// anything changes. It never creates the section: that needs a pinned nixpkgs.
func (m *Manifest) AddNixPackages(pkgs []string) ([]string, error) {
	if m.Nix == nil {
		return nil, fmt.Errorf("no nix: section in the manifest — add one with a pinned nixpkgs (nix.nixpkgs: github:NixOS/nixpkgs/<40-hex rev>) first")
	}
	for _, p := range pkgs {
		if err := m.Nix.validNixPackage(p); err != nil {
			return nil, err
		}
	}
	var added []string
	for _, p := range pkgs {
		if slices.Contains(m.Nix.Packages, p) {
			continue
		}
		m.Nix.Packages = append(m.Nix.Packages, p)
		added = append(added, p)
	}
	return added, nil
}

// RemoveNixPackages removes attribute paths and returns the ones actually
// removed. When none are left the nix section is dropped (m.Nix = nil), since
// an empty one does not validate.
func (m *Manifest) RemoveNixPackages(pkgs []string) []string {
	if m.Nix == nil {
		return nil
	}
	var removed []string
	for _, p := range pkgs {
		if i := slices.Index(m.Nix.Packages, p); i >= 0 {
			m.Nix.Packages = slices.Delete(m.Nix.Packages, i, i+1)
			removed = append(removed, p)
		}
	}
	if len(m.Nix.Packages) == 0 {
		m.Nix = nil
	}
	return removed
}

// Validate rejects manifests the generator can't act on. Package names, base,
// image and schedule are checked because they are interpolated into the
// generated Containerfile and systemd timer unit, where a control character
// (a newline above all) would inject extra lines. An extra_run entry may not
// contain a line that closes the layer's heredoc.
// validPackageName rejects names that would not survive being written into the
// generated build script.
func validPackageName(p string) error {
	if err := noControlChars("package name", p); err != nil {
		return err
	}
	if strings.ContainsAny(p, " \t\n'\"`$&|;<>(){}\\") {
		return fmt.Errorf("package name %q contains shell metacharacters", p)
	}
	return nil
}

func (m *Manifest) Validate() error {
	return m.validate(false)
}

func (m *Manifest) validate(allowOptionPackages bool) error {
	if m.PackageManager != "" && !slices.Contains(pkgmgr.Families(), m.PackageManager) {
		return fmt.Errorf("package_manager must be one of %s (or empty for auto), got %q",
			strings.Join(pkgmgr.Families(), ", "), m.PackageManager)
	}
	if err := noControlChars("base", m.Base); err != nil {
		return err
	}
	if strings.IndexFunc(m.Base, unicode.IsSpace) >= 0 {
		return fmt.Errorf("base %q contains whitespace", m.Base)
	}
	if err := noControlChars("schedule", m.Schedule); err != nil {
		return err
	}
	if err := noControlChars("image tag", m.Image); err != nil {
		return err
	}
	for _, run := range m.ExtraRun {
		for line := range strings.SplitSeq(run, "\n") {
			if strings.TrimSpace(line) == "REMORA_EOF" {
				return fmt.Errorf("extra_run entry %q contains the heredoc terminator REMORA_EOF", run)
			}
		}
	}
	for _, p := range m.Packages {
		if !allowOptionPackages && strings.HasPrefix(p, "-") {
			return fmt.Errorf("package name %q looks like a package-manager option", p)
		}
		if err := validPackageName(p); err != nil {
			return err
		}
	}
	for _, p := range m.Remove {
		if strings.HasPrefix(p, "-") {
			return fmt.Errorf("package name %q looks like a package-manager option", p)
		}
		if err := validPackageName(p); err != nil {
			return err
		}
	}
	if m.LockBase && len(m.Remove) > 0 {
		return fmt.Errorf("lock_base only allows adding packages: drop lock_base or remove")
	}
	if m.Nix != nil {
		if !nixpkgsPin.MatchString(m.Nix.Nixpkgs) {
			return fmt.Errorf("nix.nixpkgs must pin a commit, like github:NixOS/nixpkgs/<40-hex rev>, got %q", m.Nix.Nixpkgs)
		}
		if m.Nix.Branch != "" && !nixBranch.MatchString(m.Nix.Branch) {
			return fmt.Errorf("nix.branch %q is not a plain branch name (letters, digits, ., _, /, - only; no leading -)", m.Nix.Branch)
		}
		if len(m.Nix.Packages) == 0 {
			return fmt.Errorf("nix.packages must list at least one attribute path")
		}
		for name, in := range m.Nix.Inputs {
			if !nixInputName.MatchString(name) || name == "nixpkgs" {
				return fmt.Errorf("nix.inputs name %q must match [A-Za-z_][A-Za-z0-9_-]* and not be nixpkgs", name)
			}
			if !nixpkgsPin.MatchString(in.URL) {
				return fmt.Errorf("nix.inputs.%s.url must pin a commit, like github:owner/repo/<40-hex rev>, got %q", name, in.URL)
			}
			if in.Branch != "" && !nixBranch.MatchString(in.Branch) {
				return fmt.Errorf("nix.inputs.%s.branch %q is not a plain branch name (letters, digits, ., _, /, - only; no leading -)", name, in.Branch)
			}
		}
		for _, p := range m.Nix.Packages {
			if err := m.Nix.validNixPackage(p); err != nil {
				return err
			}
		}
	}
	if m.Image != "" && strings.ContainsAny(m.Image, " \t\n'\"") {
		return fmt.Errorf("image tag %q contains whitespace or quotes", m.Image)
	}
	return nil
}

// noControlChars rejects a value containing a control character (\n, \r, NUL,
// escape, ...), which would end the generated line it is interpolated into.
func noControlChars(what, v string) error {
	if strings.ContainsFunc(v, unicode.IsControl) {
		return fmt.Errorf("%s %q contains a control character", what, v)
	}
	return nil
}

// BasePath returns the path of the pinned-base file inside dir. The file
// holds the fully resolved base ref, digest included ("image@sha256:...").
//
// The manifest's Base field is what the user asked for ("follow the booted
// image", or a tag like quay.io/fedora/fedora-bootc:42); the pin file is
// what remora actually builds FROM. Keeping them apart is what makes a
// rebuild reproducible: a tag moves under you, a digest does not, so two
// builds a week apart produce the same image unless `remora upgrade` moved
// the pin on purpose.
func BasePath(dir string) string { return filepath.Join(dir, "base") }

// LoadBase reads the pinned base ref from dir. It returns "" when no pin
// has been written yet.
func LoadBase(dir string) string {
	data, err := os.ReadFile(BasePath(dir))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// SaveBase writes the pinned base ref to dir. When this moves an existing
// pin, the old one is kept in base.previous for rollback; re-saving the same
// pin leaves base.previous untouched so it still names the last distinct base.
func SaveBase(dir, ref string) error {
	start := time.Now()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logFailure("base.pin", dir, "state_write_error", start, err)
		return fmt.Errorf("saving base pin: %w", err)
	}
	if current := LoadBase(dir); current != "" && current != ref {
		if err := os.WriteFile(BasePreviousPath(dir), []byte(current+"\n"), 0o644); err != nil {
			logFailure("base.pin", dir, "state_write_error", start, err)
			return fmt.Errorf("saving previous base pin: %w", err)
		}
	}
	if err := os.WriteFile(BasePath(dir), []byte(ref+"\n"), 0o644); err != nil {
		logFailure("base.pin", dir, "state_write_error", start, err)
		return fmt.Errorf("saving base pin: %w", err)
	}
	slog.Debug("saved base pin",
		"phase", "base.pin",
		"dir", dir,
		"ref", ref,
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return nil
}

// BasePreviousPath returns the path of the previous pinned-base file inside dir.
// This file holds the base pin that was active before the most recent SaveBase call.
// It allows operators to roll back to a known-good base without archaeology.
func BasePreviousPath(dir string) string { return filepath.Join(dir, "base.previous") }

// LoadBasePrevious reads the previous base pin from dir. It returns "" when
// no previous pin has been saved yet (first-time initialization).
func LoadBasePrevious(dir string) string {
	data, err := os.ReadFile(BasePreviousPath(dir))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
