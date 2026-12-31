package shard_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/shard"
)

func TestPackagesCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		setup         func(t *testing.T) (shard.PackagesCmd, string)
		wantErr       bool
		wantStdoutAll []string
		wantStderr    string
		wantOutputAll []string
		wantOutputNot []string
	}{
		{
			name: "loc strategy with golangci tags and coverpkgs output",
			setup: func(t *testing.T) (shard.PackagesCmd, string) {
				t.Helper()
				dir := setupModule(t)
				cfg := writeFile(t, dir, ".golangci.yml", "run:\n  build-tags:\n    - docker\n")
				return shard.PackagesCmd{
					Strategy:        "loc",
					Index:           0,
					Total:           2,
					Patterns:        []string{"./..."},
					GolangciConfig:  cfg,
					Format:          "rel",
					Separator:       "newline",
					EmitCoverpkgs:   true,
					CoverpkgExclude: `/cmd/`,
					Dir:             dir,
				}, filepath.Join(dir, "out")
			},
			wantStdoutAll: []string{"./pkg/a"},
			wantOutputAll: []string{"coverpkgs="},
			wantOutputNot: []string{"example.com/demo/cmd/app"},
		},
		{
			name: "loc strategy check passes",
			setup: func(t *testing.T) (shard.PackagesCmd, string) {
				t.Helper()
				return shard.PackagesCmd{
					Strategy: "loc",
					Total:    2,
					Check:    true,
					Patterns: []string{"./..."},
					Dir:      setupModule(t),
				}, ""
			},
			wantStdoutAll: []string{"OK: 5 packages across 2 shards"},
		},
		{
			name: "round-robin check prints the real line count",
			setup: func(t *testing.T) (shard.PackagesCmd, string) {
				t.Helper()
				return shard.PackagesCmd{
					Strategy: "round-robin",
					Total:    1,
					Check:    true,
					Patterns: []string{"./..."},
					Dir:      setupModule(t),
				}, ""
			},
			wantStdoutAll: []string{"shard 0: 5 packages, 64 LOC\n"},
		},
		{
			name: "round-robin strategy comma separator",
			setup: func(t *testing.T) (shard.PackagesCmd, string) {
				t.Helper()
				return shard.PackagesCmd{
					Strategy:  "round-robin",
					Index:     0,
					Total:     2,
					Patterns:  []string{"./..."},
					Format:    "import",
					Separator: "comma",
					Dir:       setupModule(t),
				}, ""
			},
			wantStdoutAll: []string{","},
		},
		{
			name: "round-robin strategy space separator",
			setup: func(t *testing.T) (shard.PackagesCmd, string) {
				t.Helper()
				return shard.PackagesCmd{
					Strategy:  "round-robin",
					Index:     0,
					Total:     2,
					Patterns:  []string{"./..."},
					Format:    "import",
					Separator: "space",
					Dir:       setupModule(t),
				}, ""
			},
			wantStdoutAll: []string{" "},
		},
		{
			name: "rel format emits dot for root package",
			setup: func(t *testing.T) (shard.PackagesCmd, string) {
				t.Helper()
				dir := setupModule(t)
				writeFile(t, dir, "root.go", "package demo\nfunc Root() {}\n")
				return shard.PackagesCmd{
					Strategy: "loc",
					Index:    0,
					Total:    1,
					Format:   "rel",
					Patterns: []string{"./..."},
					Dir:      dir,
				}, ""
			},
			wantStdoutAll: []string{".\n"},
		},
		{
			name: "more shards than packages warns about the empty shard",
			setup: func(t *testing.T) (shard.PackagesCmd, string) {
				t.Helper()
				dir := setupModule(t)
				return shard.PackagesCmd{Total: 9, Index: 8, Dir: dir, Patterns: []string{"./..."}},
					filepath.Join(dir, "gh.out")
			},
			wantStderr:    "::warning::shard 8 of 9 has no packages",
			wantOutputAll: []string{"count=0"},
		},
		{
			name: "rejects zero total",
			setup: func(t *testing.T) (shard.PackagesCmd, string) {
				t.Helper()
				return shard.PackagesCmd{Total: 0, Dir: setupModule(t)}, ""
			},
			wantErr: true,
		},
		{
			name: "rejects out-of-range shard index",
			setup: func(t *testing.T) (shard.PackagesCmd, string) {
				t.Helper()
				return shard.PackagesCmd{Total: 2, Index: 5, Dir: setupModule(t)}, ""
			},
			wantErr: true,
		},
		{
			name: "rejects invalid coverpkg-exclude regex",
			setup: func(t *testing.T) (shard.PackagesCmd, string) {
				t.Helper()
				return shard.PackagesCmd{
					Strategy:        "round-robin",
					Index:           0,
					Total:           1,
					Patterns:        []string{"./..."},
					EmitCoverpkgs:   true,
					CoverpkgExclude: "[bad",
					Dir:             setupModule(t),
				}, ""
			},
			wantErr: true,
		},
		{
			name: "rejects invalid golangci config yaml",
			setup: func(t *testing.T) (shard.PackagesCmd, string) {
				t.Helper()
				dir := setupModule(t)
				badCfg := writeFile(t, dir, "bad.yml", "run: [unclosed\n")
				return shard.PackagesCmd{Total: 1, GolangciConfig: badCfg, Dir: dir}, ""
			},
			wantErr: true,
		},
		{
			name: "rejects missing golangci config file",
			setup: func(t *testing.T) (shard.PackagesCmd, string) {
				t.Helper()
				dir := setupModule(t)
				return shard.PackagesCmd{Total: 1, GolangciConfig: filepath.Join(dir, "missing.yml"), Dir: dir}, ""
			},
			wantErr: true,
		},
		{
			name: "rejects non-module directory",
			setup: func(t *testing.T) (shard.PackagesCmd, string) {
				t.Helper()
				return shard.PackagesCmd{Total: 1, Dir: t.TempDir()}, ""
			},
			wantErr: true,
		},
		{
			name: "single package loc strategy counts file without trailing newline",
			setup: func(t *testing.T) (shard.PackagesCmd, string) {
				t.Helper()
				dir := t.TempDir()
				writeFile(t, dir, "go.mod", "module example.com/single\n\ngo 1.24\n")
				writeFile(t, dir, "a.go", "package single\nfunc A() {}")
				writeFile(t, dir, "empty.go", "")
				return shard.PackagesCmd{Strategy: "loc", Total: 1, Index: 0, Dir: dir, Check: true}, ""
			},
			// a.go is one newline-ended line and one unterminated line; empty.go has none.
			wantStdoutAll: []string{"shard 0: 1 packages, 2 LOC\n"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cmd, outPath := tc.setup(t)
			rt, stdout, stderr := makeRT(outPath)
			err := cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, stderr.String(), tc.wantStderr)
			for _, want := range tc.wantStdoutAll {
				assert.Contains(t, stdout.String(), want)
			}
			if outPath != "" {
				data, readErr := os.ReadFile(outPath)
				require.NoError(t, readErr)
				for _, want := range tc.wantOutputAll {
					assert.Contains(t, string(data), want)
				}
				for _, notWant := range tc.wantOutputNot {
					assert.NotContains(t, string(data), notWant)
				}
			}
		})
	}
}
