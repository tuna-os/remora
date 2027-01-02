# remora Roadmap

**Last updated**: 2026-12-14 | **Maintainer**: tuna-os (hanthor)

---

## Mission

Give every TunaOS user a container-native way to customize their immutable
desktop: a small manifest of packages and customizations, built into a local
derived image and rebased automatically whenever the base updates. remora is
the answer to `rpm-ostree install`, and the goal is that the customization
story is the same on every TunaOS variant — one manifest, six package-manager
families, plus support for package-manager-less bases via sysext/confext backends (#82). See [Package-manager support tiers](#package-manager-support-tiers)
for how far that goal has actually been carried today.

---

## Current Status

- **Latest release**: v0.4.8 (2026-12-01) — standalone Linux binaries for
  amd64/arm64 + `checksums.txt`, cut automatically by release-please and
  published via goreleaser. Builds on the digest-pinned bases, reproducible
  layers, and no-op rebuilds of v0.3.0 (#27) and the DNF lockfile resolver of
  v0.4.0 (#34). v0.4.4 fixed the dnf rpmdb failure (#98) and v0.4.6 reconciles
  runtime units with the manifest (#172). v0.4.7 and v0.4.8 list no user-facing
  fix or feature in `CHANGELOG.md`: only docs, CI and internal refactors.
- **Preinstalled**: TunaOS images pin `REMORA_VERSION=v0.4.6` via
  `build_scripts/install-remora.sh` in tuna-os/tunaOS. Renovate bumps that
  version but not the pinned checksums.
- **Maturity**: active development since 07-11; every package under
  `internal/` has unit tests; install snippet hardened to fail closed on bad
  checksums (#19/#20).
- **Docs**: published at docs/remora/index.md on the TunaOS docs site.
- **Fixed in v0.4.4**: on a dnf base the package transaction failed with
  `database disk image is malformed`, because the base image's rpmdb sits in a
  lower overlayfs layer where SQLite cannot write atomically (#44, reproduced
  on `ghcr.io/tuna-os/bonito:cosmic`). The generator now copies the rpmdb up
  before the install (#98).
- **CI build tier.** Alongside the text-level smoke tests in `ci.yml`
  (`install --no-build`), the `build` job runs a real `podman build --timestamp 0`
  against `quay.io/fedora/fedora-bootc:latest`, installs a package, and rebuilds
  to verify the local image digest is unchanged (#55).

### Package-manager support tiers

The generator emits install commands and cache mounts for all six families and
the manifest accepts all six. The guarantees behind them are not equal (#56):

| Package manager | Command + cache mount | Lockfile resolver | Build-verified |
|-----------------|----------------------|-------------------|----------------|
| dnf | ✅ | ✅ `dnf5 manifest` (#34) | ✅ — CI `podman build` on `fedora-bootc` (#55) |
| zypper | ✅ | ❌ | ❌ |
| pacman | ✅ | ❌ | ✅ — CI `podman build` on `ghcr.io/tuna-os/marlin:base` |
| apt | ✅ | ✅ `apt-get` (#158) | ✅ — CI `podman build` on `ghcr.io/tuna-os/flounder:base` (#158) |
| portage | ✅ | ❌ | ❌ |
| apk | ✅ | ❌ | ❌ |

Without a resolver a rebuild's cache key is the **spec list**, not the resolved
package set: `packages: [htop]` stays unchanged, so the layer is reused even
after upstream publishes a newer `htop`. The no-op-rebuild guarantee and the
freshness guarantee are the same knob turned opposite ways; dnf and apt
currently have the instrument that resolves the tension.

### Priorities

| Priority | Item | Tracking | Status |
|----------|------|----------|--------|
| P1 | Provider architecture decoupling & package-less base support (sysext/confext backends for Dakota/Tromsø) | #82, #111 | 🟡 Phase 1 scope locked in #111: experimental sysext output backend only; confext and full provider decoupling deferred; no backend code yet |
| ~~P1~~ | ~~Second package-manager family carried to full support (resolver + build-verified). apt is the strategic pick — it is the other family the org ships infrastructure for (tuna-os/debian-copr)~~ — `apt-get` lockfile resolver and `build-apt` CI tier on `ghcr.io/tuna-os/flounder:base` | #158 | ✅ Done |
| P2 | Full VM boot E2E test exercising `bootc switch` end to end | #53 | 🔴 Open — container build tier is live (#55); VM boot E2E still open |
| ~~P0~~ | ~~A build tier in CI: one real `podman build` against a bootc base, plus a rebuild asserting the digest is stable~~ — `build` job in `.github/workflows/ci.yml` builds on `fedora-bootc` and asserts digest stability | #55 | ✅ Done |
| ~~P0~~ | ~~`remora build` fails on dnf bases — rpmdb on overlayfs~~ — the generator copies the rpmdb up before install | #44, #98 | ✅ Done — v0.4.4 |
| ~~P1~~ | ~~Runtime units drift from the manifest after initialization~~ — reconciled with the manifest | #17, #172 | ✅ Done — v0.4.6 |
| ~~P0~~ | ~~Update `REMORA_VERSION` in tunaOS so images receive the digest-pinned rebase fix~~ — TunaOS now pins v0.4.0 | tunaOS#2083 | ✅ Done |
| ~~P2~~ | ~~Per-package-manager lockfile resolver, so a rebuild's cache key is the resolved package set rather than the spec list~~ — implemented for DNF via `dnf5 manifest` | #34 | ✅ Done |
| ~~P0~~ | ~~Cut a release carrying the 08-14→08-23 fixes~~ — shipped in v0.3.0 | #21 | ✅ Done |
| ~~P1~~ | ~~Explicit base images use the host package-manager contract~~ — the base image is now probed directly | #18 | ✅ Done |
| ~~P2~~ | ~~Release-cadence policy~~ — releases are cut by release-please from conventional commits; cadence is "whenever the release PR is merged" | #21 | ✅ Done |

---

## Quarterly Goals

### Previous Quarter (2026 Q3)

**Theme**: ship, stabilize, and expand customization backends

The "ship" half is done: v0.4.6 released, automated cutting, and a TunaOS pin. The dnf overlayfs fix (#44, #98) shipped in v0.4.4, and the CI build tier (#55) is now live. Provider decoupling (#82, #111) remains the bridge into Q4.

| Goal | Owner | Tracking | Status |
|------|-------|----------|--------|
| `remora build` works on a shipped TunaOS dnf image | hanthor | #44 | ✅ Done — fixed in #98 (v0.4.4) |
| Decouple providers & implement sysext/confext backend for package-less bases | hanthor | #82, #111 | 🟡 Design merged (#82); Phase 1 scope locked in #111 (experimental sysext only) |
| Add CI `podman build` matrix check | tuna-os | #55 | ✅ Done — `build` job on `fedora-bootc` |
| Cut v0.4.0 / v0.4.2 releases with accumulated fixes | hanthor | #21 | ✅ Done |
| Refresh the TunaOS image pin | hanthor | tunaOS#2083 | ✅ Done — v0.4.0 |
| Resolve runtime-units drift (#17) | hanthor | #17 | ✅ Done — #172 (v0.4.6) |

### Current Quarter (2026 Q4)

**Theme**: versioning, alternative backends, and multi-distro coverage

| Goal | Owner | Tracking | Status |
|------|-------|----------|--------|
| Decoupled provider architecture & package-less base image support (sysext/confext backends) | tuna-os | #111 | 🟡 Phase 1 scope locked: experimental sysext output backend only |
| Implement Phase 1 sysext output backend behind an experimental flag | tuna-os | #111; implementation *needs a tracker* | ⬜ Not started — prerequisite `package_manager: none` first; #91 tracked only the roadmap entry |
| Build-verified support for a second package-manager family (APT focus), resolver included | tuna-os | #158 | ✅ Done — `apt-get` resolver + `build-apt` CI job on `flounder:base` |
| Adoption: remora usage surfaces in an org adoption snapshot | tuna-os | #110 | ✅ Done — snapshot in [runbooks/adoption-snapshot.md](runbooks/adoption-snapshot.md) (public signals only; no in-tool telemetry) |
| Release-cadence + versioning policy documented | tuna-os | #21 | ✅ Done — CONTRIBUTING "Releases" |

**Phase 1 scope lock (#111).** Approved by the maintainer decision on #111
(the `hanthor` comment, `hive-decider`). The scope follows
[proposal 0001](docs/proposals/0001-bases-without-a-package-manager.md), with
one naming note: "Phase 1" here is the first delivery slice, i.e. proposal
phases 1 and 2 together.

- **Prerequisite — `package_manager: none`** (proposal phase 1, about a day:
  two guard clauses, a validation message, a CI fixture). It unblocks the sysext
  backend, so it lands first and is not deferred. It is the groundwork for the
  Q4 deliverable, not a separate goal.
- **Q4 deliverable — the sysext output backend** (proposal phase 2), behind an
  experimental flag. The proposal's wording ("phases 2 and 3 are independent,
  sysext first for Dakota") already puts sysext ahead of `oci_copy`; the
  decision confirms it.
- **Deferred, no quarter committed:** `systemd-confext` output, full provider
  decoupling, `oci_copy` (proposal phase 3), `flatpaks:` and the bst bridge
  (phases 4-5), and offering sysext on the dnf bases.

Decisions recorded for the experimental flag:

- **Selection is explicit.** A manifest `backend: image | sysext` key with
  `image` as the default. No silent switching between rebuilds. Detection-based
  selection is deferred.
- **"Experimental"** means the key is documented as unstable, may change or be
  removed without a deprecation cycle, and is off unless set.

**Risk surface (Phase 1).**

| Area | Risk | Mitigation |
|------|------|------------|
| Testing | No build runs in CI (#55); every check is a grep over generated text | Do not merge the backend on reasoning alone: build twice and assert an identical exported-tree hash, plus a boot test (overlay + one file). Unit tests pin the backend decision in `internal/buildplan` |
| Host prerequisites | podman presence on Dakota/Tromsø, and whether an unsigned directory extension merges (`systemd.image_policy`), are unverified | Verify both before merge (proposal "What must be verified") |
| Backwards compatibility | The no-op rebuild invariant must hold; existing manifests must generate byte-identical output | `backend` defaults to `image`; existing generate tests and the CI shape greps stay unchanged and must pass |
| Migration | A sysext is outside `bootc status` and `bootc rollback`; switching backend on a host leaves the other's state behind | Documented as experimental; no automatic migration. Switching back is manual until a migration path is designed |
| Known limits | Kernel modules are not in the UKI initrd; Dakota is x86-64-v3 | Documented, not solved |

Open item: a tracker for the implementation still has to be filed by a
maintainer; the row above stays "needs a tracker" until then.

### Next Quarter (2027 Q1)

No goals are set for 2027 Q1.

---

## Technical debt

| Item | Issue | Priority |
|------|-------|----------|
| ~~CLI package owns the build-plan state machine~~ — moved to `internal/buildplan` in #84 | ~~#49~~ | ~~P2~~ |
| ~~README install snippet runs `sudo install` even when the checksum check fails~~ — fixed in #20 (v0.2.7) | ~~#19~~ | ~~P2~~ |
| ~~Runtime units are written only by `init`; other paths rewrite the Containerfile alone~~ — fixed in #172 (v0.4.6) | ~~#17~~ | ~~P1~~ |

---

## Roadmap governance

A tracker cited in this file that closes must move its row in the same PR, or
the row must name a successor. The 08-26 revision carried a Q4 goal pointing at
tunaOS#1174 after it closed, which left the file's only forward-looking row
attached to work that no longer existed under that number.
