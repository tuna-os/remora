package buildplan

import (
	"strings"
	"testing"

	"github.com/tuna-os/remora/internal/manifest"
	"github.com/tuna-os/remora/internal/resolve"
)

func TestNixpkgsUpgrade(t *testing.T) {
	defer func(f func(...string) (string, error)) { resolve.NixLsRemote = f }(resolve.NixLsRemote)
	oldRev := strings.Repeat("a", 40)
	newRev := strings.Repeat("b", 40)
	var branch string
	resolve.NixLsRemote = func(a ...string) (string, error) {
		branch = a[1]
		return newRev + "\t" + a[1] + "\n", nil
	}
	dir := t.TempDir()
	m := &manifest.Manifest{Nix: &manifest.Nix{Nixpkgs: "github:NixOS/nixpkgs/" + oldRev, Packages: []string{"ripgrep"}}}
	o, n, err := ResolveNixpkgs(m)
	if err != nil || o != oldRev || n != newRev || branch != "refs/heads/nixos-unstable" {
		t.Fatal(o, n, branch, err)
	}
	if err := SaveNixpkgs(dir, m, n); err != nil {
		t.Fatal(err)
	}
	got, err := manifest.Load(dir)
	if err != nil || got.Nix.Nixpkgs != "github:NixOS/nixpkgs/"+newRev {
		t.Fatal(got, err)
	}
	// No-op: pin already at head.
	o, n, err = ResolveNixpkgs(got)
	if err != nil || o != n {
		t.Fatal(o, n, err)
	}
}

func TestNixInputsUpgrade(t *testing.T) {
	defer func(f func(...string) (string, error)) { resolve.NixLsRemote = f }(resolve.NixLsRemote)
	newRev := strings.Repeat("d", 40)
	resolve.NixLsRemote = func(a ...string) (string, error) { return newRev + "\t" + a[1] + "\n", nil }
	old := strings.Repeat("b", 40)
	m := &manifest.Manifest{Nix: &manifest.Nix{
		Nixpkgs:  "github:NixOS/nixpkgs/" + strings.Repeat("a", 40),
		Packages: []string{"x#tool"},
		Inputs: map[string]manifest.NixInput{
			"x":      {URL: "github:o/r/" + old, Branch: "main"},
			"pinned": {URL: "github:o/p/" + old},
		},
	}}
	ups, err := ResolveNixInputs(m)
	if err != nil || len(ups) != 1 || ups[0].Name != "x" || ups[0].Old != old || ups[0].New != newRev {
		t.Fatal(ups, err)
	}
	dir := t.TempDir()
	if err := SaveNixInputs(dir, m, ups); err != nil {
		t.Fatal(err)
	}
	got, err := manifest.Load(dir)
	if err != nil || got.Nix.Inputs["x"].URL != "github:o/r/"+newRev || got.Nix.Inputs["pinned"].URL != "github:o/p/"+old {
		t.Fatal(got, err)
	}
	if ups, _ = ResolveNixInputs(got); ups[0].Old != ups[0].New {
		t.Fatal("expected no-op", ups)
	}
}
