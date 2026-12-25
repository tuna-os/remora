// Package registry pins image refs to digests and reads digests from the
// registry (skopeo) and the local image store (podman).
package registry

import (
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"time"
)

// PinBase returns ref pinned to a digest. A ref that already carries a
// digest is returned unchanged; otherwise the digest is resolved from the
// registry with skopeo.
func PinBase(ref string) (string, error) {
	if _, _, ok := SplitDigest(ref); ok {
		return ref, nil
	}
	digest, err := LatestDigest(ref)
	if err != nil {
		return "", err
	}
	return ref + "@" + digest, nil
}

// SplitDigest splits "image@sha256:..." into its name and digest. ok is
// false when ref carries no digest.
func SplitDigest(ref string) (name, digest string, ok bool) {
	i := strings.LastIndex(ref, "@")
	if i < 0 {
		return ref, "", false
	}
	name, digest = ref[:i], ref[i+1:]
	if name == "" || digest == "" {
		return ref, "", false
	}
	return name, digest, true
}

// LatestDigest asks the registry for the current digest behind ref.
func LatestDigest(ref string) (string, error) {
	start := time.Now()
	name, _, _ := SplitDigest(ref)
	out, err := exec.Command("skopeo", "inspect", "--format", "{{.Digest}}", "docker://"+name).Output()
	if err != nil {
		slog.Debug("remote digest inspection failed",
			"phase", "registry.inspect",
			"image", name,
			"error_category", "registry_error",
			"duration_ms", time.Since(start).Milliseconds(),
			"err", err,
		)
		return "", fmt.Errorf("skopeo inspect %s: %w", name, err)
	}
	digest := strings.TrimSpace(string(out))
	if digest == "" {
		slog.Debug("remote digest inspection returned empty",
			"phase", "registry.inspect",
			"image", name,
			"error_category", "registry_error",
			"duration_ms", time.Since(start).Milliseconds(),
		)
		return "", fmt.Errorf("skopeo returned an empty digest for %s", name)
	}
	slog.Debug("inspected remote digest",
		"phase", "registry.inspect",
		"image", name,
		"digest", digest,
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return digest, nil
}

// LocalDigest returns the digest podman records for a local image ref, or
// "" if the image is not present locally.
func LocalDigest(ref string) (string, error) {
	start := time.Now()
	out, err := exec.Command("podman", "inspect", "--format", "{{.Digest}}", ref).Output()
	if err != nil {
		slog.Debug("local image not found",
			"phase", "registry.local",
			"ref", ref,
			"duration_ms", time.Since(start).Milliseconds(),
		)
		return "", nil
	}
	digest := strings.TrimSpace(string(out))
	slog.Debug("inspected local digest",
		"phase", "registry.local",
		"ref", ref,
		"digest", digest,
		"duration_ms", time.Since(start).Milliseconds(),
	)
	return digest, nil
}

// LocalDigests returns every digest podman records for a local image ref: its
// .Digest first, then the digest of each .RepoDigests entry. They all name one
// image ID. An image gets a further digest when only its manifest is rewritten.
func LocalDigests(ref string) ([]string, error) {
	out, err := exec.Command("podman", "inspect", "--format", "{{.Digest}}{{range .RepoDigests}} {{.}}{{end}}", ref).Output()
	if err != nil {
		return nil, fmt.Errorf("podman inspect %s: %w", ref, err)
	}
	var digests []string
	for _, field := range strings.Fields(string(out)) {
		if _, digest, ok := SplitDigest(field); ok {
			field = digest
		}
		digests = append(digests, field)
	}
	return digests, nil
}
