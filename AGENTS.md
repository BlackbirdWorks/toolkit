# AGENTS.md

Guidelines for contributors and coding agents working in `BlackbirdWorks/toolkit`.

## Documentation

- `README.md` is a concise user guide for human readers covering installation, command groups, composite actions, and common examples.
- `ARCHITECTURE.md` holds deep technical documentation: full CLI reference, legacy CI script mappings, sharding semantics, process-group/signal behavior, Rust PGO directory invariants, split GoReleaser publishing, and checksum pinning details. Put deep internals and agent/maintainer reference material in `ARCHITECTURE.md` rather than expanding `README.md`.

## Conventions

- Keep language-specific commands isolated under `internal/rust` and `internal/golang` so each package can be tested independently.
- Run `go vet ./...`, `go test -race -shuffle=on -count=1 ./...`, and coverage checks (`go run ./cmd/toolkit coverage report coverage.out --min-line 90`) before opening a PR.
- Respect `TOOLKIT_GH`, `TOOLKIT_COSIGN`, and `TOOLKIT_DOCKER` (never plain `GH`, `COSIGN`, or `DOCKER`).
- Pin every GitHub Action in workflows by full commit SHA and use least-privilege `permissions`.
- Keep PRs and commits in Conventional Commits format; `ci-ok` is the required check on `main`.
