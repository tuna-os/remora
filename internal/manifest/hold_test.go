package manifest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestHoldPathMapping(t *testing.T) {
	if got, want := HoldPath(DefaultDir), filepath.Join(DefaultHoldDir, HoldFile); got != want {
		t.Errorf("HoldPath(%q) = %q, want %q", DefaultDir, got, want)
	}
	if got, want := HoldPath(DefaultDir+"/"), filepath.Join(DefaultHoldDir, HoldFile); got != want {
		t.Errorf("HoldPath(%q) = %q, want %q", DefaultDir+"/", got, want)
	}
	custom := "/tmp/remora-test"
	if got, want := HoldPath(custom), filepath.Join(custom, HoldFile); got != want {
		t.Errorf("HoldPath(%q) = %q, want %q", custom, got, want)
	}
}

func TestHoldRoundTripAndClear(t *testing.T) {
	dir := t.TempDir()
	hold, err := LoadHold(dir)
	if err != nil {
		t.Fatalf("LoadHold empty dir: %v", err)
	}
	if hold != nil {
		t.Fatalf("LoadHold empty dir = %+v, want nil", hold)
	}

	want := HoldRecord{
		DerivedDigest:  "sha256:badderived",
		Base:           "quay.io/fedora/fedora-bootc@sha256:badbase",
		ManifestDigest: "sha256:manifest1",
	}
	if err := SaveHold(dir, want); err != nil {
		t.Fatalf("SaveHold: %v", err)
	}

	got, err := LoadHold(dir)
	if err != nil {
		t.Fatalf("LoadHold: %v", err)
	}
	if got == nil {
		t.Fatal("LoadHold returned nil after SaveHold")
	}
	if got.Format != HoldFormat || got.DerivedDigest != want.DerivedDigest || got.Base != want.Base || got.ManifestDigest != want.ManifestDigest || got.Created == "" {
		t.Errorf("LoadHold = %+v, want %+v with Format=%d and Created set", got, want, HoldFormat)
	}

	cleared, err := ClearHold(dir)
	if err != nil {
		t.Fatalf("ClearHold: %v", err)
	}
	if !cleared {
		t.Error("ClearHold reported cleared=false, want true")
	}
	clearedAgain, err := ClearHold(dir)
	if err != nil {
		t.Fatalf("second ClearHold: %v", err)
	}
	if clearedAgain {
		t.Error("second ClearHold reported cleared=true, want false")
	}
	after, err := LoadHold(dir)
	if err != nil || after != nil {
		t.Errorf("LoadHold after clear = (%+v, %v), want (nil, nil)", after, err)
	}
}

func TestHoldMatches(t *testing.T) {
	h := &HoldRecord{
		DerivedDigest:  "sha256:badderived",
		Base:           "quay.io/fedora/fedora-bootc@sha256:badbase",
		ManifestDigest: "sha256:badinputs",
	}
	cases := []struct {
		name, derived, base, inputs string
		want                        bool
	}{
		{"exact derived match", "sha256:badderived", "other@sha256:new", "sha256:newinputs", true},
		{"same base and inputs even with new derived", "sha256:otherderived", "quay.io/fedora/fedora-bootc@sha256:badbase", "sha256:badinputs", true},
		{"new base and new derived", "sha256:newderived", "quay.io/fedora/fedora-bootc@sha256:newbase", "sha256:badinputs", false},
		{"new inputs and new derived", "sha256:newderived", "quay.io/fedora/fedora-bootc@sha256:badbase", "sha256:newinputs", false},
	}
	for _, c := range cases {
		got, _ := h.Matches(c.derived, c.base, c.inputs)
		if got != c.want {
			t.Errorf("%s: Matches = %v, want %v", c.name, got, c.want)
		}
	}
	if got, _ := (*HoldRecord)(nil).Matches("sha256:badderived", "", ""); got {
		t.Error("nil HoldRecord matched")
	}
}

func TestLoadHoldRejectsMalformedAndUnsafeState(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, dir string)
	}{
		{"empty file", func(t *testing.T, dir string) {
			writeRawHold(t, dir, "")
		}},
		{"invalid json", func(t *testing.T, dir string) {
			writeRawHold(t, dir, "{not-json")
		}},
		{"json null", func(t *testing.T, dir string) {
			writeRawHold(t, dir, "null")
		}},
		{"unsupported format", func(t *testing.T, dir string) {
			writeRawHold(t, dir, `{"format":99,"created":"2026-10-27T00:00:00Z","derived_digest":"sha256:abc"}`)
		}},
		{"missing derived digest", func(t *testing.T, dir string) {
			writeRawHold(t, dir, `{"format":1,"created":"2026-10-27T00:00:00Z"}`)
		}},
		{"invalid derived digest", func(t *testing.T, dir string) {
			writeRawHold(t, dir, `{"format":1,"created":"2026-10-27T00:00:00Z","derived_digest":"notadigest"}`)
		}},
		{"invalid created timestamp", func(t *testing.T, dir string) {
			writeRawHold(t, dir, `{"format":1,"created":"yesterday","derived_digest":"sha256:abc"}`)
		}},
		{"invalid manifest digest", func(t *testing.T, dir string) {
			writeRawHold(t, dir, `{"format":1,"created":"2026-10-27T00:00:00Z","derived_digest":"sha256:abc","manifest_digest":"bad"}`)
		}},
		{"derived digest without algorithm", func(t *testing.T, dir string) {
			writeRawHold(t, dir, `{"format":1,"created":"2026-10-27T00:00:00Z","derived_digest":":abc"}`)
		}},
		{"derived digest without value", func(t *testing.T, dir string) {
			writeRawHold(t, dir, `{"format":1,"created":"2026-10-27T00:00:00Z","derived_digest":"sha256:"}`)
		}},
		{"whitespace in base", func(t *testing.T, dir string) {
			writeRawHold(t, dir, `{"format":1,"created":"2026-10-27T00:00:00Z","derived_digest":"sha256:abc","base":"a b"}`)
		}},
		{"oversized file", func(t *testing.T, dir string) {
			writeRawHold(t, dir, strings.Repeat(" ", maxHoldRecordSize+10))
		}},
		{"symlink hold file", func(t *testing.T, dir string) {
			target := filepath.Join(dir, "target.json")
			if err := os.WriteFile(target, []byte(`{"format":1,"created":"2026-10-27T00:00:00Z","derived_digest":"sha256:abc"}`), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, HoldPath(dir)); err != nil {
				t.Fatal(err)
			}
		}},
		{"directory at hold path", func(t *testing.T, dir string) {
			if err := os.Mkdir(HoldPath(dir), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			c.setup(t, dir)
			hold, err := LoadHold(dir)
			if err == nil {
				t.Fatalf("LoadHold succeeded (%+v), want fail-closed error", hold)
			}
		})
	}
}

func TestLoadHoldSizeLimit(t *testing.T) {
	const rec = `{"format":1,"created":"2026-10-27T00:00:00Z","derived_digest":"sha256:abc"}`
	dir := t.TempDir()
	atLimit := rec + strings.Repeat(" ", maxHoldRecordSize-len(rec))
	writeRawHold(t, dir, atLimit)
	if hold, err := LoadHold(dir); err != nil || hold == nil {
		t.Errorf("LoadHold at the size limit = (%+v, %v), want the record", hold, err)
	}
	// One byte over must be an error, never a silently truncated read.
	writeRawHold(t, dir, atLimit+" ")
	if hold, err := LoadHold(dir); err == nil {
		t.Errorf("LoadHold one byte over the limit = %+v, want error", hold)
	}
}

// The hold directory is trusted state: following a symlink there would let
// another location supply, or receive, the rollback record.
func TestHoldRefusesSymlinkedDirectory(t *testing.T) {
	target := t.TempDir()
	const rec = `{"format":1,"created":"2026-10-27T00:00:00Z","derived_digest":"sha256:abc"}`
	writeRawHold(t, target, rec)
	link := filepath.Join(t.TempDir(), "state")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if hold, err := LoadHold(link); err == nil {
		t.Errorf("LoadHold through a symlinked directory = %+v, want error", hold)
	}
	if err := SaveHold(link, HoldRecord{DerivedDigest: "sha256:new"}); err == nil {
		t.Error("SaveHold through a symlinked directory succeeded, want error")
	}
	if _, err := ClearHold(link); err == nil {
		t.Error("ClearHold through a symlinked directory succeeded, want error")
	}
	if got, err := os.ReadFile(HoldPath(target)); err != nil || string(got) != rec {
		t.Errorf("record behind the symlink changed: %q, %v", got, err)
	}
}

func TestClearHoldDeletesMalformedRegularFileButRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	writeRawHold(t, dir, "{corrupt")
	cleared, err := ClearHold(dir)
	if err != nil {
		t.Fatalf("ClearHold on malformed regular file: %v", err)
	}
	if !cleared {
		t.Fatal("ClearHold reported false on malformed regular file")
	}

	dir2 := t.TempDir()
	target := filepath.Join(dir2, "target.json")
	if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, HoldPath(dir2)); err != nil {
		t.Fatal(err)
	}
	if _, err := ClearHold(dir2); err == nil {
		t.Fatal("ClearHold removed a symlink, want error")
	}
}

func TestInputsDigestTracksBuildInputsOnly(t *testing.T) {
	dir := t.TempDir()
	m := &Manifest{Packages: []string{"htop"}, Schedule: "daily"}
	d1, err := InputsDigest(dir, m)
	if err != nil {
		t.Fatal(err)
	}

	// Schedule changes and system_files/.gitkeep do not alter the built image.
	m.Schedule = "weekly"
	if err := os.MkdirAll(filepath.Join(dir, "system_files"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "system_files", ".gitkeep"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	d2, err := InputsDigest(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if d2 != d1 {
		t.Errorf("InputsDigest changed on schedule/.gitkeep: %q vs %q", d2, d1)
	}

	// Changing packages, build_files, or system_files changes InputsDigest.
	m.Packages = append(m.Packages, "vim")
	d3, err := InputsDigest(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if d3 == d1 {
		t.Error("InputsDigest did not change after adding a package")
	}

	if err := os.MkdirAll(filepath.Join(dir, "build_files"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "build_files", "10-custom.sh"), []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	d4, err := InputsDigest(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if d4 == d3 {
		t.Error("InputsDigest did not change after adding build_files script")
	}

	if err := os.WriteFile(filepath.Join(dir, "system_files", "etc.conf"), []byte("k=v\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d5, err := InputsDigest(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if d5 == d4 {
		t.Error("InputsDigest did not change after adding system_files overlay")
	}
}

// LoadHold must fail closed: whatever is on disk, it returns either an error and
// no record, or a record that satisfies the hold contract.
func FuzzLoadHold(f *testing.F) {
	f.Add(`{"format":1,"created":"2026-10-27T00:00:00Z","derived_digest":"sha256:abc","base":"quay.io/x@sha256:def","manifest_digest":"sha256:123"}`)
	f.Add(`{"created":"2026-10-27T00:00:00Z","derived_digest":"sha256:abc"}`)
	f.Add(`{"format":1,"created":"2026-10-27T00:00:00Z","derived_digest":"notadigest"}`)
	f.Add(`{"format":1,"created":"yesterday","derived_digest":"sha256:abc"}`)
	f.Add(`{"format":1,"created":"2026-10-27T00:00:00Z","derived_digest":"sha256:abc","base":"a b"}`)

	// Spelled out here rather than reusing validDigest, so that weakening the
	// validator cannot also weaken this check.
	digest := regexp.MustCompile(`^[^: \t\r\n]+:[^ \t\r\n]+$`)

	f.Fuzz(func(t *testing.T, content string) {
		dir := t.TempDir()
		writeRawHold(t, dir, content)

		rec, err := LoadHold(dir)
		if err != nil {
			if rec != nil {
				t.Fatalf("LoadHold(%q) = %+v with error %v, want nil record", content, rec, err)
			}
			return
		}
		if rec == nil {
			t.Fatalf("LoadHold(%q) = nil, nil for an existing record", content)
		}
		if err := validateHoldRecord(HoldPath(dir), rec); err != nil {
			t.Fatalf("LoadHold(%q) returned an invalid record: %v", content, err)
		}
		if rec.Format != HoldFormat {
			t.Errorf("LoadHold(%q) accepted format %d", content, rec.Format)
		}
		if !digest.MatchString(rec.DerivedDigest) {
			t.Errorf("LoadHold(%q) accepted derived_digest %q", content, rec.DerivedDigest)
		}
		if _, err := time.Parse(time.RFC3339, rec.Created); err != nil {
			t.Errorf("LoadHold(%q) accepted created %q", content, rec.Created)
		}
		if strings.ContainsAny(rec.Base, " \t\r\n") {
			t.Errorf("LoadHold(%q) accepted base %q", content, rec.Base)
		}
		if rec.ManifestDigest != "" && !digest.MatchString(rec.ManifestDigest) {
			t.Errorf("LoadHold(%q) accepted manifest_digest %q", content, rec.ManifestDigest)
		}
	})
}

func writeRawHold(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(HoldPath(dir), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A change to what is removed or locked is a new build, so it has to lift a
// rollback hold like any other manifest edit.
func TestInputsDigestCoversRemoveAndLockBase(t *testing.T) {
	dir := t.TempDir()
	seen := map[string]bool{}
	for _, m := range []*Manifest{{}, {Remove: []string{"toolbox"}}, {LockBase: true}} {
		d, err := InputsDigest(dir, m)
		if err != nil {
			t.Fatal(err)
		}
		if seen[d] {
			t.Errorf("%+v has the digest of another manifest", m)
		}
		seen[d] = true
	}
}
