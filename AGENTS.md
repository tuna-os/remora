# AGENTS.md — agent guide for tuna-os/remora

`remora` layers packages onto a bootc host by building a local derived image
and rebasing onto it. Go, single binary, runs as **root** on the user's host.

The domain is documented unusually well in the code itself — start with
[`ARCHITECTURE.md`](ARCHITECTURE.md) for the high-level contributor map,
the package comments in [`internal/generate`](internal/generate/containerfile.go)
and [`internal/resolve`](internal/resolve/resolve.go), and
[`README.md`](README.md) for the user-facing model. This file covers what
those do *not* say: what CI actually enforces, and what breaks quietly.

## The invariant everything rests on: the no-op rebuild

remora's whole value rests on *identical inputs producing an identical image*
(the same image ID), so a nightly rebuild that changed nothing skips the
`bootc switch`. The manifest digest can still differ: podman can rewrite only
the manifest of an image, for example the encoding of an empty layer, and then
records both digests in `RepoDigests`. `apply` must not switch then, so it
compares the staged or booted digest with every digest of the local image.
Four things hold that up, and each is easy to break with a change that looks
harmless and passes `go test`:

1. **Digest-pinned `FROM`.** A moving tag reintroduces drift.
2. **Three separate `RUN` layers** — overlay + `extra_run`, then packages,
   then build scripts — so editing a build script does not invalidate the
   expensive package layer.
3. **`--timestamp 0` plus scrubbing build-varying state** (logs, dnf history).
   The rpmdb under `/usr/lib/sysimage/rpm` is deliberately *not* scrubbed: it
   is the installed-package record, not a cache.
4. **`bootc switch tag@sha256:…`, never a bare tag.** A bare tag hands bootc
   the same image specification every run, so new content under an unchanged
   tag may never be staged.

Lose any of these and the build still succeeds — the timer just quietly mints
a fresh deployment every night to install the same packages again. Unit tests
pin each piece where its decision lives: the Containerfile shape in
`internal/generate`, and base pinning (`ResolveBase`, `UpgradeBase`,
`RebaseBase`) and the `apply` no-op (`ApplyPlan`) in `internal/buildplan`.
Keep those decisions in `internal/buildplan`, not in `cmd/remora`, where no
test reaches them. CI also guards the shape end to end: that is why
`ci.yml` carries three shell smoke blocks asserting the *shape* of generated
output: a `sha256:` in `FROM`, exactly three `<<'REMORA_EOF'` heredocs, no
`remora.lock.yaml` reference when resolution did not run, and `apply` exiting
non-zero when nothing has been built. **Treat those greps as a spec.** If a
change makes one fail, the question is whether the invariant still holds, not
how to adjust the grep.

The stale-lockfile assertion is the subtlest: a `remora.lock.yaml` left by an
earlier build must not survive a `generate` that did not resolve, or it pins
an old package set indefinitely and the Containerfile `COPY`s a file
generation never vouched for.

Resolution itself is **best-effort by contract**. `Resolver.Available` is
expected to return false routinely — no podman, no `dnf5-plugin-manifest` or
`apt-get` / dpkg status in the base image — and callers must fall back to the
plain install path rather than failing the build.

## Checks

```bash
just check      # gofmt -l must be empty, go vet ./..., go test ./... -count=1
go build ./...
```

`ci.yml` runs those checks plus `golangci-lint` and the three smoke blocks in
`test`, runs a real `podman build --timestamp 0` and no-op rebuild check against
`quay.io/fedora/fedora-bootc:latest` in `build`, runs the same against
`ghcr.io/tuna-os/flounder:base` in `build-apt` (which also exercises the `apt`
lockfile resolver and asserts the lockfile and rebuilt image ID are stable),
builds `lock_base:` and `remove:` manifests on the same images, builds on `ghcr.io/tuna-os/marlin:base` in `build-pacman` (which asserts the full
upgrade left the base's kernel and initramfs alone), and gates on a
`required-checks` job with `if: always()`
(`needs: [test, build, build-apt, build-pacman]`), so a skipped or cancelled job
reports failure rather than an absent check.

`golangci-lint` (configured by `.golangci.yml`, version pinned in `ci.yml`) is
the one CI check `just check` does not cover — `just lint` is `go vet` alone.
Run it locally with the version `ci.yml` pins, from the repository root
(`go install` puts it in `$(go env GOPATH)/bin`, which must be on `PATH`):

```bash
v=$(awk '/golangci-lint-action@/{f=1} f&&/version:/{print $2; exit}' .github/workflows/ci.yml)
go install "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@${v}"
golangci-lint run
```

### Workflow checks

Two more workflows check the workflows themselves. Neither runs from
`just check`:

- **`actions-security.yml`** runs on every pull request and on pushes to
  `main`. Its `lockfile` job runs `gh actions-lock --verify` (the
  [`github/gh-actions-lock`](https://github.com/github/gh-actions-lock)
  extension, pinned in that job), which fails when
  `.github/workflows/actions.lock` no longer matches the `uses:` lines in the
  workflows. Its `zizmor` job runs the zizmor workflow security linter and
  fails on any finding.
- **`actionlint.yml`** runs on pull requests and pushes that change
  `.github/workflows/**`, and in the merge queue.

`actions.lock` is generated. Do not edit it by hand. After you add a workflow
or change any `uses:` line, including moving a tag pin to a commit SHA or
back, run `gh actions-lock` from the repository root and commit the updated
lockfile in the same pull request. `gh actions-lock --verify-local` is an
offline check that every `uses:` has a lockfile entry. A zizmor finding that
is intentional gets an inline `# zizmor: ignore[<rule>] <reason>` comment on
that line, as `ci.yml` does for `setup-just`.

> **No coverage upload.** `ci.yml` does not send coverage to Codecov: the
> repository has no `CODECOV_TOKEN` secret, so Codecov rejected every upload.
> `codecov.yml` is left in place for when an upload step is re-added with a
> token; until then it has no effect and coverage is not a gate.

`CONTRIBUTING.md` requires a DCO sign-off (`git commit -s`) on every commit;
no workflow checks it, so it is a convention a human must honour rather than
something CI will catch.

## Don'ts

- **Don't hand-edit a generated `Containerfile`.** It is overwritten on every
  build. User customisation goes in the manifest, `build_files/*.sh`, or the
  `system_files/` overlay.
- **Don't unpin the actionlint image.** `actionlint.yml` uses a digest, not a
  tag, so a lint result is reproducible from the commit alone. The workflow
  comment carries the upgrade recipe (`docker buildx imagetools inspect`) —
  follow it and update the version comment alongside the digest.
- **Don't make lockfile resolution mandatory.** Package managers without a
  resolver, and hosts without podman, must keep working.
- **Don't lower the install bar in the README.** The documented install
  verifies `checksums.txt` *before* `sudo install`, deliberately: this binary
  runs as root, puts shims in `/usr/local/bin` ahead of `/usr/bin`, and owns a
  timer that rebases the host image. (Provenance is verified with keyless
  GitHub artifact attestations via `gh attestation verify`.)

## Releases

Driven by release-please (`release-please-config.json`,
`.release-please-manifest.json`), not by pushing tags. Merging the
`chore(main): release X.Y.Z` pull request makes release-please create the
`vX.Y.Z` tag and GitHub release, and the `goreleaser` job in
`release-please.yml` then attaches the binaries and `checksums.txt`. A tag
created with `GITHUB_TOKEN` does not start other workflows, so `release.yml`
runs goreleaser only for a `v*` tag pushed by hand, which is the escape hatch
outside the normal flow. Hand-editing `CHANGELOG.md` or a version string
fights the automation. See [`CONTRIBUTING.md`](CONTRIBUTING.md#releases) for
the full sequence.

## Working alongside Hive

This repository is worked by Hive, an automated agent fleet that claims
issues labelled `stage/010-actionable` + `approved-direction`. If you are
an agent that is not Hive, feed and unblock that pipeline rather than
running a parallel one. Canonical guidance:
<https://github.com/tuna-os/.github/blob/main/AGENTS.md#working-alongside-hive>

- Don't implement or open a PR covering a `stage/010-actionable` +
  `approved-direction` issue unless James explicitly directs you to;
  skip anything with a live `hive:claim`, `stage/020-claimed`, or
  `stage/030-pr-in-progress`.
- Shape Hive-ready issues (problem, evidence, scope, acceptance
  checklist) instead of writing parallel PRs, and never add
  `approved-direction` to your own filings — that is a human signal.
- An open PR covering an issue locks Hive out of it
  (`stage/040-covered-by-pr`), even if red or abandoned: land promptly
  or close it and release the issue. Resolve review threads promptly.
- Be CI-light: never re-run a full suite to check greenness (cancelled
  ≠ failed), don't push no-op branch updates, batch related changes.
- Label honestly (`epic` is never-claim; `stage/045-needs-decision`
  parks for a maintainer ruling) and don't strip Hive's `stage/*`,
  `agent/*`, or `hive/*` labels.
- Security-sensitive work (auth, crypto, canonicalisation,
  account-recovery, sec-check findings) stays human-gated: shape the
  issue, flag the risk, and stop.
