# Proposal 0002 — Nix packages

**Status**: accepted (phase 1, the phase 2 re-pin, `--nix` verbs and flake inputs
shipped; Icefish decided as out of scope)
**Touches**: `internal/manifest` (the `nix:` section), `internal/resolve`
(`nix.go`), `internal/generate` (`containerfile.go`), `cmd/remora`
(`install`/`remove`/`upgrade`), README. Tracking issue: #222

---

## What shipped

**Baked store, one profile (#225).** A `nix:` section in `remora.yaml` names a
pinned `nixpkgs` (`github:owner/repo/<40-hex rev>`, validated in
`internal/manifest/manifest.go`) and a list of attribute paths. Nix is not a
`package_manager` value: it is base-independent and composes with every
family. `internal/generate/containerfile.go` emits a separate build stage
(`nix-build`) from a digest-pinned `nixos/nix` image. It builds with the
sandbox off, realises the packages into one `buildEnv` profile, and exports
the closure plus its database. A later `COPY --from=nix-build /out/ /` places
`/nix` in the image, after the package layer, so editing `packages:` does not
rebuild the Nix closure and the reverse. The profile is at
`/nix/var/nix/profiles/remora`, and `/etc/profile.d/remora-nix.sh` puts its
`bin` on `PATH`. The store is read-only at runtime.

**Re-pinning (#247).** `nix.branch` (default `nixos-unstable`, validated
against a strict regexp) names the branch `remora upgrade` follows.
`internal/resolve/nix.go` parses owner/repo out of the current pin and runs
`git ls-remote` for `refs/heads/<branch>`, accepting only a single 40-hex
result. `cmdUpgrade` in `cmd/remora/main.go` rewrites `nix.nixpkgs` in
`remora.yaml` before reconciling, and does so under `--no-build` too. The pin
stays in `remora.yaml`, not `remora.lock.yaml`.

**`install`/`remove --nix` (#248).** `remora install --nix ripgrep helix` and
`remora remove --nix ripgrep` call `AddNixPackages`/`RemoveNixPackages` on the
manifest, which dedupe, keep order, and validate each attribute path before
mutating anything. `install --nix` requires an existing `nix:` section and
never creates a pin or touches the network. Removing the last package drops
the whole section, and with it the Nix layer. `--nix` on any other command is
an error. The edit is saved, reconciled and built as for distro packages,
honouring `--no-build`.

## Decision: store placement

Option 1, the baked read-only store, is the design. The store keeps its
canonical `/nix/store` path (Nix binaries carry absolute store paths, so a
relocated store breaks them), its content is described by the image digest,
and `bootc status` and `bootc rollback` see and unwind it. The store is
immutable by design, so read-only is no loss for the read path. A writable
runtime store under `/var` (option 2) is revisited only when a user reports
that image size blocks them. sysext delivery (`/nix` is not a merged
hierarchy) and per-user stores (remora runs as root against one system
manifest) are not planned.

## Decision: Icefish is out of scope

Remora's Nix support targets the bootc variants. On Icefish (TunaOS on NixOS),
`/nix` is the system store owned by NixOS generations, so users there should
use the NixOS module system or a user profile. Remora does not detect Icefish
or special-case it. A future change to that is a new proposal.

## Decision: flake inputs (shipped in #258)

Schema:

```yaml
nix:
  nixpkgs: github:NixOS/nixpkgs/<40-hex rev>
  packages:
    - ripgrep                 # bare attrpath: nixpkgs, as today
    - extra#mytool            # <input>#<attrpath>
  inputs:
    extra:
      url: github:owner/repo/<40-hex rev>
      branch: main            # optional
```

- `nix.inputs` is a map from an input name to `{url, branch}`. Names match
  `^[A-Za-z_][A-Za-z0-9_-]*$`, and `nixpkgs` is reserved.
- `url` accepts only `github:` refs locked to a commit, using the same pin
  regexp as `nixpkgsPin`.
- `branch` is optional. The repo's default branch is **not** guessed: without
  `branch`, `remora upgrade` leaves that input alone.
- Packages refer to an input as `<input>#<attrpath>`; the attrpath part is
  validated like today's attribute paths, and the input must be declared.
- Pins stay in `remora.yaml`, as nixpkgs does today, and are not moved to
  `remora.lock.yaml`.
- `remora upgrade` re-pins each input that has a `branch`, using the existing
  `git ls-remote` resolver, and rewrites the manifest.
- The generator passes the inputs to the implicit flake that wraps nixpkgs and
  the package list. Validation of the values interpolated into the build
  script mirrors what exists today.

Touch points:

- `internal/manifest`: the `inputs` field, name/url/branch validation, and
  `<input>#<attrpath>` parsing in package validation and in
  `AddNixPackages`/`RemoveNixPackages`.
- `internal/resolve`: generalise the nixpkgs resolver to any input.
- `internal/generate`: emit the inputs in the implicit flake and resolve
  `<input>#` packages against them; the Containerfile keeps its shape.
- `cmd/remora`: `cmdUpgrade` re-pins each input with a branch and reports each
  change.
- Tests: manifest validation and edit cases, resolver parsing and bad
  `ls-remote` output (no network), generator output for a manifest with
  inputs, and `upgrade` rewriting and no-op cases.

## Out of scope / not planned

- Runtime GC. Paths leave the image when a rebuild drops them.
- `nix profile install` on the running host. The manifest is the interface.
- Non-`github:` flake refs.

## Verification

Two checks cover the Nix layer. The `test` job in `ci.yml` generates a
Containerfile for a Nix fixture and asserts its shape (the `nix-build` stage,
the `COPY --from=nix-build`, the profile path, four heredocs). The
`nix-build.yml` workflow (not a required check) runs a real `podman build` on
a Fedora bootc base, then `bootc container lint`, the profile's `hello`, and
`bash -lc hello` for PATH integration. SELinux labelling of `/nix` on a booted
host is not covered by CI.
