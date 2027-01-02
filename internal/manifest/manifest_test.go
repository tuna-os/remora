package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
)

func TestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	m := &Manifest{Packages: []string{"vim", "htop"}, Schedule: "daily"}
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Packages) != 2 || got.Schedule != "daily" {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}

func TestAddRemoveDedup(t *testing.T) {
	m := &Manifest{}
	added := m.AddPackages([]string{"b", "a", "b", ""})
	if len(added) != 2 {
		t.Fatalf("added = %v, want [b a]", added)
	}
	if m.Packages[0] != "a" || m.Packages[1] != "b" {
		t.Fatalf("packages not sorted: %v", m.Packages)
	}
	if again := m.AddPackages([]string{"a"}); len(again) != 0 {
		t.Fatal("duplicate add should be a no-op")
	}
	removed := m.RemovePackages([]string{"a", "zzz"})
	if len(removed) != 1 || removed[0] != "a" {
		t.Fatalf("removed = %v, want [a]", removed)
	}
}

func TestValidateRejectsShellMetachars(t *testing.T) {
	m := &Manifest{Packages: []string{"vim; rm -rf /"}}
	if err := m.Validate(); err == nil {
		t.Fatal("expected rejection of package name with shell metacharacters")
	}
}

func TestLoadRejectsOptionPackage(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(Path(dir), []byte("packages: [--nogpgcheck, htop]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("expected rejection of option-looking package")
	}
}

func TestLoadForRemovalAllowsRemovingOptionPackage(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(Path(dir), []byte("packages: [--nogpgcheck, htop]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m, err := LoadForRemoval(dir)
	if err != nil {
		t.Fatalf("LoadForRemoval: %v", err)
	}
	if removed := m.RemovePackages([]string{"--nogpgcheck"}); len(removed) != 1 || removed[0] != "--nogpgcheck" {
		t.Fatalf("RemovePackages = %v, want [--nogpgcheck]", removed)
	}
	if err := m.Save(dir); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, err := Load(dir)
	if err != nil {
		t.Fatalf("Load after removal: %v", err)
	}
	if len(got.Packages) != 1 || got.Packages[0] != "htop" {
		t.Fatalf("packages after removal = %v, want [htop]", got.Packages)
	}
}

func TestValidateRejectsUnknownPM(t *testing.T) {
	m := &Manifest{PackageManager: "nix"}
	if err := m.Validate(); err == nil {
		t.Fatal("expected rejection of unknown package_manager")
	}
}

func TestValidateImageTag(t *testing.T) {
	for image, ok := range map[string]bool{
		"":                        true,
		"localhost/custom:v1":     true,
		"localhost/custom tag":    false,
		"localhost/custom:\"v1\"": false,
	} {
		if err := (&Manifest{Image: image}).Save(t.TempDir()); (err == nil) != ok {
			t.Errorf("Save with image %q: err = %v, want ok = %v", image, err, ok)
		}
	}
}

// TestValidateRejectsInjection covers fields that are interpolated verbatim
// into the generated Containerfile and systemd timer unit.
func TestValidateRejectsInjection(t *testing.T) {
	tests := []struct {
		name string
		m    Manifest
		ok   bool
	}{
		{"valid", Manifest{
			Base:     "quay.io/fedora/fedora-bootc:42",
			Schedule: "*-*-* 04:00:00",
			Image:    "localhost/custom:v1",
			Packages: []string{"vim", "git"},
			ExtraRun: []string{"dnf -y copr enable foo/bar", "echo REMORA_EOF_NOT"},
		}, true},
		{"valid base with digest", Manifest{Base: "quay.io/x/y@sha256:" + strings.Repeat("a", 64)}, true},
		{"valid multi-word schedule", Manifest{Schedule: "Mon..Fri *-*-* 04:00:00"}, true},
		{"base newline", Manifest{Base: "quay.io/x/y:1\nRUN touch /pwned"}, false},
		{"base carriage return", Manifest{Base: "quay.io/x/y:1\rRUN touch /pwned"}, false},
		{"base NUL", Manifest{Base: "quay.io/x/y:1\x00"}, false},
		{"base space", Manifest{Base: "quay.io/x/y:1 AS evil"}, false},
		{"base tab", Manifest{Base: "quay.io/x/y:1\tAS"}, false},
		{"schedule newline", Manifest{Schedule: "daily\n[Service]\nExecStart=/bin/true"}, false},
		{"schedule carriage return", Manifest{Schedule: "daily\r[Service]"}, false},
		{"schedule NUL", Manifest{Schedule: "daily\x00"}, false},
		{"image newline", Manifest{Image: "localhost/x:1\nRUN true"}, false},
		{"image carriage return", Manifest{Image: "localhost/x:1\rRUN true"}, false},
		{"image NUL", Manifest{Image: "localhost/x:1\x00"}, false},
		{"package newline", Manifest{Packages: []string{"vim\nRUN true"}}, false},
		{"package carriage return", Manifest{Packages: []string{"vim\rRUN"}}, false},
		{"package NUL", Manifest{Packages: []string{"vim\x00"}}, false},
		{"package escape", Manifest{Packages: []string{"vim\x1b"}}, false},
		{"extra_run heredoc terminator", Manifest{ExtraRun: []string{"REMORA_EOF"}}, false},
		{"extra_run padded heredoc terminator", Manifest{ExtraRun: []string{"  REMORA_EOF \t"}}, false},
		{"extra_run terminator line in multi-line entry", Manifest{ExtraRun: []string{"echo hi\nREMORA_EOF\nRUN true"}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.m.Validate(); (err == nil) != tt.ok {
				t.Errorf("Validate() err = %v, want ok = %v", err, tt.ok)
			}
		})
	}
}

func TestLoadRejectsInjectionInYAML(t *testing.T) {
	for name, doc := range map[string]string{
		"base":      "base: \"quay.io/x/y:1\\nRUN touch /pwned\"\n",
		"schedule":  "schedule: \"daily\\n[Service]\\nExecStart=/bin/true\"\n",
		"image":     "image: \"localhost/x:1\\r\"\n",
		"package":   "packages: [\"vim\\rRUN\"]\n",
		"extra_run": "extra_run: [REMORA_EOF]\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(Path(dir), []byte(doc), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(dir); err == nil {
				t.Fatalf("expected rejection of %s", doc)
			}
		})
	}
}

func TestDefaults(t *testing.T) {
	m := &Manifest{}
	if m.ImageTag() != "localhost/remora:latest" {
		t.Fatal("wrong default image tag:", m.ImageTag())
	}
	if m.OnCalendar() != "*-*-* 04:00:00" {
		t.Fatal("wrong default schedule:", m.OnCalendar())
	}
}

func TestBasePinRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if got := LoadBase(dir); got != "" {
		t.Fatalf("unwritten pin should read empty, got %q", got)
	}
	const ref = "quay.io/fedora/fedora-bootc@sha256:abc"
	if err := SaveBase(dir, ref); err != nil {
		t.Fatal(err)
	}
	if got := LoadBase(dir); got != ref {
		t.Errorf("LoadBase = %q, want %q", got, ref)
	}
	// The pin is a plain one-line file, readable and editable by hand.
	data, err := os.ReadFile(BasePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != ref+"\n" {
		t.Errorf("pin file = %q, want a single trailing newline", string(data))
	}
}

func TestSaveBaseCreatesDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "remora")
	if err := SaveBase(dir, "img@sha256:abc"); err != nil {
		t.Fatal(err)
	}
	if got := LoadBase(dir); got != "img@sha256:abc" {
		t.Errorf("got %q", got)
	}
}

// Moving the pin records the old one; re-saving the same pin (as
// ResolveBase does on every build) must not clobber that history.
func TestSaveBaseKeepsPrevious(t *testing.T) {
	dir := t.TempDir()
	if err := SaveBase(dir, "img@sha256:aaa"); err != nil {
		t.Fatal(err)
	}
	if got := LoadBasePrevious(dir); got != "" {
		t.Fatalf("first pin recorded a previous: %q", got)
	}
	if err := SaveBase(dir, "img@sha256:bbb"); err != nil {
		t.Fatal(err)
	}
	if got := LoadBasePrevious(dir); got != "img@sha256:aaa" {
		t.Fatalf("previous = %q, want img@sha256:aaa", got)
	}
	if err := SaveBase(dir, "img@sha256:bbb"); err != nil {
		t.Fatal(err)
	}
	if got := LoadBasePrevious(dir); got != "img@sha256:aaa" {
		t.Errorf("re-saving the same pin changed previous to %q", got)
	}
	if got := LoadBase(dir); got != "img@sha256:bbb" {
		t.Errorf("base = %q, want img@sha256:bbb", got)
	}
}

func TestValidateNix(t *testing.T) {
	const pin = "github:NixOS/nixpkgs/0123456789abcdef0123456789abcdef01234567"
	cases := []struct {
		name string
		nix  *Nix
		ok   bool
	}{
		{"valid", &Nix{Nixpkgs: pin, Packages: []string{"ripgrep", "python3Packages.requests"}}, true},
		{"branch not rev", &Nix{Nixpkgs: "github:NixOS/nixpkgs/nixos-unstable", Packages: []string{"ripgrep"}}, false},
		{"missing pin", &Nix{Packages: []string{"ripgrep"}}, false},
		{"no packages", &Nix{Nixpkgs: pin}, false},
		{"metacharacters", &Nix{Nixpkgs: pin, Packages: []string{`x"; rm -rf /`}}, false},
		{"empty segment", &Nix{Nixpkgs: pin, Packages: []string{"a..b"}}, false},
	}
	for _, c := range cases {
		err := (&Manifest{Nix: c.nix}).Validate()
		if (err == nil) != c.ok {
			t.Errorf("%s: err=%v, want ok=%v", c.name, err, c.ok)
		}
	}
}

func TestNixBranchValidation(t *testing.T) {
	base := func(b string) *Manifest {
		return &Manifest{Nix: &Nix{Nixpkgs: "github:NixOS/nixpkgs/" + strings.Repeat("a", 40), Branch: b, Packages: []string{"ripgrep"}}}
	}
	for _, ok := range []string{"", "nixos-unstable", "release-25.05", "feat/x"} {
		if err := base(ok).Validate(); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"-x", "a b", "a;b", "$x"} {
		if err := base(bad).Validate(); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func FuzzManifestLoad(f *testing.F) {
	for _, s := range []string{
		"",
		"packages: [vim, git]\n",
		"package_manager: bogus\n",
		"packages: ['a b']\n",
		"nix:\n  nixpkgs: github:NixOS/nixpkgs/0123456789abcdef0123456789abcdef01234567\n  packages: [ripgrep]\n",
		"nix:\n  nixpkgs: master\n",
		"image: \"a b\"\n",
		"base: \"quay.io/x/y:1\\nRUN touch /pwned\"\n",
		"base: \"quay.io/x/y:1\\rRUN true\"\n",
		"schedule: \"daily\\n[Service]\\nExecStart=/bin/true\"\n",
		"schedule: \"daily\\r[Service]\"\n",
		"image: \"localhost/x:1\\nRUN true\"\n",
		"image: \"localhost/x:1\\r\"\n",
		"packages: [\"vim\\rRUN\"]\n",
		"packages: [\"vim\\nRUN\"]\n",
		"extra_run: [REMORA_EOF]\n",
		"{{{",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := t.TempDir()
		if err := os.WriteFile(Path(dir), data, 0o644); err != nil {
			t.Fatal(err)
		}
		m, err := Load(dir)
		if err != nil {
			return
		}
		if m == nil {
			t.Fatal("nil manifest with nil error")
		}
		if err := m.Validate(); err != nil {
			t.Fatalf("loaded manifest fails Validate: %v", err)
		}
		hasControl := func(v string) bool { return strings.ContainsFunc(v, unicode.IsControl) }
		for name, v := range map[string]string{"base": m.Base, "schedule": m.Schedule, "image": m.Image} {
			if hasControl(v) {
				t.Fatalf("accepted %s with control characters: %q", name, v)
			}
		}
		for _, pkg := range m.Packages {
			if hasControl(pkg) {
				t.Fatalf("accepted package with control characters: %q", pkg)
			}
		}
		for _, run := range m.ExtraRun {
			for _, line := range strings.Split(run, "\n") {
				if strings.TrimSpace(line) == "REMORA_EOF" {
					t.Fatalf("accepted extra_run with heredoc terminator: %q", run)
				}
			}
		}
		if m.ImageTag() == "" || m.OnCalendar() == "" {
			t.Fatal("empty defaults")
		}
		if m.Nix != nil && m.Nix.BranchOrDefault() == "" {
			t.Fatal("empty nix branch")
		}
	})
}

func TestValidateRemoveAndLockBase(t *testing.T) {
	ok := &Manifest{Remove: []string{"toolbox"}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, m := range map[string]*Manifest{
		"option":        {Remove: []string{"--force"}},
		"metacharacter": {Remove: []string{"a;b"}},
		"locked remove": {LockBase: true, Remove: []string{"toolbox"}},
	} {
		if err := m.Validate(); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
