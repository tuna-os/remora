package manifest

import (
	"slices"
	"strings"
	"testing"
)

func nixManifest() *Manifest {
	return &Manifest{Nix: &Nix{
		Nixpkgs:  "github:NixOS/nixpkgs/0123456789abcdef0123456789abcdef01234567",
		Packages: []string{"ripgrep"},
	}}
}

func TestAddNixPackagesDedupes(t *testing.T) {
	m := nixManifest()
	added, err := m.AddNixPackages([]string{"helix", "ripgrep", "helix", "python3.pkgs.pip"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(added, []string{"helix", "python3.pkgs.pip"}) {
		t.Fatalf("added = %v", added)
	}
	if !slices.Equal(m.Nix.Packages, []string{"ripgrep", "helix", "python3.pkgs.pip"}) {
		t.Fatalf("packages = %v", m.Nix.Packages)
	}
}

func TestAddNixPackagesInvalidDoesNotMutate(t *testing.T) {
	m := nixManifest()
	_, err := m.AddNixPackages([]string{"helix", "bad;rm"})
	if err == nil || !strings.Contains(err.Error(), "not a plain attribute path") {
		t.Fatalf("err = %v", err)
	}
	if !slices.Equal(m.Nix.Packages, []string{"ripgrep"}) {
		t.Fatalf("mutated: %v", m.Nix.Packages)
	}
}

func TestAddNixPackagesWithoutSection(t *testing.T) {
	m := &Manifest{}
	if _, err := m.AddNixPackages([]string{"helix"}); err == nil || !strings.Contains(err.Error(), "nix:") {
		t.Fatalf("err = %v", err)
	}
	if m.Nix != nil {
		t.Fatal("section was created")
	}
}

func TestRemoveNixPackages(t *testing.T) {
	m := nixManifest()
	m.Nix.Packages = []string{"ripgrep", "helix"}
	removed := m.RemoveNixPackages([]string{"helix", "nope"})
	if !slices.Equal(removed, []string{"helix"}) || !slices.Equal(m.Nix.Packages, []string{"ripgrep"}) {
		t.Fatalf("removed=%v packages=%v", removed, m.Nix.Packages)
	}
}

func TestRemoveLastNixPackageClearsSection(t *testing.T) {
	m := nixManifest()
	m.RemoveNixPackages([]string{"ripgrep"})
	if m.Nix != nil {
		t.Fatalf("Nix not cleared: %+v", m.Nix)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
}
