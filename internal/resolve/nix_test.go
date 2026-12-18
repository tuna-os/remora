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

func FuzzParseNixpkgsPin(f *testing.F) {
	for _, s := range []string{
		"github:NixOS/nixpkgs/" + rev1,
		"github:NixOS/nixpkgs/master",
		"github:NixOS/nixpkgs/" + rev1 + "\n",
		"github:a/b/" + strings.Repeat("A", 40),
		"",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, pin string) {
		o, r, v, err := ParseNixpkgsPin(pin)
		if err != nil {
			return
		}
		if o == "" || r == "" || v == "" {
			t.Fatalf("empty part from %q: %q %q %q", pin, o, r, v)
		}
		if strings.ContainsAny(v, " \t\r\n/") {
			t.Fatalf("rev %q has whitespace or slash", v)
		}
	})
}
