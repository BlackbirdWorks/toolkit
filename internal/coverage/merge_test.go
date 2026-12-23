package coverage_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/coverage"
)

func TestExpandProfiles(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		setup   func(t *testing.T, dir string) []string
		wantLen int
		wantErr bool
	}{
		{
			name: "expands directory skipping report and deep subdirs",
			setup: func(t *testing.T, dir string) []string {
				t.Helper()
				writeFile(t, dir, "cov/p1.out", "mode: atomic\n")
				writeFile(t, dir, "cov/report/skip.out", "mode: atomic\n")
				writeFile(t, dir, "cov/coverage-report/skip.out", "mode: atomic\n")
				writeFile(t, dir, "cov/sub/deep/skip.out", "mode: atomic\n")
				p2 := writeFile(t, dir, "extra.out", "mode: atomic\n")
				return []string{filepath.Join(dir, "cov"), p2}
			},
			wantLen: 2,
		},
		{
			name: "expands glob pattern",
			setup: func(t *testing.T, dir string) []string {
				t.Helper()
				writeFile(t, dir, "glob/a.out", "mode: atomic\n")
				writeFile(t, dir, "glob/b.out", "mode: atomic\n")
				return []string{filepath.Join(dir, "glob", "*.out")}
			},
			wantLen: 2,
		},
		{
			name:    "nil inputs returns error",
			setup:   func(_ *testing.T, _ string) []string { return nil },
			wantErr: true,
		},
		{
			name:    "missing file returns error",
			setup:   func(_ *testing.T, dir string) []string { return []string{filepath.Join(dir, "nope.out")} },
			wantErr: true,
		},
		{
			name: "empty directory returns error",
			setup: func(t *testing.T, dir string) []string {
				t.Helper()
				emptyDir := filepath.Join(dir, "empty")
				require.NoError(t, os.MkdirAll(emptyDir, 0o755))
				return []string{emptyDir}
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			inputs := tc.setup(t, t.TempDir())
			got, err := coverage.ExpandProfiles(inputs)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Len(t, got, tc.wantLen)
		})
	}
}

func TestMergeCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		setup        func(t *testing.T, dir string) coverage.MergeCmd
		toFile       bool
		wantErr      bool
		wantContains []string
	}{
		{
			name: "merges mixed modes summing counts to output file",
			setup: func(t *testing.T, dir string) coverage.MergeCmd {
				t.Helper()
				p1 := writeFile(t, dir, "p1.out", "mode: set\n"+rootMod+"/a/a.go:3.10,7.2 4 0\n")
				p2 := writeFile(t, dir, "p2.out", "mode: atomic\n"+rootMod+"/a/a.go:3.10,7.2 4 3\n")
				p3 := writeFile(t, dir, "p3.out", "mode: count\n"+rootMod+"/a/a.go:3.10,7.2 4 5\n")
				return coverage.MergeCmd{
					Profiles: []string{p1, p2, p3},
					Output:   filepath.Join(dir, "merged.out"),
				}
			},
			toFile:       true,
			wantContains: []string{"mode: atomic\n", rootMod + "/a/a.go:3.10,7.2 4 8\n"},
		},
		{
			name: "merges to stdout preserving non-empty mode and differing block numstmt across files",
			setup: func(t *testing.T, dir string) coverage.MergeCmd {
				t.Helper()
				pEmpty := writeFile(t, dir, "empty.out", "mode: atomic\n")
				p1 := writeFile(t, dir, "p1.out", "mode: atomic\n"+rootMod+"/a/a.go:3.10,3.15 1 1\n")
				p2 := writeFile(t, dir, "p2.out", "mode: atomic\n"+rootMod+"/a/a.go:3.10,3.15 2 1\n")
				return coverage.MergeCmd{Profiles: []string{pEmpty, p1, p2}}
			},
			wantContains: []string{
				"mode: atomic\n",
				rootMod + "/a/a.go:3.10,3.15 1 1\n",
				rootMod + "/a/a.go:3.10,3.15 2 1\n",
			},
		},
		{
			name: "strict mode rejects mixed modes",
			setup: func(t *testing.T, dir string) coverage.MergeCmd {
				t.Helper()
				p1 := writeFile(t, dir, "p1.out", "mode: set\n"+rootMod+"/a/a.go:3.10,7.2 4 0\n")
				p2 := writeFile(t, dir, "p2.out", "mode: atomic\n"+rootMod+"/a/a.go:3.10,7.2 4 3\n")
				return coverage.MergeCmd{Profiles: []string{p1, p2}, StrictMode: true}
			},
			wantErr: true,
		},
		{
			name: "strict mode rejects mismatched empty profile header",
			setup: func(t *testing.T, dir string) coverage.MergeCmd {
				t.Helper()
				p1 := writeFile(t, dir, "p1.out", "mode: atomic\n"+rootMod+"/a/a.go:3.10,7.2 4 1\n")
				p2 := writeFile(t, dir, "p2.out", "mode: set\n")
				return coverage.MergeCmd{Profiles: []string{p1, p2}, StrictMode: true}
			},
			wantErr: true,
		},
		{
			name: "rejects profile without mode header",
			setup: func(t *testing.T, dir string) coverage.MergeCmd {
				t.Helper()
				p := writeFile(t, dir, "nomode.out", "\n")
				return coverage.MergeCmd{Profiles: []string{p}}
			},
			wantErr: true,
		},
		{
			name: "rejects malformed profile line",
			setup: func(t *testing.T, dir string) coverage.MergeCmd {
				t.Helper()
				p := writeFile(t, dir, "bad.out", "mode: atomic\ngarbage\n")
				return coverage.MergeCmd{Profiles: []string{p}}
			},
			wantErr: true,
		},
		{
			name: "rejects unwritable output path",
			setup: func(t *testing.T, dir string) coverage.MergeCmd {
				t.Helper()
				p := writeFile(t, dir, "p.out", "mode: atomic\n"+rootMod+"/a/a.go:3.10,7.2 4 1\n")
				fileAsDir := writeFile(t, dir, "blocker", "x")
				return coverage.MergeCmd{Profiles: []string{p}, Output: filepath.Join(fileAsDir, "out")}
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cmd := tc.setup(t, t.TempDir())
			rt, stdout, _ := makeRT("", "")
			err := cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			out := stdout.String()
			if tc.toFile {
				data, readErr := os.ReadFile(cmd.Output)
				require.NoError(t, readErr)
				out = string(data)
			}
			for _, want := range tc.wantContains {
				assert.Contains(t, out, want)
			}
		})
	}
}
