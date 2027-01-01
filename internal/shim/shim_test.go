package shim

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/remora/internal/pkgmgr"
)

func TestScriptPerPM(t *testing.T) {
	cases := []struct{ pm, name, mustHave string }{
		{"dnf", "dnf", "install|in) op=install"},
		{"apt", "apt-get", "/usr/bin/apt-get"},
		{"zypper", "zypper", "remove|rm|erase|purge"},
		{"pacman", "pacman", "-*S*) op=install"},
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

type leadingOptionCase struct {
	pm       string
	args     []string
	real     bool   // reaches the real binary
	suggests string // exact "  remora ..." line expected when intercepted
	notice   string // substring of the dropped-options notice, "" for none
}

func leadingOptionCases() []leadingOptionCase {
	return []leadingOptionCase{
		{"dnf", []string{"-y", "install", "vim"}, false, "  remora install vim", ""},
		{"apt", []string{"-y", "install", "vim"}, false, "  remora install vim", ""},
		{"apt", []string{"install", "-y", "vim"}, false, "  remora install vim", ""},
		{"dnf", []string{"--assumeyes", "--refresh", "remove", "vim", "-q"}, false, "  remora remove vim", "--refresh"},
		{"apk", []string{"-q", "add", "vim"}, false, "  remora install vim", ""},
		{"zypper", []string{"--non-interactive", "in", "vim"}, false, "  remora install vim", "--non-interactive"},
		{"zypper", []string{"-n", "remove", "vim"}, false, "  remora remove vim", "-n"},
		// Options with a separate value, before and after the subcommand.
		{"apt", []string{"-t", "bookworm", "install", "vim"}, false, "  remora install vim", "-t bookworm"},
		{"apt", []string{"-o", "APT::Get::Assume-Yes=true", "install", "vim"}, false, "  remora install vim", "-o APT::Get::Assume-Yes=true"},
		{"apt", []string{"install", "-t", "bookworm", "vim"}, false, "  remora install vim", "-t bookworm"},
		{"dnf", []string{"-c", "/etc/my.conf", "install", "vim"}, false, "  remora install vim", "-c /etc/my.conf"},
		{"dnf", []string{"install", "--enablerepo=extra", "vim"}, false, "  remora install vim", "--enablerepo=extra"},
		{"zypper", []string{"-C", "/tmp/cache", "in", "vim"}, false, "  remora install vim", "-C /tmp/cache"},
		{"zypper", []string{"in", "-t", "pattern", "devel_basis"}, false, "  remora install devel_basis", "-t pattern"},
		{"apk", []string{"-p", "/root", "add", "vim"}, false, "  remora install vim", "-p /root"},
		{"apk", []string{"add", "-t", ".build", "gcc"}, false, "  remora install gcc", "-t .build"},
		{"apt", []string{"install", "--no-install-recommends", "vim"}, false, "  remora install vim", "--no-install-recommends"},
		// Long forms of value options, before and after the subcommand.
		{"apt", []string{"install", "--target-release", "bookworm", "vim"}, false, "  remora install vim", "--target-release bookworm"},
		{"apt", []string{"--target-release", "bookworm", "install", "vim"}, false, "  remora install vim", "--target-release bookworm"},
		{"apt", []string{"--default-release", "bookworm", "install", "vim"}, false, "  remora install vim", "--default-release bookworm"},
		{"apt", []string{"install", "--default-release", "bookworm", "vim"}, false, "  remora install vim", "--default-release bookworm"},
		{"apt", []string{"install", "--option", "K=V", "vim"}, false, "  remora install vim", "--option K=V"},
		{"apt", []string{"--option", "K=V", "install", "vim"}, false, "  remora install vim", "--option K=V"},
		{"apt", []string{"--config-file", "/etc/x.conf", "install", "vim"}, false, "  remora install vim", "--config-file /etc/x.conf"},
		{"apt", []string{"--host-architecture", "arm64", "install", "vim"}, false, "  remora install vim", "--host-architecture arm64"},
		{"apt", []string{"install", "--target-release=bookworm", "vim"}, false, "  remora install vim", "--target-release=bookworm"},
		// More value options per family.
		{"dnf", []string{"-d", "1", "install", "vim"}, false, "  remora install vim", "-d 1"},
		{"dnf", []string{"--debuglevel", "1", "install", "vim"}, false, "  remora install vim", "--debuglevel 1"},
		{"dnf", []string{"-e", "1", "install", "vim"}, false, "  remora install vim", "-e 1"},
		{"dnf", []string{"--disableplugin", "foo", "install", "vim"}, false, "  remora install vim", "--disableplugin foo"},
		{"dnf", []string{"install", "--enableplugin", "foo", "vim"}, false, "  remora install vim", "--enableplugin foo"},
		{"dnf", []string{"--disableexcludes", "all", "remove", "vim"}, false, "  remora remove vim", "--disableexcludes all"},
		{"dnf", []string{"--color", "never", "install", "vim"}, false, "  remora install vim", "--color never"},
		{"dnf", []string{"--rpmverbosity", "debug", "install", "vim"}, false, "  remora install vim", "--rpmverbosity debug"},
		{"dnf", []string{"-x", "foo", "install", "vim"}, false, "  remora install vim", "-x foo"},
		{"zypper", []string{"--from", "myrepo", "in", "vim"}, false, "  remora install vim", "--from myrepo"},
		{"zypper", []string{"in", "--plus-repo", "http://x/y", "vim"}, false, "  remora install vim", "--plus-repo http://x/y"},
		{"zypper", []string{"--userdata", "u1", "in", "vim"}, false, "  remora install vim", "--userdata u1"},
		{"zypper", []string{"in", "--priority", "50", "vim"}, false, "  remora install vim", "--priority 50"},
		{"apk", []string{"-A", "x86_64", "add", "vim"}, false, "  remora install vim", "-A x86_64"},
		{"apk", []string{"--arch", "x86_64", "add", "vim"}, false, "  remora install vim", "--arch x86_64"},
		{"apk", []string{"--cache-dir", "/c", "add", "vim"}, false, "  remora install vim", "--cache-dir /c"},
		{"apk", []string{"add", "--wait", "10", "vim"}, false, "  remora install vim", "--wait 10"},
		// Value options the families added later (dnf5, dnf4, apt 3.x,
		// zypper), before and after the subcommand, so that no value leaks
		// into the package list.
		{"dnf", []string{"--enable-repo", "foo", "install", "vim"}, false, "  remora install vim", "--enable-repo foo"},
		{"dnf", []string{"install", "--enable-repo", "foo", "vim"}, false, "  remora install vim", "--enable-repo foo"},
		{"dnf", []string{"--disable-repo", "foo", "install", "vim"}, false, "  remora install vim", "--disable-repo foo"},
		{"dnf", []string{"install", "--disable-repo", "foo", "vim"}, false, "  remora install vim", "--disable-repo foo"},
		{"dnf", []string{"--enable-plugin", "x", "install", "vim"}, false, "  remora install vim", "--enable-plugin x"},
		{"dnf", []string{"install", "--enable-plugin", "x", "vim"}, false, "  remora install vim", "--enable-plugin x"},
		{"dnf", []string{"--disable-plugin", "x", "install", "vim"}, false, "  remora install vim", "--disable-plugin x"},
		{"dnf", []string{"install", "--disable-plugin", "x", "vim"}, false, "  remora install vim", "--disable-plugin x"},
		{"dnf", []string{"--setvar", "a=b", "install", "vim"}, false, "  remora install vim", "--setvar a=b"},
		{"dnf", []string{"install", "--setvar", "a=b", "vim"}, false, "  remora install vim", "--setvar a=b"},
		{"dnf", []string{"--releasever-major", "9", "install", "vim"}, false, "  remora install vim", "--releasever-major 9"},
		{"dnf", []string{"install", "--releasever-minor", "2", "vim"}, false, "  remora install vim", "--releasever-minor 2"},
		{"dnf", []string{"--allow-vendor-change-to", "V", "install", "vim"}, false, "  remora install vim", "--allow-vendor-change-to V"},
		{"dnf", []string{"install", "--with-vendor-policy", "P", "vim"}, false, "  remora install vim", "--with-vendor-policy P"},
		{"dnf", []string{"-R", "5", "install", "vim"}, false, "  remora install vim", "-R 5"},
		{"dnf", []string{"install", "-R", "5", "vim"}, false, "  remora install vim", "-R 5"},
		{"dnf", []string{"--randomwait", "5", "install", "vim"}, false, "  remora install vim", "--randomwait 5"},
		{"dnf", []string{"install", "--randomwait", "5", "vim"}, false, "  remora install vim", "--randomwait 5"},
		{"apt", []string{"--solver", "3.0", "install", "vim"}, false, "  remora install vim", "--solver 3.0"},
		{"apt", []string{"install", "--solver", "3.0", "vim"}, false, "  remora install vim", "--solver 3.0"},
		{"apt", []string{"-S", "20220102T030405Z", "install", "vim"}, false, "  remora install vim", "-S 20220102T030405Z"},
		{"apt", []string{"install", "--snapshot", "20220102T030405Z", "vim"}, false, "  remora install vim", "--snapshot 20220102T030405Z"},
		{"apt", []string{"install", "--comment", "why", "vim"}, false, "  remora install vim", "--comment why"},
		{"zypper", []string{"-p", "http://x", "install", "vim"}, false, "  remora install vim", "-p http://x"},
		{"zypper", []string{"in", "-p", "http://x", "vim"}, false, "  remora install vim", "-p http://x"},
		{"zypper", []string{"--plus-repo", "http://x", "in", "vim"}, false, "  remora install vim", "--plus-repo http://x"},
		{"zypper", []string{"-s", "11", "in", "vim"}, false, "  remora install vim", "-s 11"},
		{"zypper", []string{"in", "--download", "in-advance", "vim"}, false, "  remora install vim", "--download in-advance"},
		{"apk", []string{"--repository-config", "/etc/r", "add", "vim"}, false, "  remora install vim", "--repository-config /etc/r"},
		// zypper reads some letters by side: `-C` is `--cache-dir DIR` before
		// the subcommand and the boolean `--capability` after it, and `-D`
		// is `--reposd-dir DIR` before it and the read-only `--dry-run`
		// after it. `-t` is `--terse` before it and `--type TYPE` after it.
		{"zypper", []string{"in", "-C", "vim"}, false, "  remora install vim", "-C"},
		{"zypper", []string{"remove", "-R", "vim"}, false, "  remora remove vim", "-R"},
		{"zypper", []string{"-R", "/root", "in", "vim"}, false, "  remora install vim", "-R /root"},
		{"zypper", []string{"-D", "/etc/zypp/r.d", "in", "vim"}, false, "  remora install vim", "-D /etc/zypp/r.d"},
		{"zypper", []string{"-t", "in", "vim"}, false, "  remora install vim", "-t"},
		{"zypper", []string{"in", "-r", "myrepo", "vim"}, false, "  remora install vim", "-r myrepo"},
		// Bundled short flags: a read-only letter anywhere in the bundle
		// passes through, a value letter takes the next word, and a bundle
		// of -y/-q only is silent.
		{"apt", []string{"-sy", "install", "vim"}, true, "", ""},
		{"apt", []string{"-qs", "install", "vim"}, true, "", ""},
		{"apt", []string{"install", "-ys", "vim"}, true, "", ""},
		{"apt", []string{"-yqs", "install", "vim"}, true, "", ""},
		{"apt", []string{"-yd", "install", "vim"}, true, "", ""},
		{"apk", []string{"-qs", "add", "vim"}, true, "", ""},
		{"zypper", []string{"in", "-nD", "vim"}, true, "", ""},
		{"dnf", []string{"-yh"}, true, "", ""},
		{"apt", []string{"-yq", "install", "vim"}, false, "  remora install vim", ""},
		{"apt", []string{"-qqy", "install", "vim"}, false, "  remora install vim", ""},
		{"apt", []string{"-yt", "bookworm", "install", "vim"}, false, "  remora install vim", "-yt bookworm"},
		{"apt", []string{"install", "-yt", "bookworm", "vim"}, false, "  remora install vim", "-yt bookworm"},
		{"apt", []string{"-ytbookworm", "install", "vim"}, false, "  remora install vim", "-ytbookworm"},
		{"dnf", []string{"-yd", "1", "install", "vim"}, false, "  remora install vim", "-yd 1"},
		{"dnf", []string{"-yC", "install", "vim"}, false, "  remora install vim", "-yC"},
		// The bundled letter after a value letter is part of the value.
		{"apt", []string{"-os", "install", "vim"}, false, "  remora install vim", "-os"},
		// A lone dash is dropped, not passed as a package name.
		{"apt", []string{"install", "-", "vim"}, false, "  remora install vim", "-"},
		// `--` ends option parsing.
		{"apt", []string{"install", "--", "-x", "vim"}, false, "  remora install vim", "-x"},
		{"apt", []string{"--", "install", "vim"}, false, "  remora install vim", ""},
		// Read-only calls reach the real binary.
		{"dnf", []string{"search", "vim"}, true, "", ""},
		{"dnf", []string{"-y", "search", "vim"}, true, "", ""},
		{"dnf", []string{"--version"}, true, "", ""},
		{"apt", []string{"install", "--help"}, true, "", ""},
		{"apt", []string{"-h"}, true, "", ""},
		{"apt", []string{"-t", "bookworm", "search", "vim"}, true, "", ""},
		{"apt", []string{"-o", "K=V", "show", "vim"}, true, "", ""},
		// Dry-run and simulate flags are read-only and pass through.
		{"apt", []string{"install", "-s", "vim"}, true, "", ""},
		{"apt", []string{"-s", "install", "vim"}, true, "", ""},
		{"apt", []string{"install", "--simulate", "vim"}, true, "", ""},
		{"apt", []string{"--dry-run", "install", "vim"}, true, "", ""},
		{"apt", []string{"install", "--print-uris", "vim"}, true, "", ""},
		{"dnf", []string{"install", "--assumeno", "vim"}, true, "", ""},
		{"dnf", []string{"install", "--downloadonly", "vim"}, true, "", ""},
		{"zypper", []string{"--dry-run", "in", "vim"}, true, "", ""},
		{"zypper", []string{"in", "-D", "vim"}, true, "", ""},
		{"apk", []string{"add", "-s", "vim"}, true, "", ""},
		// A value that looks like a read-only flag is a value, not a flag.
		{"apt", []string{"install", "-o", "-s", "vim"}, false, "  remora install vim", "-o -s"},
		// After `--` a dash-leading word is dropped, not passed as a package name.
		{"apt", []string{"install", "--", "-s", "vim"}, false, "  remora install vim", "-s"},
		// pacman and emerge: only package names reach remora.
		{"portage", []string{"vim", "--ask", "htop"}, false, "  remora install vim htop", "--ask"},
		{"portage", []string{"--unmerge", "vim", "-q"}, false, "  remora remove vim", ""},
		// Values of options, required or optional, are not package names.
		{"portage", []string{"vim", "--exclude", "foo"}, false, "  remora install vim", "--exclude foo"},
		{"portage", []string{"vim", "-X", "foo"}, false, "  remora install vim", "-X foo"},
		{"portage", []string{"vim", "--jobs", "4", "--ask", "n"}, false, "  remora install vim", "--jobs 4 --ask n"},
		{"portage", []string{"-C", "--deep", "2", "vim"}, false, "  remora remove vim", "--deep 2"},
		{"pacman", []string{"-S", "--ignore", "foo", "vim"}, false, "  remora install vim", "--ignore foo"},
		{"pacman", []string{"-S", "-b", "/db", "vim"}, false, "  remora install vim", "-b /db"},
		{"pacman", []string{"-R", "--root", "/mnt", "vim"}, false, "  remora remove vim", "--root /mnt"},
		{"portage", []string{"vim", "--circular-deps-report", "json"}, false, "  remora install vim", "--circular-deps-report json"},
		{"portage", []string{"vim", "--circular-deps-report", "text"}, false, "  remora install vim", "--circular-deps-report text"},
		// "text" and "json" are package names after any other option.
		{"portage", []string{"--ask", "json", "text"}, true, "", ""},
		{"portage", []string{"vim", "--ask", "json"}, false, "  remora install vim json", "--ask"},
		// "-s" is recursive for -R and a search for -S.
		{"pacman", []string{"-R", "-s", "vim"}, false, "  remora remove vim", "-s"},
		{"pacman", []string{"-S", "-s", "vim"}, true, "", ""},
		{"pacman", []string{"-S", "--info", "vim"}, true, "", ""},
		// Pretend, print, help and fetch-only calls reach the real binary.
		{"portage", []string{"vim", "--pretend"}, true, "", ""},
		{"portage", []string{"vim", "-avp"}, true, "", ""},
		{"portage", []string{"-C", "vim", "-p"}, true, "", ""},
		{"portage", []string{"--update", "--pretend", "@world"}, true, "", ""},
		{"portage", []string{"vim", "--help"}, true, "", ""},
		{"portage", []string{"vim", "--fetchonly"}, true, "", ""},
		// A later action is not an install.
		{"portage", []string{"vim", "--unmerge"}, true, "", ""},
		{"portage", []string{"vim", "--clean"}, true, "", ""},
		{"portage", []string{"vim", "--status"}, true, "", ""},
		{"portage", []string{"vim", "--sync"}, true, "", ""},
		// --deselect (-W) is an action unless another one is given or its
		// value is "n".
		{"portage", []string{"vim", "--deselect"}, true, "", ""},
		{"portage", []string{"vim", "--deselect", "y"}, true, "", ""},
		{"portage", []string{"vim", "--deselect=y"}, true, "", ""},
		{"portage", []string{"vim", "-vW"}, true, "", ""},
		{"portage", []string{"vim", "--deselect", "n"}, false, "  remora install vim", "--deselect n"},
		{"portage", []string{"vim", "--deselect=n"}, false, "  remora install vim", "--deselect=n"},
		{"portage", []string{"vim", "-W", "n"}, false, "  remora install vim", "-W n"},
		{"portage", []string{"-C", "--deselect", "vim"}, false, "  remora remove vim", "--deselect"},
		{"portage", []string{"-C", "-W", "y", "vim"}, false, "  remora remove vim", "-W y"},
		// Without a package there is no install to suggest.
		{"pacman", []string{"-Sy"}, true, "", ""},
		{"pacman", []string{"-S", "-y"}, true, "", ""},
		{"pacman", []string{"-S", "--refresh", "--noconfirm"}, true, "", ""},
		{"pacman", []string{"-S", "-p", "vim"}, true, "", ""},
		{"pacman", []string{"-S", "vim", "--print"}, true, "", ""},
		{"pacman", []string{"-R", "--print-format=%n", "vim"}, true, "", ""},
		{"pacman", []string{"-Syu", "--print"}, true, "", ""},
		{"pacman", []string{"-S", "-h"}, true, "", ""},
		// Other spellings of upgrade and remove. pacman bundles its letters
		// in any order.
		{"apt", []string{"full-upgrade"}, false, "  remora build", ""},
		{"zypper", []string{"up"}, false, "  remora build", ""},
		{"pacman", []string{"-Syyu"}, false, "  remora build", ""},
		{"pacman", []string{"-Syuu"}, false, "  remora build", ""},
		{"pacman", []string{"-ySu"}, false, "  remora build", ""},
		{"pacman", []string{"-Syy", "vim"}, false, "  remora install vim", ""},
		{"pacman", []string{"-Rsn", "vim"}, false, "  remora remove vim", ""},
		{"pacman", []string{"-Rcns", "vim"}, false, "  remora remove vim", ""},
		{"pacman", []string{"-Ss", "vim"}, true, "", ""},
		{"pacman", []string{"-Si", "vim"}, true, "", ""},
		{"pacman", []string{"-Sl"}, true, "", ""},
		{"pacman", []string{"-Sg"}, true, "", ""},
		{"pacman", []string{"-Sp", "vim"}, true, "", ""},
		{"pacman", []string{"-Sw", "vim"}, true, "", ""},
		{"pacman", []string{"-Sc"}, true, "", ""},
		{"pacman", []string{"-Syuw"}, true, "", ""},
		{"pacman", []string{"-Rp", "vim"}, true, "", ""},
		{"pacman", []string{"-Syy"}, true, "", ""},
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
	cases := leadingOptionCases()
	for _, c := range cases {
		t.Run(c.pm+" "+strings.Join(c.args, " "), func(t *testing.T) {
			dir := t.TempDir()
			name := names(c.pm)[0]
			script, err := Script(c.pm, name)
			if err != nil {
				t.Fatal(err)
			}
			fake := filepath.Join(dir, "real-"+name)
			if err := os.WriteFile(fake, []byte("#!/bin/sh\necho REAL:$@\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			paths := "/usr/bin/" + name + " /usr/sbin/" + name + " /sbin/" + name + " /bin/" + name
			if !strings.Contains(script, paths) {
				t.Fatalf("shim real-binary search list not found")
			}
			script = strings.Replace(script, paths, fake, 1)
			shimPath := filepath.Join(dir, name)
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
			hasNotice := strings.Contains(string(out), "these are not passed on:")
			if (c.notice != "") != hasNotice {
				t.Fatalf("dropped-options notice present = %v, want %v; output %q", hasNotice, c.notice != "", out)
			}
			if c.notice != "" && !strings.Contains(string(out), c.notice) {
				t.Fatalf("notice should mention %q, got %q", c.notice, out)
			}
		})
	}
}

// TestShimValueOptionsStayOutOfPackages runs every value option a scanSpec
// lists, before and after the subcommand, and checks that the value neither
// hides the subcommand nor reaches remora as a package name. A new entry in a
// list is covered without a new table row.
func TestShimValueOptionsStayOutOfPackages(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	install := map[string]string{"dnf": "install", "zypper": "install", "apt": "install", "apk": "add"}
	for _, pm := range []string{"dnf", "zypper", "apt", "apk"} {
		dir := t.TempDir()
		script, err := Script(pm, pm)
		if err != nil {
			t.Fatal(err)
		}
		fake := filepath.Join(dir, "real-"+pm)
		if err := os.WriteFile(fake, []byte("#!/bin/sh\necho REAL:$@\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		script = strings.Replace(script, "/usr/bin/"+pm+" /usr/sbin/"+pm+" /sbin/"+pm+" /bin/"+pm, fake, 1)
		shimPath := filepath.Join(dir, pm)
		if err := os.WriteFile(shimPath, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		spec := scanSpecs[pm]
		opts := strings.Split(spec.valueLong, "|")
		for _, group := range []string{spec.valueShort, spec.valueShortBefore, spec.valueShortAfter} {
			for _, l := range strings.Split(group, "|") {
				if l != "" {
					opts = append(opts, "-"+l)
				}
			}
		}
		for _, opt := range opts {
			for _, before := range []bool{true, false} {
				pos := "after"
				if before {
					pos = "before"
				}
				// A short letter that only takes a value on one side of the
				// subcommand is not asserted on the other.
				if len(opt) == 2 && !sideTakesValue(spec, opt[1:], before) {
					continue
				}
				args := []string{opt, "VALUE", install[pm], "vim"}
				if !before {
					args = []string{install[pm], opt, "VALUE", "vim"}
				}
				t.Run(pm+" "+pos+" "+opt, func(t *testing.T) {
					out, err := exec.Command(shimPath, args...).CombinedOutput()
					if err == nil || strings.Contains(string(out), "REAL:") {
						t.Fatalf("%v should be intercepted, got %q err=%v", args, out, err)
					}
					want := "  remora install vim"
					if !slices.Contains(strings.Split(string(out), "\n"), want) {
						t.Fatalf("%v: want suggestion %q, got %q", args, want, out)
					}
				})
			}
		}
	}
}

// sideTakesValue reports whether the short option letter takes a value on
// one side of the subcommand.
func sideTakesValue(s scanSpec, letter string, before bool) bool {
	groups := []string{s.valueShort, s.valueShortAfter}
	if before {
		groups = []string{s.valueShort, s.valueShortBefore}
	}
	for _, g := range groups {
		if slices.Contains(strings.Split(g, "|"), letter) {
			return true
		}
	}
	return false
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

type upgradeCase struct {
	pm   string
	args []string
	want string
}

func upgradeCases() []upgradeCase {
	return []upgradeCase{
		{"pacman", []string{"-Syu", "--noconfirm"}, "build"},
		{"pacman", []string{"-Su", "foo"}, "build"},
		{"pacman", []string{"-S", "-u"}, "build"},
		{"pacman", []string{"-S", "-yu"}, "build"},
		{"pacman", []string{"-S", "--sysupgrade"}, "build"},
		{"pacman", []string{"-Sy", "-u", "--noconfirm"}, "build"},
		{"pacman", []string{"-S", "--refresh", "--sysupgrade", "vim"}, "build"},
		{"pacman", []string{"-S", "-uy", "vim"}, "build"},
		// "-u" is --unneeded for a removal.
		{"pacman", []string{"-R", "-u", "vim"}, "remove vim"},
		{"portage", []string{"--sync"}, "build"},
		{"portage", []string{"--update", "--deep", "@world"}, "build"},
		{"portage", []string{"-uDN", "@world"}, "build"},
		{"dnf", []string{"upgrade", "vim"}, "build"},
		{"apt", []string{"dist-upgrade", "-y", "vim"}, "build"},
		{"zypper", []string{"dup", "vim"}, "build"},
		{"apk", []string{"upgrade", "vim"}, "build"},
		{"dnf", []string{"install", "vim"}, "install vim"},
		{"pacman", []string{"-R", "vim"}, "remove vim"},
		{"pacman", []string{"-S", "--noconfirm", "vim"}, "install vim"},
		{"pacman", []string{"-S", "--needed", "vim"}, "install vim"},
		{"portage", []string{"vim"}, "install vim"},
		{"portage", []string{"vim", "htop"}, "install vim htop"},
		{"portage", []string{"-C", "--ask", "vim"}, "remove vim"},
	}
}

// TestShimUpgradeDropsArgsForRemoraBuild runs the shims' upgrade path with the
// arguments users habitually add (`pacman -Syu --noconfirm`, `emerge --update
// --deep @world`, `dnf upgrade vim`) and answers the prompt. `remora build`
// takes no arguments, so the shim must call it bare, while install and remove
// keep theirs.
func TestShimUpgradeDropsArgsForRemoraBuild(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	cases := upgradeCases()
	for _, c := range cases {
		t.Run(c.pm+" "+strings.Join(c.args, " "), func(t *testing.T) {
			dir := t.TempDir()
			name := c.pm
			if c.pm == "portage" {
				name = "emerge"
			}
			script, err := Script(c.pm, name)
			if err != nil {
				t.Fatal(err)
			}
			// Point the shim at a fake real package manager, and skip the
			// terminal check: the prompt only appears on a terminal.
			fakeReal := filepath.Join(dir, "real-"+name)
			if err := os.WriteFile(fakeReal, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			script = strings.Replace(script, "/usr/bin/"+name+" /usr/sbin/"+name+" /sbin/"+name+" /bin/"+name, fakeReal, 1)
			script = strings.Replace(script, `[ -t 0 ] && [ -t 2 ]`, `true`, 1)
			shimPath := filepath.Join(dir, name)
			if err := os.WriteFile(shimPath, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(dir, "remora.log")
			fake := "#!/bin/sh\necho \"$*\" >> " + log + "\n"
			if err := os.WriteFile(filepath.Join(dir, "remora"), []byte(fake), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(shimPath, c.args...)
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
			cmd.Stdin = strings.NewReader("y\n")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("shim failed: %v\n%s", err, out)
			}
			got, err := os.ReadFile(log)
			if err != nil {
				t.Fatalf("remora was not called: %v", err)
			}
			if strings.TrimSpace(string(got)) != c.want {
				t.Fatalf("remora called with %q, want %q", strings.TrimSpace(string(got)), c.want)
			}
		})
	}
}

// TestShimWithoutPackagesSuggestsUsage covers install and remove calls that
// name no package (`dnf autoremove`, `emerge --depclean`). `remora install`
// and `remora remove` reject an empty list, so the shim must show the usage
// form and neither suggest nor run the bare command.
func TestShimWithoutPackagesSuggestsUsage(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	cases := []struct {
		pm, name string
		args     []string
		op       string
	}{
		{"dnf", "dnf", []string{"autoremove"}, "remove"},
		{"apt", "apt", []string{"autoremove"}, "remove"},
		{"portage", "emerge", []string{"--depclean"}, "remove"},
		{"pacman", "pacman", []string{"-Rs"}, "remove"},
		{"apt", "apt", []string{"install"}, "install"},
	}
	for _, c := range cases {
		t.Run(c.name+" "+strings.Join(c.args, " "), func(t *testing.T) {
			dir := t.TempDir()
			script, err := Script(c.pm, c.name)
			if err != nil {
				t.Fatal(err)
			}
			fakeReal := filepath.Join(dir, "real-"+c.name)
			if err := os.WriteFile(fakeReal, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			script = strings.Replace(script, "/usr/bin/"+c.name+" /usr/sbin/"+c.name+" /sbin/"+c.name+" /bin/"+c.name, fakeReal, 1)
			script = strings.Replace(script, `[ -t 0 ] && [ -t 2 ]`, `true`, 1)
			shimPath := filepath.Join(dir, c.name)
			if err := os.WriteFile(shimPath, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(dir, "remora.log")
			fake := "#!/bin/sh\necho \"$*\" >> " + log + "\n"
			if err := os.WriteFile(filepath.Join(dir, "remora"), []byte(fake), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(shimPath, c.args...)
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
			cmd.Stdin = strings.NewReader("y\n")
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("want exit status 1, got %v\n%s", err, out)
			}
			if want := "remora " + c.op + " PKG..."; !strings.Contains(string(out), want) {
				t.Fatalf("want usage %q, got %q", want, out)
			}
			for _, line := range strings.Split(string(out), "\n") {
				if line == "  remora "+c.op || line == "  remora "+c.op+" " {
					t.Fatalf("must not suggest the bare command, got %q", out)
				}
			}
			if got, err := os.ReadFile(log); !os.IsNotExist(err) {
				t.Fatalf("remora must not be called, got %q err=%v", got, err)
			}
		})
	}
}

// FuzzShimScan runs the generated shims on arbitrary argv words, accepting the
// prompt, and checks that the script ends without a shell error and that
// remora only ever gets package names taken from the argv. The words of one
// input are separated by NUL, which no argument can contain.
func FuzzShimScan(f *testing.F) {
	if _, err := exec.LookPath("sh"); err != nil {
		f.Skip("no sh")
	}
	families := pkgmgr.Families()
	seed := func(pm string, args []string) {
		f.Add(uint8(slices.Index(families, pm)), strings.Join(args, "\x00"))
	}
	for _, c := range leadingOptionCases() {
		seed(c.pm, c.args)
	}
	for _, c := range upgradeCases() {
		seed(c.pm, c.args)
	}

	dir := f.TempDir()
	write := func(path, body string) {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			f.Fatal(err)
		}
	}
	fakeReal := filepath.Join(dir, "real")
	write(fakeReal, "#!/bin/sh\nexit 0\n")
	write(filepath.Join(dir, "remora"), "#!/bin/sh\nprintf '%s\\0' \"$@\" > \"$REMORA_LOG\"\n")
	shims := map[string]string{}
	for _, pm := range families {
		name := names(pm)[0]
		script, err := Script(pm, name)
		if err != nil {
			f.Fatal(err)
		}
		paths := "/usr/bin/" + name + " /usr/sbin/" + name + " /sbin/" + name + " /bin/" + name
		if !strings.Contains(script, paths) || !strings.Contains(script, `[ -t 0 ] && [ -t 2 ]`) {
			f.Fatalf("%s shim: real-binary search list or terminal check not found", pm)
		}
		script = strings.Replace(script, paths, fakeReal, 1)
		script = strings.Replace(script, `[ -t 0 ] && [ -t 2 ]`, `true`, 1)
		shims[pm] = filepath.Join(dir, name)
		write(shims[pm], script)
	}

	f.Fuzz(func(t *testing.T, family uint8, words string) {
		if len(words) > 4096 {
			t.Skip("longer than any real command line needs to be")
		}
		pm := families[int(family)%len(families)]
		args := strings.Split(words, "\x00")
		log := filepath.Join(t.TempDir(), "remora.log")

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var stderr strings.Builder
		cmd := exec.CommandContext(ctx, "sh", append([]string{shims[pm]}, args...)...)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "REMORA_LOG="+log)
		cmd.Stdin = strings.NewReader("y\n")
		cmd.Stderr = &stderr
		cmd.WaitDelay = time.Second
		err := cmd.Run()

		if ctx.Err() != nil {
			t.Fatalf("%s %q: shim hung", pm, args)
		}
		// A shell reports its own errors as "<script>: ...".
		if strings.Contains(stderr.String(), shims[pm]+":") {
			t.Fatalf("%s %q: shell error: %s", pm, args, stderr.String())
		}
		// The only deliberate failure is an install or remove without packages.
		if err != nil && (cmd.ProcessState.ExitCode() != 1 || !strings.Contains(stderr.String(), "remora needs package names")) {
			t.Fatalf("%s %q: %v: %s", pm, args, err, stderr.String())
		}

		got, err := os.ReadFile(log)
		if errors.Is(err, os.ErrNotExist) {
			return // remora was not called
		}
		if err != nil {
			t.Fatal(err)
		}
		// got is the operation and then the packages, each ended by NUL.
		call := strings.Split(strings.TrimSuffix(string(got), "\x00"), "\x00")
		for _, pkg := range call[1:] {
			if !slices.Contains(args, pkg) {
				t.Fatalf("%s %q: package %q is not in the argv", pm, args, pkg)
			}
			if strings.HasPrefix(pkg, "-") {
				t.Fatalf("%s %q: option %q passed as a package", pm, args, pkg)
			}
		}
	})
}

// TestBootcWrapper runs the wrapper with a fake bootc and a fake remora and
// asserts which of the two each call reaches.
func TestBootcWrapper(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	real := filepath.Join(dir, "real-bootc")
	if err := os.WriteFile(real, []byte("#!/bin/sh\necho BOOTC:$*\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeRemora := "#!/bin/sh\nif [ \"$1\" = layered ]; then exit \"$LAYERED_EXIT\"; fi\necho REMORA:$*\n"
	if err := os.WriteFile(filepath.Join(dir, "remora"), []byte(fakeRemora), 0o755); err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(BootcScript(), "/usr/bin/bootc /usr/sbin/bootc /sbin/bootc /bin/bootc", real, 1)
	wrapper := filepath.Join(dir, "bootc")
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		layered bool
		args    []string
		want    string
	}{
		{false, []string{"customize", "install", "htop"}, "REMORA:install htop"},
		{true, []string{"upgrade"}, "REMORA:upgrade"},
		{true, []string{"update"}, "REMORA:upgrade"},
		{false, []string{"upgrade"}, "BOOTC:upgrade"},
		{true, []string{"upgrade", "--check"}, "BOOTC:upgrade --check"},
		{true, []string{"status", "--json"}, "BOOTC:status --json"},
		{true, []string{"switch", "--transport=containers-storage", "x"}, "BOOTC:switch --transport=containers-storage x"},
		{true, nil, "BOOTC:"},
	}
	for _, c := range cases {
		cmd := exec.Command(wrapper, c.args...)
		exit := "1"
		if c.layered {
			exit = "0"
		}
		cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "LAYERED_EXIT="+exit)
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) != c.want {
			t.Errorf("layered=%v bootc %v = %q (err %v), want %q", c.layered, c.args, out, err, c.want)
		}
	}
}

func TestBootcWrapperInstallRemove(t *testing.T) {
	dir := t.TempDir()
	path, err := InstallBootc(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Installing package shims must leave the wrapper alone.
	if _, err := Install(dir, "dnf"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("package shims removed the bootc wrapper: %v", err)
	}
	removed, err := Remove(dir)
	if err != nil || !slices.Contains(removed, path) {
		t.Fatalf("Remove = %v, %v; want it to include %s", removed, err, path)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallBootc(dir); err == nil {
		t.Fatal("InstallBootc overwrote a foreign file")
	}
}
