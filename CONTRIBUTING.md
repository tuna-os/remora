# Contributing to remora

Thank you for helping improve `remora`! This guide covers local setup, validation workflows, code style, and submission requirements.

<!-- hive-contribute-plea: donated-compute appeal, keep in sync across repos -->
## Contribute compute — no code needed

**[Donate time with your AI CLI](https://hub.tunaos.org/#contribute).**

Your machine runs one task at a time using your signed-in AI coding CLI.
The relay alternates between eligible **School** (OS) and **Reef** (apps)
hives after each task. If one hive has no work, the other can continue.

The guide covers prerequisites, verified `just` setup, credentials, provider
costs, and how to stop with Ctrl+C. Your subscription quota or API charges apply.
Never post account credentials or API keys in issues or pull requests.

## Development Requirements

- **Go**: The version declared in `go.mod`
- **just**: Command runner (optional, but recommended)
- **git**: For version control and signing commits

## Getting Started

1. Fork and clone the repository:
   ```bash
   git clone https://github.com/tuna-os/remora.git
   cd remora
   ```

2. Verify your setup:
   ```bash
   go build ./...
   go test ./...
   ```

New to the codebase? See [`ARCHITECTURE.md`](ARCHITECTURE.md) for a high-level overview of the package boundaries, CLI entry points, and state lifecycle.

## Local Validation Workflow

Before submitting a pull request, ensure all local checks pass. You can run the checks using `just` or raw `go` commands:

### Using `just` (Recommended)

```bash
just check
```

`just check` runs formatting verification (`gofmt`), static analysis (`go vet`), and unit testing (`go test`).

CI also runs `golangci-lint`, which `just check` does not. To run it locally,
install the version pinned in `.github/workflows/ci.yml` and run it from the
repository root (`go install` puts it in `$(go env GOPATH)/bin`, which must be
on `PATH`):

```bash
v=$(awk '/golangci-lint-action@/{f=1} f&&/version:/{print $2; exit}' .github/workflows/ci.yml)
go install "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@${v}"
golangci-lint run
```

### Using `go` CLI directly

- **Formatting**:
  ```bash
  test -z "$(gofmt -l $(find . -name '*.go' -not -path './vendor/*'))"
  ```
- **Linting**:
  ```bash
  go vet ./...
  ```
- **Testing**:
  ```bash
  go test ./... -count=1
  ```

### Mutation testing

```bash
just mutate
```

`just mutate` runs [gremlins](https://github.com/go-gremlins/gremlins), at the
version pinned in the `justfile`, against `internal/resolve`,
`internal/manifest` and `internal/buildplan`. It changes the code one small
piece at a time and checks that a test fails for each change. It takes a few
minutes and is not part of `just check` or CI.

The minimum test efficacy (killed mutants as a share of killed plus lived) is
**90%**; below that the command fails. Each `LIVED` line in the output names a
change no test noticed. Add a test for it when the change would alter
behaviour. Some survivors are expected: they alter only log output, or are
equivalent to the original code.

## Diagnostic Logging Contract

`remora` emits structured diagnostic records via stdlib `log/slog` (`slog.NewTextHandler` on `stderr`) with no external telemetry exporter or separate logger abstraction package.

- **Toggle**: Off by default (`slog.LevelWarn`) so normal `stderr` output stays clean for existing scripts. Enable `slog.LevelDebug` diagnostics with either `--verbose` or `REMORA_DIAGNOSTICS=1` (also accepts `true`, `yes`, or `on`, case-insensitive). The environment variable allows enabling diagnostics for systemd-driven `remora-build.service` runs via a unit drop-in (`Environment=REMORA_DIAGNOSTICS=1`).
- **Error wrapping**: Package boundaries wrap errors with `fmt.Errorf("<phase>: %w", err)` so returned errors name the failing phase while preserving sentinel errors (such as `os.ErrNotExist`).
- **Common record fields**:
  - `phase`: Operation phase identifier:
    - Manifest & base pins: `manifest.load`, `manifest.save`, `base.pin`
    - Build planning: `base.resolve`, `base.upgrade`, `base.rebase`, `apply.plan`, `pm.resolve`, `lock.resolve`, `reconcile`
    - Factory & systemd: `context.generate`, `units.reconcile`, `uupd.arm`, `triggers.enable`, `triggers.disable`, `systemd`
    - Host, lockfile, registry, bootc, CLI: `pm.detect`, `pm.probe`, `lock.probe`, `registry.inspect`, `registry.local`, `bootc.switch`, `build.start`, `shims.install`, `shims.remove`
  - `duration_ms`: Elapsed operation duration in milliseconds for timed operations.
  - `error_category`: Bounded failure category emitted on failure records (`manifest_read_error`, `manifest_parse_error`, `manifest_validation_error`, `manifest_encode_error`, `manifest_write_error`, `state_write_error`, `base_resolve_error`, `registry_error`, `image_missing`, `pm_detect_error`, `lock_resolve_error`, `context_generate_error`, `systemd_error`, `bootc_error`, `shim_error`).
  - `err`: Underlying error value on failure records.

## Pull Request Guidelines

1. **Signed Commits**: All commits must include a Developer Certificate of Origin (DCO) sign-off:
   ```bash
   git commit -s -m "feat: add support for custom package flag"
   ```
2. **Target Branch**: Submit pull requests against the `main` branch.
3. **Tests**: Add unit tests for new functionality or bug fixes in `internal/`.
4. **Documentation**: Update `README.md` or `ROADMAP.md` if changing user-facing behaviors or CLI arguments.
5. **Conventional commit titles**: pull requests are squash-merged, so the PR
   title becomes the commit subject on `main` — and that subject is what
   decides the next version and the changelog entry. Use a conventional
   prefix:

   | Prefix | Effect on the next release |
   |---|---|
   | `feat:` | minor bump (`0.2.0` → `0.3.0`), listed under **Features** |
   | `fix:` | patch bump (`0.2.0` → `0.2.1`), listed under **Bug Fixes** |
   | `perf:` / `refactor:` / `docs:` | patch bump, listed under their section |
   | `test:` / `ci:` / `build:` / `chore:` | kept out of the changelog |
   | `feat!:` or a `BREAKING CHANGE:` footer | minor bump while below 1.0 |

   The minor-not-major behavior for breaking changes is deliberate while
   remora is below 1.0, and is set by `bump-minor-pre-major` in
   `release-please-config.json`.

   A subject with no recognized prefix — or with something before it, like
   `[agent] fix: ...` — is not classified, so it lands on `main` without
   appearing in the changelog.

## Releases

Releases are automated with
[release-please](https://github.com/googleapis/release-please). There is
nothing to tag by hand.

1. Merge your PR to `main` with a conventional title (see above).
2. release-please opens or updates a pull request titled
   `chore(main): release X.Y.Z`, containing the computed version bump and the
   generated `CHANGELOG.md` entry. It stays open and accumulates changes.
3. Merging that release PR cuts the release: release-please pushes the `vX.Y.Z`
   tag and creates the GitHub release from the changelog entry, then
   goreleaser builds the amd64/arm64 binaries and attaches them along with
   `checksums.txt`.

Do not edit `CHANGELOG.md` or `.release-please-manifest.json` by hand — both
are generated, and hand edits are overwritten on the next run.

The release pull request is opened by a bot using `GITHUB_TOKEN`, and events
from that token do not start workflow runs — so it would arrive with no checks
on it. The release workflow works around this by dispatching CI onto the
release branch explicitly (`workflow_dispatch` is the documented exception
that always creates a run), which attaches the checks to the pull request's
head commit. If those checks are ever missing, the release is still safe to
cut when CI is green on `main` for the commit being released: the release PR
only touches generated metadata.

`.github/workflows/release.yml` still fires on a hand-pushed `v*` tag. That is
the escape hatch for releasing outside this flow; the normal path is merging
the release PR.
