package shard_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/shard"
)

func TestTestsCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		setup         func(t *testing.T) (shard.TestsCmd, string)
		wantErr       bool
		wantPattern   string
		wantCount     string
		wantStdoutAll []string
		wantStderr    string
		wantStdoutNot []string
	}{
		{
			name: "discovers tagged tests skipping TestMain",
			setup: func(t *testing.T) (shard.TestsCmd, string) {
				t.Helper()
				return shard.TestsCmd{Paths: []string{"./..."}, Tags: "docker", Index: 0, Total: 2, Dir: setupModule(t)}, ""
			},
			wantStdoutAll: []string{"TestApp"},
			wantStdoutNot: []string{"TestMain"},
		},
		{
			name: "empty shard emits match-nothing pattern and zero count",
			setup: func(t *testing.T) (shard.TestsCmd, string) {
				t.Helper()
				dir := setupModule(t)
				return shard.TestsCmd{Paths: []string{"./pkg/c"}, Index: 0, Total: 1, Dir: dir}, filepath.Join(dir, "gh.out")
			},
			wantPattern: "^$",
			wantCount:   "0",
		},
		{
			name: "more shards than tests emits match-nothing pattern for empty shard",
			setup: func(t *testing.T) (shard.TestsCmd, string) {
				t.Helper()
				dir := setupModule(t)
				return shard.TestsCmd{Paths: []string{"./cmd/app"}, Index: 1, Total: 2, Dir: dir}, filepath.Join(dir, "gh.out")
			},
			wantStderr:  "::warning::shard 1 of 2 has no selected tests\n",
			wantPattern: "^$",
			wantCount:   "0",
		},
		{
			name: "more files than the read bound give the sequential answer",
			setup: func(t *testing.T) (shard.TestsCmd, string) {
				t.Helper()
				dir := t.TempDir()
				for i := range 40 {
					writeFile(t, dir, fmt.Sprintf("f%02d_test.go", i),
						fmt.Sprintf("package p\nimport \"testing\"\nfunc TestN%02d(t *testing.T) {}\n", i))
				}
				return shard.TestsCmd{Paths: []string{"."}, Index: 1, Total: 8, Dir: dir}, filepath.Join(dir, "gh.out")
			},
			wantPattern: "^(TestN01|TestN09|TestN17|TestN25|TestN33)$",
			wantCount:   "5",
		},
		{
			name: "scans legacy plus-build tags and ignores invalid Test signatures",
			setup: func(t *testing.T) (shard.TestsCmd, string) {
				t.Helper()
				dir := setupModule(t)
				writeFile(t, dir, "pkg/bad/b.go", "package bad\n")
				writeFile(t, dir, "pkg/bad/bad_test.go", "package bad\nimport \"testing\"\nfunc TestNoArg() {}\nfunc TestTwoArgs(a, b *testing.T) {}\nfunc TestNotPtr(t testing.T) {}\nfunc TestNotT(x *int) {}\n")
				writeFile(t, dir, "pkg/legacy/l.go", "package legacy\n")
				writeFile(t, dir, "pkg/legacy/leg_test.go", "// +build docker\n\npackage legacy\nimport \"testing\"\nfunc TestLegacyE2E(t *testing.T) {}\n")
				return shard.TestsCmd{Paths: []string{"./..."}, Tags: "docker", Index: 0, Total: 1, Dir: dir}, ""
			},
			wantStdoutAll: []string{"TestLegacyE2E"},
			wantStdoutNot: []string{"TestNoArg", "TestNotPtr", "TestNotT"},
		},
		{
			name: "check mode with exclude regex",
			setup: func(t *testing.T) (shard.TestsCmd, string) {
				t.Helper()
				return shard.TestsCmd{
					Paths:        []string{"./..."},
					Tags:         "docker",
					Total:        2,
					Check:        true,
					ExcludeRegex: "Store",
					Dir:          setupModule(t),
				}, ""
			},
			wantStdoutAll: []string{"OK:"},
		},
		{
			name: "non-recursive package directory",
			setup: func(t *testing.T) (shard.TestsCmd, string) {
				t.Helper()
				return shard.TestsCmd{Paths: []string{"./cmd/app"}, Index: 0, Total: 1, Dir: setupModule(t)}, ""
			},
			wantStdoutAll: []string{"TestApp"},
		},
		{
			name: "rejects zero total",
			setup: func(t *testing.T) (shard.TestsCmd, string) {
				t.Helper()
				return shard.TestsCmd{Paths: []string{"./..."}, Total: 0, Dir: setupModule(t)}, ""
			},
			wantErr: true,
		},
		{
			name: "rejects out-of-range shard index",
			setup: func(t *testing.T) (shard.TestsCmd, string) {
				t.Helper()
				return shard.TestsCmd{Paths: []string{"./..."}, Total: 2, Index: 3, Dir: setupModule(t)}, ""
			},
			wantErr: true,
		},
		{
			name: "rejects invalid exclude regex",
			setup: func(t *testing.T) (shard.TestsCmd, string) {
				t.Helper()
				return shard.TestsCmd{Paths: []string{"./..."}, Total: 1, ExcludeRegex: "[bad", Dir: setupModule(t)}, ""
			},
			wantErr: true,
		},
		{
			name: "rejects missing test directory",
			setup: func(t *testing.T) (shard.TestsCmd, string) {
				t.Helper()
				return shard.TestsCmd{Paths: []string{"./nope"}, Total: 1, Dir: setupModule(t)}, ""
			},
			wantErr: true,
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
			if tc.wantPattern != "" {
				assert.Equal(t, tc.wantPattern, strings.TrimSpace(stdout.String()))
				if outPath != "" {
					data, readErr := os.ReadFile(outPath)
					require.NoError(t, readErr)
					assert.Contains(t, string(data), "pattern="+tc.wantPattern+"\n")
					assert.Contains(t, string(data), "count="+tc.wantCount+"\n")
				}
			}
			for _, want := range tc.wantStdoutAll {
				assert.Contains(t, stdout.String(), want)
			}
			for _, notWant := range tc.wantStdoutNot {
				assert.NotContains(t, stdout.String(), notWant)
			}
		})
	}
}
