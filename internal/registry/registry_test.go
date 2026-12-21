package registry

import "testing"

func TestSplitDigest(t *testing.T) {
	cases := []struct {
		ref, name, digest string
		ok                bool
	}{
		{"quay.io/fedora/fedora-bootc@sha256:abc", "quay.io/fedora/fedora-bootc", "sha256:abc", true},
		{"quay.io/fedora/fedora-bootc:42", "quay.io/fedora/fedora-bootc:42", "", false},
		{"localhost/remora:latest", "localhost/remora:latest", "", false},
		// A registry port contains a colon but never an @, so the last @
		// is unambiguous.
		{"registry:5000/img@sha256:def", "registry:5000/img", "sha256:def", true},
		{"@sha256:abc", "@sha256:abc", "", false},
		{"image@", "image@", "", false},
	}
	for _, c := range cases {
		name, digest, ok := SplitDigest(c.ref)
		if name != c.name || digest != c.digest || ok != c.ok {
			t.Errorf("SplitDigest(%q) = %q,%q,%v; want %q,%q,%v",
				c.ref, name, digest, ok, c.name, c.digest, c.ok)
		}
	}
}

func FuzzSplitDigest(f *testing.F) {
	for _, ref := range []string{
		"quay.io/fedora/fedora-bootc@sha256:abc",
		"registry:5000/img@sha256:def",
		"localhost/remora:latest",
		"",
		"@sha256:abc",
		"image@",
		"@",
	} {
		f.Add(ref)
	}
	f.Fuzz(func(t *testing.T, ref string) {
		name, digest, ok := SplitDigest(ref)
		if ok && (name == "" || digest == "") {
			t.Fatalf("SplitDigest(%q) = %q,%q,true", ref, name, digest)
		}
		if !ok && digest != "" {
			t.Fatalf("SplitDigest(%q) returned digest %q with ok=false", ref, digest)
		}
	})
}

// A ref that already carries a digest must be returned untouched — PinBase
// must not reach for the network in that case.
func TestPinBaseAlreadyPinned(t *testing.T) {
	ref := "quay.io/fedora/fedora-bootc@sha256:abc"
	got, err := PinBase(ref)
	if err != nil {
		t.Fatal(err)
	}
	if got != ref {
		t.Errorf("PinBase(%q) = %q, want it unchanged", ref, got)
	}
}
