package bootc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseBootedImage(t *testing.T) {
	j := []byte(`{"status":{"booted":{"image":{"image":{"image":"ghcr.io/tuna-os/yellowfin:gnome"}}}}}`)
	got, err := parseBootedImage(j)
	if err != nil {
		t.Fatal(err)
	}
	if got != "ghcr.io/tuna-os/yellowfin:gnome" {
		t.Fatal("wrong image:", got)
	}
}

func TestParseBootedImageEmpty(t *testing.T) {
	if _, err := parseBootedImage([]byte(`{"status":{}}`)); err == nil {
		t.Fatal("expected error for missing booted image")
	}
}

func FuzzParseBootedImage(f *testing.F) {
	for _, status := range [][]byte{
		[]byte(`{"status":{"booted":{"image":{"image":{"image":"ghcr.io/tuna-os/yellowfin:gnome"}}}}}`),
		[]byte(`{"status":{}}`),
		[]byte(`{"status":{"booted":null}}`),
		[]byte(`{`),
		nil,
	} {
		f.Add(status)
	}
	f.Fuzz(func(t *testing.T, statusJSON []byte) {
		image, err := parseBootedImage(statusJSON)
		if err != nil {
			if image != "" {
				t.Fatalf("image = %q with error %v", image, err)
			}
			return
		}
		if image == "" {
			t.Fatal("empty image without error")
		}
	})
}

func TestBootedImage(t *testing.T) {
	putOnPath(t, "bootc", `#!/bin/sh
cat <<'EOF'
{"status":{"booted":{"image":{"image":{"image":"ghcr.io/tuna-os/yellowfin:gnome"}}}}}
EOF
`)
	got, err := BootedImage()
	if err != nil {
		t.Fatalf("BootedImage: %v", err)
	}
	if got != "ghcr.io/tuna-os/yellowfin:gnome" {
		t.Errorf("BootedImage = %q", got)
	}
}

func TestBootedImage_NotABootcSystem(t *testing.T) {
	// bootc absent from PATH → exec fails → wrapped error.
	t.Setenv("PATH", "/nonexistent-dir")

	_, err := BootedImage()
	if err == nil {
		t.Fatal("BootedImage without bootc: expected error")
	}
	if !strings.Contains(err.Error(), "bootc status") {
		t.Errorf("error = %v, want bootc status context", err)
	}
}

func TestParseBootedImageDigest(t *testing.T) {
	const status = `{"status":{"booted":{"image":{"image":{"image":"quay.io/fedora/fedora-bootc:42","transport":"registry"},"imageDigest":"sha256:abc"}}}}`
	ref, digest, err := parseBootedImageDigest([]byte(status))
	if err != nil {
		t.Fatal(err)
	}
	if ref != "quay.io/fedora/fedora-bootc:42" {
		t.Errorf("ref = %q", ref)
	}
	if digest != "sha256:abc" {
		t.Errorf("digest = %q", digest)
	}
}

func TestParseBootedImageDigestNoImage(t *testing.T) {
	if _, _, err := parseBootedImageDigest([]byte(`{"status":{}}`)); err == nil {
		t.Fatal("expected an error when no booted image is reported")
	}
}

func FuzzParseBootedImageDigest(f *testing.F) {
	for _, status := range [][]byte{
		[]byte(`{"status":{"booted":{"image":{"image":{"image":"quay.io/fedora/fedora-bootc:42"},"imageDigest":"sha256:abc"}}}}`),
		[]byte(`{"status":{}}`),
		[]byte(`{"status":{"booted":null}}`),
		[]byte(`{`),
		nil,
	} {
		f.Add(status)
	}
	f.Fuzz(func(t *testing.T, statusJSON []byte) {
		image, digest, err := parseBootedImageDigest(statusJSON)
		if err != nil {
			if image != "" || digest != "" {
				t.Fatalf("image,digest = %q,%q with error %v", image, digest, err)
			}
			return
		}
		if image == "" {
			t.Fatal("empty image without error")
		}
	})
}

// A staged deployment is what the system will boot next, so it wins over
// the booted one when deciding whether a switch would change anything.
func TestParseStagedOrBootedDigest(t *testing.T) {
	cases := []struct{ name, json, want string }{
		{
			"staged wins",
			`{"status":{"staged":{"image":{"imageDigest":"sha256:staged"}},"booted":{"image":{"imageDigest":"sha256:booted"}}}}`,
			"sha256:staged",
		},
		{
			"falls back to booted",
			`{"status":{"booted":{"image":{"imageDigest":"sha256:booted"}}}}`,
			"sha256:booted",
		},
		{
			"neither",
			`{"status":{}}`,
			"",
		},
	}
	for _, c := range cases {
		got, err := parseStagedOrBootedDigest([]byte(c.json))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestParseStagedOrBootedDigestBadJSON(t *testing.T) {
	if _, err := parseStagedOrBootedDigest([]byte("not json")); err == nil {
		t.Fatal("expected a parse error")
	}
}

func FuzzParseStagedOrBootedDigest(f *testing.F) {
	for _, status := range [][]byte{
		[]byte(`{"status":{"staged":{"image":{"imageDigest":"sha256:staged"}},"booted":{"image":{"imageDigest":"sha256:booted"}}}}`),
		[]byte(`{"status":{"booted":{"image":{"imageDigest":"sha256:booted"}}}}`),
		[]byte(`{"status":{}}`),
		[]byte(`{"status":{"staged":null,"booted":null}}`),
		[]byte(`{`),
		nil,
	} {
		f.Add(status)
	}
	f.Fuzz(func(t *testing.T, statusJSON []byte) {
		digest, err := parseStagedOrBootedDigest(statusJSON)
		if err != nil && digest != "" {
			t.Fatalf("digest = %q with error %v", digest, err)
		}
	})
}

func TestBuildBootcSwitchArgs(t *testing.T) {
	cases := []struct {
		name       string
		ref        string
		apply      bool
		softReboot string
		want       []string
	}{
		{
			name:       "basic switch",
			ref:        "quay.io/tuna-os/base@sha256:123",
			apply:      false,
			softReboot: "",
			want:       []string{"switch", "--transport=containers-storage", "quay.io/tuna-os/base@sha256:123"},
		},
		{
			name:       "switch with apply",
			ref:        "quay.io/tuna-os/base@sha256:123",
			apply:      true,
			softReboot: "",
			want:       []string{"switch", "--transport=containers-storage", "--apply", "quay.io/tuna-os/base@sha256:123"},
		},
		{
			name:       "switch with apply and soft reboot",
			ref:        "quay.io/tuna-os/base@sha256:123",
			apply:      true,
			softReboot: "auto",
			want:       []string{"switch", "--transport=containers-storage", "--apply", "--soft-reboot=auto", "quay.io/tuna-os/base@sha256:123"},
		},
	}

	for _, c := range cases {
		got := buildBootcSwitchArgs(c.ref, c.apply, c.softReboot)
		if len(got) != len(c.want) {
			t.Fatalf("%s: got %v, want %v", c.name, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s[%d]: got %q, want %q", c.name, i, got[i], c.want[i])
			}
		}
	}
}

func TestBootcSwitchErrorNamesPhase(t *testing.T) {
	putOnPath(t, "bootc", "#!/bin/sh\nexit 1\n")
	err := BootcSwitch("localhost/remora:latest@sha256:abc", false, "")
	if err == nil || !strings.Contains(err.Error(), "bootc switch") {
		t.Fatalf("BootcSwitch err = %v, want bootc switch phase", err)
	}
}

func putOnPath(t *testing.T, name, script string) string {
	t.Helper()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	return binDir
}

func TestGetStatusAndRollbackQueued(t *testing.T) {
	putOnPath(t, "bootc", `#!/bin/sh
cat <<'EOF'
{
  "status": {
    "staged": {"image":{"image":{"image":"localhost/remora:latest","transport":"containers-storage"},"imageDigest":"sha256:good"}},
    "booted": {"image":{"image":{"image":"localhost/remora:latest","transport":"containers-storage"},"imageDigest":"sha256:bad"}},
    "rollback": {"image":{"image":{"image":"quay.io/fedora/fedora-bootc:42","transport":"registry"},"imageDigest":"sha256:base"}},
    "rollbackQueued": true
  }
}
EOF
`)
	st, err := GetStatus()
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	if !st.RollbackQueued {
		t.Error("RollbackQueued = false, want true")
	}
	if st.Staged == nil || st.Staged.ImageDigest != "sha256:good" {
		t.Errorf("Staged = %+v, want sha256:good", st.Staged)
	}
	if st.Booted == nil || st.Booted.ImageDigest != "sha256:bad" || st.Booted.Transport != "containers-storage" {
		t.Errorf("Booted = %+v, want sha256:bad", st.Booted)
	}
	if st.Rollback == nil || st.Rollback.ImageDigest != "sha256:base" {
		t.Errorf("Rollback = %+v, want sha256:base", st.Rollback)
	}
	if got := st.StagedOrBootedDigest(); got != "sha256:good" {
		t.Errorf("StagedOrBootedDigest = %q, want sha256:good", got)
	}
}

func TestBootcRollback(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	putOnPath(t, "bootc", "#!/bin/sh\necho \"$*\" > "+argsFile+"\n")
	if err := BootcRollback(); err != nil {
		t.Fatalf("BootcRollback: %v", err)
	}
	got, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != "rollback" {
		t.Errorf("bootc args = %q, want %q", strings.TrimSpace(string(got)), "rollback")
	}
}

func TestBootcRollbackFailure(t *testing.T) {
	putOnPath(t, "bootc", "#!/bin/sh\nexit 1\n")
	if err := BootcRollback(); err == nil {
		t.Fatal("BootcRollback succeeded on failing binary, want error")
	}
}
