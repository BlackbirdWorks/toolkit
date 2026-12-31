# Architecture & Internals

Detailed CLI command mappings, sharding rules, signal/process-group behavior, Rust PGO directory invariants, and release verification mechanics for `toolkit`. For everyday installation and quick-start usage, see [README.md](README.md).

---

## Design Overview

`toolkit` consolidates duplicated CI scripts (Python, Node.js, shell/`jq`) from `gopherstack`, `huma-middleware`, `semaphore`, and `semaffore` into one statically compiled Go [Kong](https://github.com/alecthomas/kong) CLI plus typed composite GitHub Actions under `actions/`.

Language-specific commands live in standalone Go packages (`internal/rust`, `internal/golang`) so each can be tested independently (`go test ./internal/rust/...`, `go test ./internal/golang/...`).

---

## Security & Tool Configuration

### Pinning the binary

A commit pin covers the action's files, not the release archive it downloads: the archive is checked against `checksums.txt` of the same release, which whoever can replace a release can replace too. Put the SHA-256 of that `checksums.txt` in your workflow and every action refuses anything else:

```yaml
- uses: BlackbirdWorks/toolkit@<commit SHA of the release tag>
  with:
    version: v0.2.4
    checksums-sha256: <value for v0.2.4>
    require-checksum: "true"
    args: check gosum
```

- `checksums-sha256` covers all platforms. With it, a mismatch or a failed download stops the step (there is no fallback to a source build), and a previously cached unpinned binary is not reused.
- `require-checksum: "true"` also fails the step when `checksums-sha256` is missing. Without either input the action installs as before and prints a warning.
- A pin or `require-checksum` with any other `version` that is not `vX.Y.Z` fails the step.
- `version: source` builds from the pinned commit instead (needs Go); no checksum applies.

Each release run prints the value in its job summary. To read it yourself, or to refresh it when moving to a new version:

```bash
gh release download v0.2.4 --repo BlackbirdWorks/toolkit --pattern checksums.txt --output - | sha256sum
```

Update bots do not recompute this value: change `version`, the commit SHA and `checksums-sha256` in the same pull request.

### Tool paths

`release`, `docker` and `check sbom` take the paths of `gh`, `cosign` and `docker` from the flags `--gh`, `--cosign` and `--docker`, or from `TOOLKIT_GH`, `TOOLKIT_COSIGN` and `TOOLKIT_DOCKER`. The plain `GH`, `COSIGN` and `DOCKER` variables are ignored.

All actions download verified release archives from GitHub Releases when a semver tag (`vX.Y.Z`) is specified (or present in `VERSION`), and fall back cleanly to a cached `go build ./cmd/toolkit` when running from source.

## Language Subcommand Groups

Language-specific commands are grouped under `toolkit rust` (`internal/rust`) and `toolkit go` (`internal/golang`) so each language can also be tested as a standalone Go package (`go test ./internal/rust/...`, `go test ./internal/golang/...`). Top-level commands remain available for backwards compatibility.

| Group | Subcommands |
|---|---|
| `toolkit rust` | `pgo instrument\|train\|merge\|profile\|build\|check\|ship\|adopt\|measure`, `fuzz list\|run\|corpus merge`, `coverage merge\|report\|test`, `export-binaries`, `import-binary`, `auditable` |
| `toolkit go` | `pgo changed\|validate\|check\|overlap\|collect\|bench\|pr-body\|open-pr`, `antlr-gen`, `lint changed\|modimpact`, `shard packages\|tests\|groups`, `coverage merge\|report\|check-head`, `fuzz list\|run`, `setup-env`, `cache-trim`, `check gosum\|sarif-normalize` |

## CLI Command Reference

| Command | Replaces / Purpose |
|---|---|
| `toolkit ci-ok` | `ci-ok` jobs (`semaphore`, `semaffore`, `huma-middleware`), shard gate jobs (`gopherstack`), coverage suite completeness (`semaphore`) |
| `toolkit coverage merge` | Go profile merge (`gopherstack/cmd/covmerge`) and LCOV tracefile merge (`--format auto\|go\|lcov`) |
| `toolkit coverage report` | Go & LCOV coverage report, Cobertura XML, Codecov sync, diff coverage, custom `--title`/`--header-file`, per-package/per-file thresholds (`--package-min` and `--file-min` gate line coverage; `--config` thresholds gate statement coverage for Go profiles and line coverage for LCOV), LCOV `--include`/`--show-excluded`/`--group-depth`/`--compare`/`--files-under` |
| `toolkit coverage check-head` | `semaphore/ci.yml` PR merge-tree check |
| `toolkit rust coverage test <job>` | `semaffore/.github/ci-scripts/coverage.sh` (one instrumented `cargo llvm-cov` job to one lcov file: the whole workspace, the test files gated by a cargo feature, or an external command under `cargo llvm-cov show-env`; `--config`, `--out`, `--json`) |
| `toolkit rust auditable <command> [args...]` | `semaffore/.github/ci-scripts/auditable-cargo.sh` (`cargo auditable <command> [args...]`, for a release tool's build `tool`; also invoked via a `toolkit-cargo-auditable` symlink) |
| `toolkit check secrets-selftest` | `semaffore/.github/ci-scripts/secrets-selftest.sh` and `semaphore/.github/ci-scripts/secrets-selftest.sh` (concurrent positive/negative gitleaks scans, `--check-gosum`, `--json`) |
| `toolkit shard packages` | `gopherstack/ci.yml` unit chunking, `gopherstack/scripts/lint-shard.sh` |
| `toolkit shard tests` | `gopherstack/ci.yml` integration/terraform test chunking (emits `^$` and `count=0` for empty shards) |
| `toolkit shard groups list\|check` | `semaphore/.github/ci-scripts/test-pkgs.sh` |
| `toolkit lint modimpact` | `gopherstack/scripts/lint-modimpact.sh` |
| `toolkit lint changed` | `gopherstack/scripts/lint-changed.sh` (auto build-tag detection/grouping, dot-dir & path-prefix exclusions, `--trim-cache`) |
| `toolkit fuzz list\|run` | Go & Rust fuzz target discovery and execution (`--config`, `--keep-dir`, auto `-dict=`, `--minimise` (a failed replace or bound of the kept corpus is an error naming the step; the old corpus stays; `-> kept N inputs of T, B bytes` on success), `--max-kept-bytes`, duration bounds, preserves `RUSTUP_TOOLCHAIN`) |
| `toolkit fuzz corpus merge` | Replace only per-target corpus directories present in `--from` inside `--into` |
| `toolkit rust pgo instrument\|train\|merge\|profile\|build\|check\|ship\|adopt\|measure` | `semaffore/.github/ci-scripts/pgo-train.sh` (also aliased at `toolkit pgo ...`) |
| `toolkit go pgo changed\|validate\|check\|overlap\|collect\|bench\|pr-body\|open-pr` | `semaphore/.github/ci-scripts/pgo.sh`, `pgo-open-pr.sh`, `pgo-pr-body.sh` (concurrent `overlap` and `bench` compilation/`benchstat`) |
| `toolkit go antlr-gen` | `semaphore/rules/parser/gen.sh` (atomic SHA-256-verified jar download, pinned Docker image via `TOOLKIT_DOCKER`, unreachable goto stripping, `gofmt`) |
| `toolkit driver-check` | `ofrep-providers/selfcheck/selfcheck.py` (embedded JSON fixtures, RFC 6455 WebSocket relay isolated per kind API key, concurrent kind checks by default, lockfile verification for Go/JS/Python/Java/.NET) |
| `toolkit step soft` | `semaffore/.github/ci-scripts/pgo-step.sh` (streams output, records `cause=`, preserves exit status; `--log FILE` keeps a copy of stdout) |
| `toolkit step report` | `semaffore/.github/ci-scripts/pgo-report.sh` (warnings, summary lines, `failed=` output; never fails job) |
| `toolkit tool install` | Manifest-driven, SHA-256-verified binary/tree installer (`.tar.gz`, `.tar.xz`, `.zip`, raw; supports `version_file`/`version_regex` and `checksums_url`) |
| `toolkit runner swap` | Create/enable Linux swap file (skips when swap already active unless `--replace`) |
| `toolkit runner free-disk` | Remove selected preinstalled runner SDKs/images and report freed space |
| `toolkit release plan` | Release planning (`--scheme semver\|fixed-major`, `--fixed-major`, `--min-tag`, `--reserve-range`, `--bump-map`, `--version-file`) |
| `toolkit release preflight` | Refuse already-published releases (404-only check), require check runs, verify HEAD/absent tag |
| `toolkit release draft-id` | Find the unique draft GitHub Release ID for a tag (`release-id=`) |
| `toolkit release publish` | Tag verified image digest (version tag first, moving tags second), publish draft release last with matching `make_latest` |
| `toolkit release verify-files` | Download draft release assets by numeric ID, verify SHA-256 checksums, `cosign verify-blob`, and `gh attestation verify` |
| `toolkit release verify-images` | Verify `cosign verify`, `gh attestation verify oci://...`, and required platforms for every image in `images.json` |
| `toolkit release notes-footer` | Release notes footer (heading, sentence, fenced report lines in file name order) for `goreleaser release --release-footer`; empty files are skipped; prints the number of files used, exits 0 with none (the block then reads `not measured`) |
| `toolkit release prebuilt-env` | Create the `toolkit-import-binary` link beside toolkit and write `SOURCE_DATE_EPOCH` (commit time of `HEAD`) to `GITHUB_ENV` |
| `toolkit release export-binaries` | Copy GoReleaser-built binaries (`dist/<name>_<triple>*/<name>`) to `<out>/<triple>/<name>` |
| `toolkit release import-binary` | Stand in for `cargo zigbuild` during publish (also invoked directly via `toolkit-import-binary` symlink) |
| `toolkit release prune` | Delete old GitHub Releases and assets while keeping the newest N (tags preserved by default) |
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
| `toolkit check action-pins` | Require full 40-hex or 64-hex commit SHA pins on GitHub Actions `uses:` references |
| `toolkit check sbom` | Verify SPDX JSON files or container image SBOMs contain required exact package names (`--require`), and/or list exactly the crates of a file (`--exact FILE`; with `--image`, `--exact-image PLATFORM=FILE` per platform). The file is `cargo tree -e normal,no-proc-macro --prefix none` output for the build's target and features; names and versions are compared and both differences are printed. It reports only: the SBOM is not edited |
| `toolkit check sarif-normalize` | Deduplicate `stacks` and add default `locations` for `govulncheck -mode=binary -format sarif` |
| `toolkit retry` | `semaphore/.github/ci-scripts/retry.sh`, inline `go mod download` retry loops |
| `toolkit docker pull` | `semaphore/.github/ci-scripts/pull-images.sh`, `gopherstack/ci.yml` RDS image pre-pull |
| `toolkit docker platform-digest` | `semaffore/.github/ci-scripts/platform-digest.sh` |
| `toolkit docker verify-image` | `semaffore/.github/ci-scripts/verify-image.sh` |
| `toolkit docker verify-archives` | `semaffore/.github/ci-scripts/verify-archives.sh` |
| `toolkit cache trim` | `gopherstack/scripts/gocache-trim.sh` |
| `toolkit cache cleanup` | `semaphore/ci.yml` `cache-cleanup` job |
| `toolkit github pr-comment` | Sticky PR comment upsert |
| `toolkit github issue-sync` | Tracking issue sync |
| `toolkit github setup-go-env` | Temp/cache env setup (`--sudo`, `--vars`) |
| `toolkit github drift` | Detect drift in generated files and fail or open/update a signed PR |
| `toolkit golden manifest` | `semaffore/tools/golden/manifest.py` (every tracked fixture is named by one manifest entry, every entry names a file and an existing recorder; with `--compared`, the recorded files are the compared ones) |
| `toolkit golden drift` | `semaffore/tools/golden/drift.sh` (run the recorders of the config, compare each fixture with the tree, report per file, then check the manifest; `--ref`, `--only`, `--json`). `differential.sh` is a second config of the same command |
| `toolkit golden refresh` | `drift.sh --record` and the run step of `bootstrap/refresh.sh` (the same run, writing the fixtures that differ) |
| `toolkit golden copy` | `semaffore/tools/golden/live/scenario_copy` (formerly `provider_tests/copy.sh`; copy tracked regular files from a clean source checkout, apply replacements including `findBase64`, stage every file before renaming any, with the mode git records, `0644` or `0755`, or `--check` a config-ordered SHA-256 `SOURCE.json` manifest) |
| `toolkit bench compare gen\|up\|relay\|down\|report` | `semaffore/bench/compare/compare.py` (Go vs Rust HTTP-only OFREP comparison harness, equality checks, and `result.md` report) |
| `toolkit bench proving request\|public\|cluster\|proxy` | `semaffore/bench/compare/proving.py` (interleaved before/after measurements with `/proc` CPU/RSS accounting and in-process delayed proxy) |
| `toolkit bench train` | `semaffore/bench/compare/train.py` (fixed 10-row PGO training workload with status verification and graceful `SIGTERM` shutdown) |

### Configs of the CI test commands

`rust coverage test` reads:

```yaml
feature: emulator                  # test files behind `#![cfg(feature = "emulator")]`
tests: [crates/*/tests/*.rs]
env: [LLVM_PROFILE_FILE_NAME=app-%p-%m%c.profraw]
testArgs: [--nocapture]            # for gated jobs
# a gated run enables <package>/<feature> (the [package] name) and keeps --workspace, so that features
# resolve as in the job "test"; a same-named ungated test target of another crate runs too
jobs:
  - name: test                     # every test of the workspace
  - {name: emulator, gated: true, skip: "^differential$"}
  - {name: differential, gated: true, only: "^differential$"}
  - {name: provider-tests, run: [provider_tests/run.sh]}   # needs `sh`
```

`check secrets-selftest` reads `requireRules` (a regular expression over rule ids) and the lists `found` and `clean` of `{name, file, content}`. `content` is the whole file in base64 (standard encoding), so that the config holds no secret-shaped text; it is decoded before the file is written and scanned. A value that is empty or not base64 is a config error that names the entry and does not print the value. Each `found` entry needs a finding in its own file. With `requireRules`, the rules of the gitleaks config itself are required (not the built-in ones of `useDefault`), and `[extend]` with `path` or `url` is refused.

```yaml
requireRules: "^generic-"
found:
  - {name: example, file: a.txt, content: ZXhhbXBsZQo=}   # "example"; encode with base64
clean:
  - {name: placeholder, file: b.txt, content: aGFybWxlc3MK}
```

### Golden recorders

`golden drift` and `golden refresh` read the `golden manifest` config file plus:

```yaml
refFile: tools/golden/source.pin   # {ref} when --ref is not given
ignore: '^\{"source":'            # lines that are not compared
env: [GOWORK=off]
setup:                             # a failure ends the run; {work} starts empty
  - {run: [git, clone, -q, "{root}/../source", "{work}/src"]}
  - {run: [git, -C, "{work}/src", rev-parse, HEAD], capture: resolved}
commands:
  - name: rows                     # a failure leaves only its outputs unrecorded
    copy: [{from: tools/golden/rows, to: "{work}/rows"}]   # removed afterwards
    steps:                         # run, dir, env, stdin, stdout, capture
      - {run: [go, run, ., "{out}"], dir: "{work}/rows"}
    outputs:
      - {path: tests/golden/rows.jsonl}                  # from: "{out}/rows.jsonl"
      - {path: tests/golden/cache/, exclude: ["**README.md"]}   # a folder, both ways
      - {path: "tests/answers/*.txt", from: "{work}/src/answers", ignoreExtra: true}
```

`{root}`, `{work}` (temporary, removed after the run), `{out}` (a new one for each command), `{ref}` and captured names are replaced in steps, copies and `from`. Steps run without a shell, relative to the root unless `dir` says otherwise. A missing final newline is not a difference. Placed copies and `{work}` are removed also when the result cannot be written; a `refresh` that stops then says how many fixtures it had written.

### Golden copy

`golden copy` verifies `source` has a clean git status under `sourceSubdir`, confirms every listed file is a tracked regular blob at `HEAD`, reads and writes strictly inside symlink-confined roots (`os.Root`), aborts without writing if any source fails, and writes `SOURCE.json` with `files` in exact config order. `--source` may be a folder below the top of the checkout; `from` and `sourceSubdir` are relative to it. Every file is first written under a temporary name beside its destination; nothing is replaced unless every write succeeded. They are then renamed one by one, `SOURCE.json` last, so the renames as a whole are not one atomic step. A failed or cancelled write removes the temporary files and leaves the destination as it was. A rename that fails stops the run with a `FAIL` line before `SOURCE.json` is replaced; files renamed before it stay, the old `SOURCE.json` is kept, and the error says how many. Nothing is printed until the renames are over, so a closed stdout cannot stop them, and a cancellation that comes once they have started does not interrupt them. A copy whose report cannot be written still exits 1; stderr then says `files were replaced, but write report: ...`. A written file gets the mode git records for its source (`0755` or `0644`, the manifest `0644`); `--check` compares content only, and Windows keeps no executable bit. `targetDir` and `manifest` are relative to `--root`; each entry's `to` (defaulting to `from`) is relative to `targetDir`. No two destinations, the manifest included, may be the same path, differ only by case (Unicode simple case folding, as `strings.EqualFold`) or lie one inside the other; that is a usage error.

```yaml
repository: BlackbirdWorks/semaphore
sourceSubdir: openfeature/provider_tests
targetDir: provider_tests
manifest: provider_tests/SOURCE.json
rewritten: every occurrence of the test key is __SCENARIO_API_KEY__
replacements:
  - findBase64: YXV0aG9yaXplZF90b2tlbg==
    replace: __SCENARIO_API_KEY__
files:
  - from: bootstrap.yaml
  - from: ofrep-conformance/testdata/openapi.yaml
    to: ofrep-document/document.yaml
```

## Sharding Semantics

- **Round-robin assignment is 0-based**: item `i` (0-indexed) goes to shard `i % N`. Note that awk-based sharders using `NR % N` are 1-based, so items shift shards when switching.
- **Sort order before assignment**:
  - `shard packages --strategy round-robin`: sorted ascending by Go import path (`importPath`).
  - `shard packages --strategy loc`: sorted descending by Go LOC, tie-broken ascending by repo-relative path (`rel`), assigned greedily (LPT) to the shard with lowest total LOC, then each shard is sorted ascending by `importPath`.
  - `shard tests`: sorted ascending by function name (`Test*`).
- **`TestMain` is excluded**: `shard tests` parses the Go AST and matches only top-level `func Test*(t *testing.T)` functions (excluding `TestMain`), unlike `grep '^func Test'`.
- **Empty shards**: When no test is assigned to a shard, `shard tests` emits `pattern=^$` (never empty string `""`, because `go test -run ''` matches every test) and `count=0`. Callers can inspect `steps.shard.outputs.count != '0'` to skip running `go test`. An empty shard of `shard tests` or `shard packages` still exits 0 and writes a `::warning::` line on stderr. A caller of `shard packages` must check `count`: `go test` with an empty package list tests only the current folder.

## Composite Actions

- `BlackbirdWorks/toolkit` (root installer + runner with `args`, `args-json`, `args-lines`)
- `BlackbirdWorks/toolkit/actions/setup`
- `BlackbirdWorks/toolkit/actions/ci-ok`
- `BlackbirdWorks/toolkit/actions/coverage`
- `BlackbirdWorks/toolkit/actions/coverage-merge`
- `BlackbirdWorks/toolkit/actions/shard`
- `BlackbirdWorks/toolkit/actions/release-plan`
- `BlackbirdWorks/toolkit/actions/dependabot-safe`
- `BlackbirdWorks/toolkit/actions/fuzz-plan`
- `BlackbirdWorks/toolkit/actions/cache-cleanup`
- `BlackbirdWorks/toolkit/actions/setup-go-env`
- `BlackbirdWorks/toolkit/actions/retry`
- `BlackbirdWorks/toolkit/actions/docker-pull`
- `BlackbirdWorks/toolkit/actions/pr-comment`
- `BlackbirdWorks/toolkit/actions/tool-install`

## Common Usage Examples

### Rust PGO Build Note

`toolkit rust pgo instrument` and `toolkit rust pgo build` MUST run with the same `--builder` (`build` or `zigbuild`) on the same host architecture so build-script and proc-macro metadata hashes match.

### Rust PGO Training Workload

`train`, `profile`, `build`, `check`, `ship` and `measure` take `--workload FILE`. The `run` command starts the binary under test, sends the requests, stops it so that the profile is written, and fails on a wrong answer. `{binary}`, `{work}` (a new empty directory) and `{target_dir}` are replaced in the arguments. An unknown `{name}` in `run`, `prepare` or `env` is refused when the file is loaded. `rows` is a regular expression for the stdout lines (not stderr) that `measure` reports.

```yaml
env:
  PYTHONDONTWRITEBYTECODE: "1"
prepare:
  - [cargo, build, --release, --locked, -p, loadgen]
run: [python3, bench/train.py, "{work}", "{binary}", "{target_dir}/release/loadgen"]
rows: req/s
```

On cancellation the workload's process group gets an interrupt, then is killed after `--stop-timeout`. On Windows the command runs in a job object: a stop ends the whole tree at once (there is no interrupt).

`ship` optimises the native target (instrument, train, merge, build, adopt) and then the cross target from `--cross-raw-dir`. A target that fails keeps its plain binary and warns; the native binary is adopted only if `--native-target` is this machine, so that it has run here. Wrong flags (no plain binary at `--prebuilt/<triple>/<binary>`, an unreadable workload file) exit 2. The cross-built binary and its plain copy (`<binary>-plain`) go to `--unchecked/<triple>/` (both are removed first, so an earlier run's are never left; `--unchecked` must not be, hold, lie in or link into `--prebuilt`) for `check` on a machine of that architecture; adopt it with `adopt --require-outcome`.

toolkit does not die from SIGPIPE: a write to a closed stdout or stderr pipe returns an error, so a command is not stopped between two of its steps. A command that checks the write of its report exits 1 when it fails; a failed write that is not checked leaves the exit code of the work (before, both ended in 141). Commands that toolkit starts keep the default.

Every command toolkit starts has its own process group. On SIGINT, SIGTERM, SIGQUIT or SIGHUP (unless SIGHUP was ignored at the start, as under `nohup`) the group is interrupted; if it is still running after `--stop-timeout` (90s; `step soft`, `pgo` and their workloads take the flag) it is terminated and then killed. A second signal ends the wait. An uncatchable kill (SIGKILL) of toolkit leaves behind children that ignore the interrupt, or never get one. On Windows every command runs in a job object that ends with toolkit, so the whole tree stops; the stop is at once, with no interrupt or wait.

One exception: when stdin is a terminal, the command of `step soft` or `retry` stays in toolkit's group so that it can read the terminal. Keyboard signals then reach it directly, so SIGINT, SIGHUP and SIGQUIT are not sent to it again. toolkit cannot tell those from the same signal sent to it alone (`kill`): the command then gets only the terminate after `--stop-timeout`. Send SIGTERM, or a second signal, to stop at once. Any other stop signal reaches the command itself, not what it started.

Behaviour that differs from earlier releases:

- A single stop signal lets a command that ignores the interrupt run for up to `--stop-timeout`; before, it was killed at once.
- A cancelled command that exits 0 makes toolkit exit 1 (`context canceled`); before, the exit code was 137.
- Output held open by a background process is closed after `--stop-timeout` plus 2 seconds, also without a cancellation, and the command succeeds.
- `rust pgo adopt` exits 2 when `--prebuilt` is not a directory, or when `--require-outcome success` is given and there is no plain binary. Without `--require-outcome` a missing plain binary is a warning.
- `go pgo validate` now defaults to `--min-bytes 4096` and `--max-bytes 2097152` (pass `--min-bytes 0` / `--max-bytes 0` to disable bounds for small profiles).

### Split GoReleaser Build and Publish (Prebuilt Binaries)

In the build job (read-only token):

```bash
toolkit rust export-binaries --dist dist --name app --out prebuilt \
  --triple x86_64-unknown-linux-gnu --triple aarch64-unknown-linux-gnu
```

In the publish job (no compiler required):

```bash
# Option 1: explicit command
toolkit rust import-binary --from "$PREBUILT" --name app --target-dir target -- \
  zigbuild --target=x86_64-unknown-linux-gnu.2.36 --release

# Option 2: symlink toolkit as toolkit-import-binary and set it as GoReleaser's build `tool`
ln -s "$(command -v toolkit)" /usr/local/bin/toolkit-import-binary
TOOLKIT_PREBUILT="$PREBUILT" TOOLKIT_BINARY_NAME=app goreleaser release --clean
```

### GoReleaser Builds through cargo-auditable

GoReleaser's Rust builder runs `<tool> <command> --target=<triple> <flags...>`. `cargo auditable` needs its own name before the build subcommand, and `tool: cargo` with `command: auditable` puts `--target` in front of the subcommand, which cargo rejects. `tool` is one executable (no arguments), and `tool: toolkit` with `command: rust` fails the same way (`toolkit rust --target=... auditable`). Use a link to toolkit named `toolkit-cargo-auditable`:

```yaml
builds:
  - builder: rust
    tool: toolkit-cargo-auditable
    command: zigbuild   # or build
    flags: [--release, --locked, -p=app]
```

```bash
mkdir -p target/tools
ln -sfn "$(realpath "$(command -v toolkit)")" target/tools/toolkit-cargo-auditable
PATH="$PWD/target/tools:$PATH" goreleaser build --snapshot --clean
```

The link runs `toolkit rust auditable`, which executes `cargo auditable` followed by every argument as received:

| GoReleaser or caller passes | cargo receives |
|---|---|
| `zigbuild --target=<triple> --release` | `auditable zigbuild --target=<triple> --release` |
| `build --target <triple> -p name` | `auditable build --target <triple> -p name` |
| `build --release` | `auditable build --release` |
| `build --features x -- <args>` | `auditable build --features x -- <args>` |
| nothing, or a first argument that is empty or starts with `-` or `+` | not run; exit 2 |

The cargo run is `$CARGO` when set, else `cargo` from `PATH`; `cargo-auditable` must be installed. Standard input, output, error and the exit status are cargo's (128 plus the signal number for a killed cargo).

### Coverage Report (Go or LCOV)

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

### Release Planning (Fixed-Major Scheme)

```yaml
- uses: BlackbirdWorks/toolkit/actions/release-plan@main
  with:
    bump: ${{ inputs.bump }}
    dry-run: ${{ inputs.dry_run }}
    scheme: fixed-major
    fixed-major: "1"
    min-tag: v1.1.0
    reserve-range: v1.0.x
    allowed-bumps: "minor,major"
    version-file: VERSION
```

`version-file` (`--version-file`) fails the plan when the file does not hold the tag the run is about to create. A caller that pins the action by commit downloads the binary `VERSION` names, so before a release, merge a pull request that sets `VERSION` to the new tag (this repository's release workflow does the check). The message names the file, what it holds and what to change.
