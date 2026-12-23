# BlackbirdWorks Toolkit

A single Go [Kong](https://github.com/alecthomas/kong) CLI (`toolkit`) and collection of composite GitHub Actions replacing duplicated Python, inline Node.js, and shell/jq CI tooling across `gopherstack`, `huma-middleware`, `semaphore`, and `semaffore`.

## Installation

### Local CLI

```bash
go build -trimpath -o bin/toolkit ./cmd/toolkit
```

### GitHub Actions

Use the root action to install `toolkit` onto `PATH` (and optionally run a command), or use a typed composite sub-action directly:

```yaml
- uses: BlackbirdWorks/toolkit@main
  with:
    args: check gosum
```

```yaml
- uses: BlackbirdWorks/toolkit/actions/ci-ok@main
  with:
    needs: ${{ toJSON(needs) }}
    allow-skipped: "true"
    summary: "true"
```

All actions download verified release archives from GitHub Releases when a semver tag (`vX.Y.Z`) is specified (or present in `VERSION`), and fall back cleanly to a cached `go build ./cmd/toolkit` when running from source.

## CLI Command Reference

| Command | Replaces |
|---|---|
| `toolkit ci-ok` | `ci-ok` jobs (`semaphore`, `semaffore`, `huma-middleware`), shard gate jobs (`gopherstack`), coverage suite completeness (`semaphore`) |
| `toolkit coverage merge` | `gopherstack/cmd/covmerge` |
| `toolkit coverage report` | `semaphore/.github/ci-scripts/coverage.py`, `gopherstack/ci.yml` Smart Coverage Report JS, `huma-middleware/Taskfile.yml` awk threshold |
| `toolkit coverage check-head` | `semaphore/ci.yml` PR merge-tree check |
| `toolkit shard packages` | `gopherstack/ci.yml` unit chunking, `gopherstack/scripts/lint-shard.sh` |
| `toolkit shard tests` | `gopherstack/ci.yml` integration/terraform `grep`+`awk` test chunking |
| `toolkit shard groups list\|check` | `semaphore/.github/ci-scripts/test-pkgs.sh` |
| `toolkit lint modimpact` | `gopherstack/scripts/lint-modimpact.sh` |
| `toolkit lint changed` | `gopherstack/scripts/lint-changed.sh` |
| `toolkit fuzz list\|run` | `semaphore/.github/ci-scripts/fuzz.sh`, `semaffore/.github/ci-scripts/fuzz.sh`, `huma-middleware/Taskfile.yml` fuzz loop, `semaphore/ci.yml` `fuzz-plan` |
| `toolkit release plan` | `release-plan.sh` (`semaphore`, `semaffore`, `huma-middleware`) |
| `toolkit release images` | `release-images.sh` (`semaphore`, `semaffore`) |
| `toolkit release image-tags` | `semaffore/.github/ci-scripts/image-tags.sh` |
| `toolkit release create-tag` | `semaffore/.github/ci-scripts/create-tag.sh` |
| `toolkit release outcome` | `semaffore/.github/ci-scripts/release-outcome.sh` |
| `toolkit release check-version` | `semaffore/.github/ci-scripts/check-version.sh` |
| `toolkit release snapshot-image` | `semaffore/.github/ci-scripts/snapshot-image.sh` |
| `toolkit release staging-versions` | `semaffore/.github/ci-scripts/staging-versions.sh` |
| `toolkit release signature-versions` | `semaffore/.github/ci-scripts/signature-versions.sh` |
| `toolkit release cleanup-staging` | `semaffore/.github/ci-scripts/cleanup-staging.sh` |
| `toolkit dependabot safe` | `semaphore/.github/ci-scripts/automerge-safe.py` |
| `toolkit check gosum` | `semaphore/.github/ci-scripts/gosum-shape.sh` |
| `toolkit check changes` | `semaphore/ci.yml` `changes` job |
| `toolkit check dockerfiles` | `semaphore/ci.yml` Dockerfile `USER`/`ENTRYPOINT` check |
| `toolkit retry` | `semaphore/.github/ci-scripts/retry.sh`, inline `go mod download` retry loops |
| `toolkit docker pull` | `semaphore/.github/ci-scripts/pull-images.sh`, `gopherstack/ci.yml` RDS image pre-pull |
| `toolkit docker platform-digest` | `semaffore/.github/ci-scripts/platform-digest.sh` |
| `toolkit docker verify-image` | `semaffore/.github/ci-scripts/verify-image.sh` |
| `toolkit docker verify-archives` | `semaffore/.github/ci-scripts/verify-archives.sh` |
| `toolkit cache trim` | `gopherstack/scripts/gocache-trim.sh` |
| `toolkit cache cleanup` | `semaphore/ci.yml` `cache-cleanup` job |
| `toolkit github pr-comment` | `gopherstack/ci.yml` & `semaffore/claude-review.yaml` sticky PR comment upsert |
| `toolkit github issue-sync` | `semaphore/vuln.yml` & `semaffore/nightly.yaml` tracking issue sync |
| `toolkit github setup-go-env` | `gopherstack/ci.yml` & `semaphore/.github/actions/setup-go` temp/cache env setup |

## Composite Actions

- `BlackbirdWorks/toolkit` (root installer + runner)
- `BlackbirdWorks/toolkit/actions/setup` (installer + runner for self-repository `$/actions/setup` use)
- `BlackbirdWorks/toolkit/actions/ci-ok`
- `BlackbirdWorks/toolkit/actions/coverage`
- `BlackbirdWorks/toolkit/actions/shard`
- `BlackbirdWorks/toolkit/actions/release-plan`
- `BlackbirdWorks/toolkit/actions/dependabot-safe`
- `BlackbirdWorks/toolkit/actions/fuzz-plan`
- `BlackbirdWorks/toolkit/actions/cache-cleanup`
- `BlackbirdWorks/toolkit/actions/setup-go-env`

## Common Usage Examples

### Coverage Report with Cobertura XML, Codecov Sync, and Diff Floor

```yaml
- uses: BlackbirdWorks/toolkit/actions/coverage@main
  with:
    profiles: "coverage/"
    exclude-file: ".github/ci-scripts/coverage-exclude.txt"
    check-codecov: "codecov.yml"
    merged: "coverage/report/merged.out"
    cobertura: "coverage/report/cobertura.xml"
    target-line: "90"
    min-line: "90"
    diff-base: "origin/main"
```

### Package Sharding (LOC-Balanced Lint or Round-Robin Tests)

```yaml
- id: shard
  uses: BlackbirdWorks/toolkit/actions/shard@main
  with:
    strategy: loc
    index: ${{ matrix.shard }}
    total: "8"
    golangci-config: .golangci.yml
    format: rel
```

### Release Planning (Per-Repo Policy via Flags)

```yaml
# semaphore style (minor/major only, allow prerelease + push)
- uses: BlackbirdWorks/toolkit/actions/release-plan@main
  with:
    bump: ${{ inputs.bump }}
    dry-run: ${{ inputs.dry_run }}
    allowed-bumps: "minor,major"
    allow-prerelease: "true"
    allow-push: "true"

# huma-middleware style (resume existing tag, prerelease floor guard)
- uses: BlackbirdWorks/toolkit/actions/release-plan@main
  with:
    bump: ${{ inputs.bump }}
    dry-run: ${{ inputs.dry_run }}
    resume-existing: "true"
    check-prerelease-floor: "true"
    module-path: github.com/blackbirdworks/huma-middleware
```

## Development

```bash
go mod tidy
go vet ./...
go test -race -shuffle=on -count=1 -covermode=atomic -coverprofile=coverage.out ./...
go run ./cmd/toolkit coverage report coverage.out --min-line 90
```
