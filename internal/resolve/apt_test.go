package resolve

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAptResolverName(t *testing.T) {
	r, ok := For("apt")
	if !ok {
		t.Fatal("apt should have a resolver")
	}
	if r.Name() == "" {
		t.Error("apt resolver must have a user-facing name")
	}
}

func TestAptResolverResolve_EmptyPackageList(t *testing.T) {
	r, _ := For("apt")
	if err := r.Resolve("base@sha256:abc", t.TempDir(), nil); err == nil {
		t.Fatal("expected an error resolving an empty package list")
	}
}

func TestAptResolverAvailable_NoPodman(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	if (aptResolver{}).Available("base@sha256:abc") {
		t.Error("Available with no podman on PATH: want false")
	}
}

func TestAptResolverAvailable_PodmanProbe(t *testing.T) {
	cases := []struct {
		name   string
		script string
		want   bool
	}{
		{"probe fails", "#!/bin/sh\nexit 1\n", false},
		{"probe succeeds", "#!/bin/sh\nexit 0\n", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			binDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(binDir, "podman"), []byte(c.script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir)
			if got := (aptResolver{}).Available("base@sha256:abc"); got != c.want {
				t.Errorf("Available = %v, want %v", got, c.want)
			}
		})
	}
}

func TestParseAptSimulate(t *testing.T) {
	cases := []struct {
		name    string
		out     string
		want    []string
		wantErr bool
	}{
		{
			name: "new installs and upgrades sorted deterministically",
			out: `NOTE: This is only a simulation!
Inst libtinfo6 [6.5-1] (6.5-2 Debian:13/trixie [amd64])
Inst htop (3.4.1-5 Debian:13/trixie [amd64])
Inst libhwloc15:amd64 (1:2.12.0~rc1-1 Debian:13/trixie [amd64])
Conf libtinfo6 (6.5-2 Debian:13/trixie [amd64])
Conf htop (3.4.1-5 Debian:13/trixie [amd64])
`,
			want: []string{
				"htop=3.4.1-5",
				"libhwloc15:amd64=1:2.12.0~rc1-1",
				"libtinfo6=6.5-2",
			},
		},
		{
			name: "already installed at latest version",
			out:  "NOTE: This is only a simulation!\n",
			want: []string{},
		},
		{
			name:    "malformed Inst line errors",
			out:     "Inst broken-line\n",
			wantErr: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseAptSimulate([]byte(c.out))
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, c.wantErr)
			}
			if c.wantErr {
				return
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func FuzzParseAptSimulate(f *testing.F) {
	for _, seed := range []string{
		"Inst htop (3.4.1-5 Debian:13/trixie [amd64])\n",
		"Inst libtinfo6 [6.5-1] (6.5-2 Debian:13/trixie [amd64])\n",
		"Inst libhwloc15:amd64 (1:2.12.0~rc1-1 Debian:13/trixie [amd64])\n",
		"Inst broken-line\n",
		"Inst  (1.0 Debian:13/trixie [amd64])\n",
		"Inst htop ()\n",
		"Inst p (1)\n",
		"Inst invalid! (1.0 Debian:13/trixie [amd64])\n",
		"Inst htop (not-a-version Debian:13/trixie [amd64])\n",
	} {
		f.Add([]byte(seed))
	}

	f.Fuzz(func(t *testing.T, out []byte) {
		specs, err := parseAptSimulate(out)
		if err != nil {
			return
		}
		if !slices.IsSorted(specs) {
			t.Fatalf("successful result is not sorted: %q", specs)
		}
		for _, spec := range specs {
			if !validAptLockSpec(spec) {
				t.Fatalf("successful result contains invalid package spec %q", spec)
			}
		}
	})
}

func validAptLockSpec(spec string) bool {
	pkg, version, ok := strings.Cut(spec, "=")
	if !ok || strings.Contains(version, "=") {
		return false
	}
	name, arch, hasArch := strings.Cut(pkg, ":")
	if !validAptToken(name, func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '.' || c == '-'
	}) {
		return false
	}
	if hasArch && !validAptToken(arch, func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-'
	}) {
		return false
	}
	if version == "" || version[0] < '0' || version[0] > '9' {
		return false
	}
	for i := 1; i < len(version); i++ {
		c := version[i]
		isAlpha := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		if !isAlpha && !isDigit && c != '.' && c != '+' && c != ':' && c != '~' && c != '-' {
			return false
		}
	}
	return true
}

func validAptToken(token string, allowed func(byte) bool) bool {
	if token == "" {
		return false
	}
	first := token[0]
	isLowerOrDigit := first >= 'a' && first <= 'z' || first >= '0' && first <= '9'
	if !isLowerOrDigit {
		return false
	}
	for i := 1; i < len(token); i++ {
		if !allowed(token[i]) {
			return false
		}
	}
	return true
}

func TestResolveApt_WritesSortedLockfile(t *testing.T) {
	binDir := t.TempDir()
	argsLog := filepath.Join(t.TempDir(), "args.txt")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > " + argsLog + "\n" +
		"printf '%s\\n' " +
		"'Inst libncursesw6 (6.5+20250216-2 Debian:13/trixie [amd64])' " +
		"'Inst htop (3.4.1-5 Debian:13/trixie [amd64])' " +
		"'Conf libncursesw6 (6.5+20250216-2 Debian:13/trixie [amd64])' " +
		"'Conf htop (3.4.1-5 Debian:13/trixie [amd64])'\n"
	if err := os.WriteFile(filepath.Join(binDir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	dir := t.TempDir()
	cache := filepath.Join(t.TempDir(), "apt-lists")
	if err := resolveApt("ghcr.io/tuna-os/flounder:base@sha256:abc", dir, cache, []string{"htop"}); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	want := "# Generated by remora — DO NOT EDIT.\n" +
		"version: 1\n" +
		"package_manager: apt\n" +
		"packages:\n" +
		"  - htop=3.4.1-5\n" +
		"  - libncursesw6=6.5+20250216-2\n"
	if string(got) != want {
		t.Errorf("lockfile:\n%s\nwant:\n%s", got, want)
	}

	argsData, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(argsData), cache+":/var/lib/apt/lists:Z") {
		t.Errorf("podman args missing apt lists volume mount: %s", argsData)
	}
	if !strings.Contains(string(argsData), "htop\n") {
		t.Errorf("podman args missing requested package: %s", argsData)
	}
}

func TestResolveApt_EmptyAlreadyInstalled(t *testing.T) {
	binDir := t.TempDir()
	script := "#!/bin/sh\necho 'NOTE: This is only a simulation!'\n"
	if err := os.WriteFile(filepath.Join(binDir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	dir := t.TempDir()
	if err := resolveApt("base@sha256:abc", dir, t.TempDir(), []string{"bash"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "packages: []\n") {
		t.Errorf("expected empty packages list in lockfile, got:\n%s", got)
	}
}

func TestResolveApt_PodmanFailure(t *testing.T) {
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "podman"), []byte("#!/bin/sh\nexit 100\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	dir := t.TempDir()
	if err := resolveApt("base@sha256:abc", dir, t.TempDir(), []string{"nonexistent"}); err == nil {
		t.Fatal("expected error when podman exits non-zero")
	}
	if _, err := os.Stat(Path(dir)); !os.IsNotExist(err) {
		t.Errorf("failed resolution must not write lockfile: %v", err)
	}
}

// The parsed name and version are written into the lockfile that the build
// passes to apt-get, so the accepted character set is checked at its edges.
func TestParseAptSimulateTokenCharset(t *testing.T) {
	inst := func(pkg, ver string) []byte {
		return []byte("Inst " + pkg + " (" + ver + " Debian:13/trixie [amd64])\n")
	}
	for _, c := range []struct{ pkg, ver string }{
		{"az09+.-az", "1.0"},
		{"zlib1g", "0"},
		{"0ad", "9"},
		{"9base", "0azAZ09.+:~-z"},
		{"htop:amd64", "1Z"},
	} {
		got, err := parseAptSimulate(inst(c.pkg, c.ver))
		if err != nil {
			t.Errorf("%s=%s rejected: %v", c.pkg, c.ver, err)
			continue
		}
		if want := []string{c.pkg + "=" + c.ver}; !slices.Equal(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	}
	for _, c := range []struct{ pkg, ver string }{
		{"+htop", "1.0"},
		{"-htop", "1.0"},
		{"Htop", "1.0"},
		{"ht_op", "1.0"},
		{"htop:", "1.0"},
		{"htop", "a1"},
		{"htop", "-1"},
		{"htop", ":1"},
		{"htop", "1!0"},
		{"htop", "1_0"},
		{"htop", "1{0"},
		{"htop", "1@0"},
	} {
		if got, err := parseAptSimulate(inst(c.pkg, c.ver)); err == nil {
			t.Errorf("%s=%s accepted as %v, want an error", c.pkg, c.ver, got)
		}
	}
}
