# BlackbirdWorks Toolkit

A single Go CLI (`toolkit`) and 15 reusable composite GitHub Actions for Go and Rust CI/CD pipelines.

[![Go Reference](https://pkg.go.dev/badge/github.com/blackbirdworks/toolkit.svg)](https://pkg.go.dev/github.com/blackbirdworks/toolkit)

## Install

### Go Binary

```bash
go install github.com/blackbirdworks/toolkit/cmd/toolkit@latest
```

Or build from source:

```bash
go build -trimpath -o bin/toolkit ./cmd/toolkit
```

### GitHub Actions

Use the root action to install `toolkit` onto `PATH` and run any command:

```yaml
- uses: BlackbirdWorks/toolkit@<commit-sha>
  with:
    version: v0.2.5
    checksums-sha256: <sha256-of-checksums.txt>
    require-checksum: "true"
    args: check gosum
```

Pinning `checksums-sha256` verifies the downloaded release archive across all platforms instead of trusting only the release manifest. Each release job summary prints the SHA-256 value, or you can inspect it directly:

```bash
gh release download v0.2.5 --repo BlackbirdWorks/toolkit --pattern checksums.txt --output - | sha256sum
```

To build from source instead of downloading a release binary, pass `version: source`.

## Command Groups

| Group | Commands | What it does |
| --- | --- | --- |
| CI & Gates | `ci-ok`, `retry`, `step soft\|report` | Job gate checks, retries, soft-fail steps, and structured summaries |
| Rust release builds | `rust auditable` | Drop-in for GoReleaser's build `tool` that builds through `cargo auditable` |
| CI tests | `rust coverage test`, `check secrets-selftest` | Runs instrumented cargo test jobs to lcov; proves a gitleaks config finds planted secret shapes |
| Coverage | `coverage merge\|report\|check-head` | Merges Go and LCOV profiles, emits Cobertura XML, checks thresholds and diff coverage |
| Sharding | `shard packages\|tests\|groups` | Deterministic round-robin or LOC-balanced sharding for Go packages and tests |
| Linting | `lint changed\|modimpact` | Targeted linting for changed files and Go module impact detection |
| Fuzzing | `fuzz list\|run\|corpus merge` | Discovers and runs Go/Rust fuzz targets with corpus minimization and merging |
| PGO | `rust pgo ...`, `go pgo ...` | Profile-guided optimization workflows (`collect`, `changed`, `validate`, `check`, `overlap`, `bench`, `pr-body`, `open-pr`, `instrument`, `train`, `merge`, `ship`) |
| Parser generation | `go antlr-gen` | Downloads SHA-256-verified ANTLR jar, runs pinned Docker image, and optionally strips dummy gotos (`--strip-file`) and formats Go output (`--format`) |
| Driver checks | `driver-check` | Verifies `ofrep-providers` driver images concurrently against the HTTP/WebSocket contract (and lockfile SDK versions when `--lock` or `--root` is provided) |
| Releases | `release plan\|preflight\|publish\|verify-files\|verify-images\|prune` | Semver/fixed-major planning, draft publishing, cosign & attestation verification, image tagging |
| Checks | `check gosum\|changes\|dockerfiles\|action-pins\|sbom\|sarif-normalize` | Verifies `go.sum`, pinned SHAs, exact SPDX SBOMs, Dockerfiles, and SARIF output |
| Docker & Cache | `docker pull\|platform-digest\|verify-image\|verify-archives`, `cache trim\|cleanup` | Container pulling, verification, and CI cache cleanup |
| Golden | `golden manifest\|drift\|refresh\|copy` | Checks manifests, runs recorders, and copies pinned source files with SHA-256 manifests |
| Benchmarks | `bench compare\|proving\|train` | Relay comparison harness, interleaved before/after proving runs, and PGO training workload |
| GitHub | `github pr-comment\|issue-sync\|setup-go-env\|drift` | Sticky PR comments, tracking issue sync, Go temp/cache setup, and drift PRs |
| Runner | `tool install`, `runner swap\|free-disk`, `dependabot safe` | Checksum-verified tool installs, runner disk/swap setup, Dependabot checks |

Top-level aliases (`toolkit pgo ...`) remain available alongside the grouped `toolkit rust ...` and `toolkit go ...` subcommands.

## Composite Actions

- `BlackbirdWorks/toolkit` (root installer + command runner; accepts `args`, `args-json`, or `args-lines`)
- `BlackbirdWorks/toolkit/actions/cache-cleanup`
- `BlackbirdWorks/toolkit/actions/ci-ok`
- `BlackbirdWorks/toolkit/actions/coverage`
- `BlackbirdWorks/toolkit/actions/coverage-merge`
- `BlackbirdWorks/toolkit/actions/dependabot-safe`
- `BlackbirdWorks/toolkit/actions/docker-pull`
- `BlackbirdWorks/toolkit/actions/fuzz-plan`
- `BlackbirdWorks/toolkit/actions/pr-comment`
- `BlackbirdWorks/toolkit/actions/release-plan`
- `BlackbirdWorks/toolkit/actions/retry`
- `BlackbirdWorks/toolkit/actions/go-cache-trim`
- `BlackbirdWorks/toolkit/actions/setup`
- `BlackbirdWorks/toolkit/actions/setup-go-env`
- `BlackbirdWorks/toolkit/actions/shard`
- `BlackbirdWorks/toolkit/actions/tool-install`

## Common Examples

### CI Gate Job

```yaml
- uses: BlackbirdWorks/toolkit/actions/ci-ok@<commit-sha>
  with:
    needs: ${{ toJSON(needs) }}
    allow-skipped: "true"
    summary: "true"
```

### Coverage Report (Go or LCOV)

```yaml
- uses: BlackbirdWorks/toolkit/actions/coverage@<commit-sha>
  with:
    profiles: "coverage/"
    merged: "coverage/report/merged.out"
    cobertura: "coverage/report/cobertura.xml"
    target-line: "90"
    min-line: "90"
    diff-base: "origin/main"
```

### Release Planning (Fixed-Major Scheme)

```yaml
- uses: BlackbirdWorks/toolkit/actions/release-plan@<commit-sha>
  with:
    bump: ${{ inputs.bump }}
    dry-run: ${{ inputs.dry_run }}
    scheme: fixed-major
    fixed-major: "1"
    min-tag: v1.1.0
    allowed-bumps: "minor,major"
    version-file: VERSION
```

## Deep Dive & Reference

See [ARCHITECTURE.md](ARCHITECTURE.md) for the full CLI command reference, legacy script mappings, sharding semantics, process-group/signal handling, Rust PGO directory invariants, split GoReleaser publishing, and checksum pinning details.

### Golden Fixture Manifest

`toolkit golden manifest` checks that every tracked fixture file is named by exactly one manifest entry, that every entry names a file and an existing recorder, and, with `--compared`, that the recorded files are the ones a drift run compared. It does not compare file contents. The repository keeps two files, both YAML (or JSON):

```yaml
# .github/golden.yaml
manifest: testdata-manifest.yaml  # paths are relative to --root (default ".")
recorders: tools/golden           # directory the recorder paths are relative to
files:                            # tracked files the manifest must name; * stays in a folder, ** crosses folders
  - crates/*/tests/**
exclude:
  - "**.rs"
```

```yaml
# testdata-manifest.yaml: each entry has a recorder or a reason
entries:
  - path: crates/app/tests/golden/rows.jsonl
    recorder: rows/main.go
  - path: crates/app/tests/fixtures/**
    reason: written by hand
```

```yaml
- uses: BlackbirdWorks/toolkit@main
  with:
    args: golden manifest --config .github/golden.yaml
```

`toolkit golden drift` runs the recorders that the same config lists under `commands`, compares what they write with the tree and then checks the manifest; `golden refresh` writes the differing fixtures instead. The config fields are in [ARCHITECTURE.md](ARCHITECTURE.md#golden-recorders).

Each problem is one `::error::` line on stderr, followed by a count on stdout; `--json` writes the result as JSON instead. Exit status is 1 on any problem and 2 when the config or manifest cannot be used.

## Development

```bash
go mod tidy
go vet ./...
go test -race -shuffle=on -count=1 -covermode=atomic -coverprofile=coverage.out ./...
go run ./cmd/toolkit coverage report coverage.out --min-line 90
```

PR CI runs fuzz target seeds via `go test`. `.github/workflows/fuzz.yml` runs every `Fuzz*` target with a bounded `-fuzztime` (default `15s`) weekly and on manual dispatch.

Contributor guidelines live in [AGENTS.md](AGENTS.md).

## License

MIT — see [LICENSE](LICENSE).
