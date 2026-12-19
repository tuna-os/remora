# Runbook: take a remora adoption snapshot

**Applies to**: the Q4 goal "remora usage surfaces in an org adoption
snapshot" (tracker: #110; decision recorded in `ROADMAP.md`).

## What an adoption snapshot is

Remora has **no in-tool telemetry**, and this runbook does not add any.
An adoption snapshot is built from **public signals only**:

1. **Release downloads** — the `download_count` of every asset of every
   `tuna-os/remora` GitHub release.
2. **TunaOS pins** — the TunaOS image builds that install a pinned remora
   version (`tuna-os/tunaos`).

Download counts include CI, mirrors and bots, so read them as a trend, not a
head count of users.

## What counts as "surfaces"

The goal is met when this file holds a dated table in **Snapshots** below,
listing download counts **per release** and **each TunaOS image that pins
remora**. Add a new row set at each Q close (or on request).

## Collecting the signals

No secrets are needed. The unauthenticated GitHub API allows 60 requests per
hour per IP, which is plenty.

### 1. Downloads per release

```sh
curl -fsS "https://api.github.com/repos/tuna-os/remora/releases?per_page=100" |
  jq -r '.[] | [.tag_name, .published_at[:10], ([.assets[].download_count] | add // 0)] | @tsv'
```

Columns: tag, publish date, summed `download_count` over `assets[]`. For a
total, add `| awk '{s+=$3} END {print s}'`. If there are over 100 releases,
add `&page=2` and so on.

### 2. TunaOS images that pin remora

```sh
d=$(mktemp -d)
git clone -q --depth 1 https://github.com/tuna-os/tunaos "$d/tunaos"
grep -n '^REMORA_VERSION=' "$d/tunaos/build_scripts/install-remora.sh"
grep -lE 'install-remora\.sh' "$d"/tunaos/Containerfile.* "$d"/tunaos/build_scripts/26-packages-post.sh
```

The first `grep` gives the pinned version (one pin shared by every image).
The second lists the files that run `install-remora.sh`: each
`Containerfile.<base>` listed is a base family that installs remora
directly, and `26-packages-post.sh` covers the dnf-based variants. Record
the commit of the clone (`git -C "$d/tunaos" rev-parse --short HEAD`).

## Snapshots

### 2026-12-19 (tunaos `c4bfe0b`)

Downloads per release (`tuna-os/remora`):

| Release | Published | Downloads |
|---------|-----------|-----------|
| v0.4.8 | 2026-12-01 | 5295 |
| v0.4.7 | 2026-11-24 | 30 |
| v0.4.6 | 2026-10-30 | 15617 |
| v0.4.5 | 2026-10-16 | 11129 |
| v0.4.4 | 2026-10-15 | 35 |
| v0.4.3 | 2026-09-24 | 2484 |
| v0.4.2 | 2026-09-03 | 2832 |
| v0.4.1 | 2026-09-02 | 28 |
| v0.4.0 | 2026-08-26 | 873 |
| v0.3.0 | 2026-08-26 | 10 |
| v0.2.0 | 2026-07-11 | 5479 |
| v0.1.0 | 2026-07-11 | 9 |
| **Total** | | **43821** |

TunaOS images pinning remora (`REMORA_VERSION="v0.4.8"` in
`build_scripts/install-remora.sh`):

| Image family | How it installs remora |
|--------------|------------------------|
| dnf-based variants (incl. `Containerfile.el10`) | `build_scripts/26-packages-post.sh` |
| `Containerfile.arch` | `install-remora.sh` directly |
| `Containerfile.debian` | `install-remora.sh` directly |
| `Containerfile.ubuntu` | `install-remora.sh` directly |
| `Containerfile.opensuse` | `install-remora.sh` directly |
| `Containerfile.wolfi` | `install-remora.sh` directly |
| `Containerfile.gentoo` | `install-remora.sh` directly |
