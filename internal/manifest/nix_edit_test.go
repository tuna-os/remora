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

func nixInputsManifest() *Manifest {
	return &Manifest{Nix: &Nix{
		Nixpkgs:  "github:NixOS/nixpkgs/" + strings.Repeat("a", 40),
		Packages: []string{"ripgrep", "extra#tool"},
		Inputs:   map[string]NixInput{"extra": {URL: "github:o/r/" + strings.Repeat("b", 40), Branch: "main"}},
	}}
}

func TestNixInputsValidate(t *testing.T) {
	if err := nixInputsManifest().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(m *Manifest){
		"reserved name":  func(m *Manifest) { m.Nix.Inputs["nixpkgs"] = m.Nix.Inputs["extra"] },
		"bad name":       func(m *Manifest) { m.Nix.Inputs["1x"] = m.Nix.Inputs["extra"] },
		"unpinned url":   func(m *Manifest) { m.Nix.Inputs["extra"] = NixInput{URL: "github:o/r/main"} },
		"bad branch":     func(m *Manifest) { m.Nix.Inputs["extra"] = NixInput{URL: m.Nix.Inputs["extra"].URL, Branch: "-x"} },
		"undeclared":     func(m *Manifest) { m.Nix.Packages = append(m.Nix.Packages, "nope#tool") },
		"bad input attr": func(m *Manifest) { m.Nix.Packages = append(m.Nix.Packages, "extra#a;b") },
	} {
		m := nixInputsManifest()
		mut(m)
		if m.Validate() == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestAddNixPackagesInput(t *testing.T) {
	m := nixInputsManifest()
	if _, err := m.AddNixPackages([]string{"fd", "ghost#x"}); err == nil || len(m.Nix.Packages) != 2 {
		t.Fatal("undeclared input must be rejected without mutation", err, m.Nix.Packages)
	}
	added, err := m.AddNixPackages([]string{"extra#other", "extra#tool"})
	if err != nil || len(added) != 1 || added[0] != "extra#other" {
		t.Fatal(added, err)
	}
}
