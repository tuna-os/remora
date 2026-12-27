package shim

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestScriptPerPM(t *testing.T) {
	cases := []struct{ pm, name, mustHave string }{
		{"dnf", "dnf", "install|in) op=install"},
		{"apt", "apt-get", "/usr/bin/apt-get"},
		{"zypper", "zypper", "remove|rm|erase|purge"},
		{"pacman", "pacman", "-S|-Sy) op=install"},
		{"portage", "emerge", "--unmerge|-C|--depclean"},
		{"apk", "apk", "add) op=install"},
	}
	for _, c := range cases {
		s, err := Script(c.pm, c.name)
		if err != nil {
			t.Fatalf("%s: %v", c.pm, err)
		}
		if !strings.Contains(s, c.mustHave) {
			t.Errorf("%s shim missing %q", c.pm, c.mustHave)
		}
		if !strings.Contains(s, "remora shim for "+c.name) {
			t.Errorf("%s shim missing ownership marker", c.name)
		}
	}
}

func TestScriptUnknownPM(t *testing.T) {
	if _, err := Script("nix", "nix-env"); err == nil {
		t.Fatal("expected error for unknown pm")
	}
}

// TestShimBehaviour runs the generated dnf shim with a fake "real" binary
// and asserts pass-through vs redirect behaviour.
func TestShimBehaviour(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	script, err := Script("dnf", "dnf")
	if err != nil {
		t.Fatal(err)
	}
	// Point the shim at a fake real dnf that echoes its args.
	fake := filepath.Join(dir, "real-dnf")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho REAL:$@\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script = strings.Replace(script, "/usr/bin/dnf /usr/sbin/dnf /sbin/dnf /bin/dnf", fake, 1)
	shimPath := filepath.Join(dir, "dnf")
	if err := os.WriteFile(shimPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	// Read-only subcommand passes through.
	out, err := exec.Command(shimPath, "search", "htop").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "REAL:search htop") {
		t.Fatalf("search should pass through, got %q err=%v", out, err)
	}

	// install is intercepted, exits 1 (non-interactive), mentions remora.
	cmd := exec.Command(shimPath, "install", "htop")
	cmd.Stdin = nil
	out, err = cmd.CombinedOutput()
	if err == nil {
		t.Fatal("install should exit non-zero when not confirmed")
	}
	if !strings.Contains(string(out), "remora install htop") {
		t.Fatalf("install output should point at remora, got %q", out)
	}

	// upgrade points at remora build.
	out, _ = exec.Command(shimPath, "upgrade").CombinedOutput()
	if !strings.Contains(string(out), "remora build") {
		t.Fatalf("upgrade output should point at remora build, got %q", out)
	}
}

// TestShimLeadingOptions runs the generated dnf and apt shims with option
// flags before or after the subcommand. Mutating subcommands must be
// intercepted whatever options precede them, the suggested remora command
// must carry no option words, and read-only calls must still reach the real
// binary.
func TestShimLeadingOptions(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	cases := []struct {
		pm       string
		args     []string
		real     bool   // reaches the real binary
		suggests string // exact "  remora ..." line expected when intercepted
	}{
		{"dnf", []string{"-y", "install", "vim"}, false, "  remora install vim"},
		{"apt", []string{"-y", "install", "vim"}, false, "  remora install vim"},
		{"apt", []string{"install", "-y", "vim"}, false, "  remora install vim"},
		{"dnf", []string{"--assumeyes", "--refresh", "remove", "vim", "-q"}, false, "  remora remove vim"},
		{"apk", []string{"-q", "add", "vim"}, false, "  remora install vim"},
		{"dnf", []string{"search", "vim"}, true, ""},
		{"dnf", []string{"-y", "search", "vim"}, true, ""},
		{"dnf", []string{"--version"}, true, ""},
		{"apt", []string{"install", "--help"}, true, ""},
		{"apt", []string{"-h"}, true, ""},
	}
	for _, c := range cases {
		t.Run(c.pm+" "+strings.Join(c.args, " "), func(t *testing.T) {
			dir := t.TempDir()
			script, err := Script(c.pm, c.pm)
			if err != nil {
				t.Fatal(err)
			}
			fake := filepath.Join(dir, "real-"+c.pm)
			if err := os.WriteFile(fake, []byte("#!/bin/sh\necho REAL:$@\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			paths := "/usr/bin/" + c.pm + " /usr/sbin/" + c.pm + " /sbin/" + c.pm + " /bin/" + c.pm
			if !strings.Contains(script, paths) {
				t.Fatalf("shim real-binary search list not found")
			}
			script = strings.Replace(script, paths, fake, 1)
			shimPath := filepath.Join(dir, c.pm)
			if err := os.WriteFile(shimPath, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(shimPath, c.args...)
			cmd.Stdin = nil
			out, err := cmd.CombinedOutput()
			reached := strings.Contains(string(out), "REAL:")
			if reached != c.real {
				t.Fatalf("reached real binary = %v, want %v; output %q", reached, c.real, out)
			}
			if c.real {
				if want := "REAL:" + strings.Join(c.args, " "); !strings.Contains(string(out), want) {
					t.Fatalf("real binary args: got %q, want %q", out, want)
				}
				return
			}
			if err == nil {
				t.Fatal("intercepted call should exit non-zero when not confirmed")
			}
			if !slices.Contains(strings.Split(string(out), "\n"), c.suggests) {
				t.Fatalf("want suggestion line %q, got %q", c.suggests, out)
			}
		})
	}
}

func TestInstallRemoveRoundTrip(t *testing.T) {
	dir := t.TempDir()
	installed, err := Install(dir, "apt")
	if err != nil {
		t.Fatal(err)
	}
	if len(installed) != 2 {
		t.Fatalf("expected apt + apt-get shims, got %v", installed)
	}
	removed, err := Remove(dir)
	if err != nil || len(removed) != 2 {
		t.Fatalf("remove failed: %v %v", removed, err)
	}
}

func TestInstallRefusesForeignFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "zypper"), []byte("#!/bin/sh\n# the real thing\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(dir, "zypper"); err == nil {
		t.Fatal("must refuse to overwrite a non-shim file")
	}
}

func TestRemoveLeavesForeignFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pacman")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n# the real thing\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	removed, err := Remove(dir)
	if err != nil || len(removed) != 0 {
		t.Fatalf("must not remove foreign files: %v %v", removed, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("foreign file was deleted")
	}
}

func TestInstallReconcilesPreviousFamily(t *testing.T) {
	dir := t.TempDir()
	if _, err := Install(dir, "dnf"); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(dir, "apt"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dnf", "dnf5", "yum"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("stale %s shim remains after family transition", name)
		}
	}
	for _, name := range []string{"apt", "apt-get"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("desired %s shim missing: %v", name, err)
		}
	}
}

func TestRemoveIsFamilyIndependent(t *testing.T) {
	dir := t.TempDir()
	for _, pm := range []string{"dnf", "apt"} {
		for _, name := range names(pm) {
			script, err := Script(pm, name)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	removed, err := Remove(dir)
	if err != nil || len(removed) != 5 {
		t.Fatalf("remove did not clean every owned family: %v %v", removed, err)
	}
}
