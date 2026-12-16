package resolve

import (
	"errors"
	"strings"
	"testing"
)

const rev1 = "0123456789abcdef0123456789abcdef01234567"

func TestParseNixpkgsPin(t *testing.T) {
	o, r, v, err := ParseNixpkgsPin("github:NixOS/nixpkgs/" + rev1)
	if err != nil || o != "NixOS" || r != "nixpkgs" || v != rev1 {
		t.Fatalf("got %q %q %q %v", o, r, v, err)
	}
	if _, _, _, err := ParseNixpkgsPin("github:NixOS/nixpkgs/master"); err == nil {
		t.Fatal("want error")
	}
}

func TestLatestNixpkgsRev(t *testing.T) {
	defer func(f func(...string) (string, error)) { NixLsRemote = f }(NixLsRemote)
	var got []string
	NixLsRemote = func(a ...string) (string, error) {
		got = a
		return rev1 + "\trefs/heads/nixos-unstable\n", nil
	}
	rev, err := LatestNixpkgsRev("github:NixOS/nixpkgs/"+strings.Repeat("a", 40), "nixos-unstable")
	if err != nil || rev != rev1 {
		t.Fatal(rev, err)
	}
	if got[0] != "https://github.com/NixOS/nixpkgs" || got[1] != "refs/heads/nixos-unstable" {
		t.Fatalf("args %v", got)
	}
	for _, bad := range []string{"", "garbage\trefs/heads/nixos-unstable", "abc\trefs/heads/nixos-unstable"} {
		NixLsRemote = func(...string) (string, error) { return bad, nil }
		if _, err := LatestNixpkgsRev("github:NixOS/nixpkgs/"+rev1, "nixos-unstable"); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	NixLsRemote = func(...string) (string, error) { return "", errors.New("boom") }
	if _, err := LatestNixpkgsRev("github:NixOS/nixpkgs/"+rev1, "x"); err == nil {
		t.Fatal("want error")
	}
}
