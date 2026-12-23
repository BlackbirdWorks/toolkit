package shard_test

import (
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
		setup         func(t *testing.T) shard.TestsCmd
		wantErr       bool
		wantEmpty     bool
		wantStdoutAll []string
		wantStdoutNot []string
	}{
		{
			name: "discovers tagged tests skipping TestMain",
			setup: func(t *testing.T) shard.TestsCmd {
				t.Helper()
				return shard.TestsCmd{Paths: []string{"./..."}, Tags: "docker", Index: 0, Total: 2, Dir: setupModule(t)}
			},
			wantStdoutAll: []string{"TestApp"},
			wantStdoutNot: []string{"TestMain"},
		},
		{
			name: "skips tagged file when tag not enabled",
			setup: func(t *testing.T) shard.TestsCmd {
				t.Helper()
				return shard.TestsCmd{Paths: []string{"./pkg/c"}, Index: 0, Total: 1, Dir: setupModule(t)}
			},
			wantEmpty: true,
		},
		{
			name: "scans legacy plus-build tags and ignores invalid Test signatures",
			setup: func(t *testing.T) shard.TestsCmd {
				t.Helper()
				dir := setupModule(t)
				writeFile(t, dir, "pkg/bad/b.go", "package bad\n")
				writeFile(t, dir, "pkg/bad/bad_test.go", "package bad\nimport \"testing\"\nfunc TestNoArg() {}\nfunc TestTwoArgs(a, b *testing.T) {}\nfunc TestNotPtr(t testing.T) {}\nfunc TestNotT(x *int) {}\n")
				writeFile(t, dir, "pkg/legacy/l.go", "package legacy\n")
				writeFile(t, dir, "pkg/legacy/leg_test.go", "// +build docker\n\npackage legacy\nimport \"testing\"\nfunc TestLegacyE2E(t *testing.T) {}\n")
				return shard.TestsCmd{Paths: []string{"./..."}, Tags: "docker", Index: 0, Total: 1, Dir: dir}
			},
			wantStdoutAll: []string{"TestLegacyE2E"},
			wantStdoutNot: []string{"TestNoArg", "TestNotPtr", "TestNotT"},
		},
		{
			name: "check mode with exclude regex",
			setup: func(t *testing.T) shard.TestsCmd {
				t.Helper()
				return shard.TestsCmd{
					Paths:        []string{"./..."},
					Tags:         "docker",
					Total:        2,
					Check:        true,
					ExcludeRegex: "Store",
					Dir:          setupModule(t),
				}
			},
			wantStdoutAll: []string{"OK:"},
		},
		{
			name: "non-recursive package directory",
			setup: func(t *testing.T) shard.TestsCmd {
				t.Helper()
				return shard.TestsCmd{Paths: []string{"./cmd/app"}, Index: 0, Total: 1, Dir: setupModule(t)}
			},
			wantStdoutAll: []string{"TestApp"},
		},
		{
			name: "rejects zero total",
			setup: func(t *testing.T) shard.TestsCmd {
				t.Helper()
				return shard.TestsCmd{Paths: []string{"./..."}, Total: 0, Dir: setupModule(t)}
			},
			wantErr: true,
		},
		{
			name: "rejects out-of-range shard index",
			setup: func(t *testing.T) shard.TestsCmd {
				t.Helper()
				return shard.TestsCmd{Paths: []string{"./..."}, Total: 2, Index: 3, Dir: setupModule(t)}
			},
			wantErr: true,
		},
		{
			name: "rejects invalid exclude regex",
			setup: func(t *testing.T) shard.TestsCmd {
				t.Helper()
				return shard.TestsCmd{Paths: []string{"./..."}, Total: 1, ExcludeRegex: "[bad", Dir: setupModule(t)}
			},
			wantErr: true,
		},
		{
			name: "rejects missing test directory",
			setup: func(t *testing.T) shard.TestsCmd {
				t.Helper()
				return shard.TestsCmd{Paths: []string{"./nope"}, Total: 1, Dir: setupModule(t)}
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cmd := tc.setup(t)
			rt, stdout, _ := makeRT("")
			err := cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tc.wantEmpty {
				assert.Empty(t, strings.TrimSpace(stdout.String()))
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
