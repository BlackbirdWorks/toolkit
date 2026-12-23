package coverage_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/coverage"
)

func TestParseUnifiedDiff(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		diff string
		want map[string]map[int]struct{}
	}{
		{
			name: "handles additions single-line hunks zero-count hunks and deletions",
			diff: "+++ b/a.go\n@@ -1 +1 @@\n+x\n@@ -2,3 +5,0 @@\n+++ /dev/null\n@@ -1 +1 @@\n",
			want: map[string]map[int]struct{}{
				"a.go": {1: {}},
			},
		},
		{
			name: "empty diff",
			diff: "",
			want: map[string]map[int]struct{}{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, coverage.ParseUnifiedDiff([]byte(tc.diff)))
		})
	}
}

func TestCheckHeadCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		setup      func(t *testing.T, dir string)
		event      string
		wantErr    bool
		wantStdout string
	}{
		{
			name:       "non-PR event reports head-tested true",
			setup:      func(_ *testing.T, _ string) {},
			event:      "push",
			wantStdout: "head-tested=true",
		},
		{
			name: "pull_request merge commit reports head-tested false",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "a.txt", "base\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				runGit(t, dir, "checkout", "-q", "-b", "feat")
				writeFile(t, dir, "b.txt", "feat\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "feat")
				runGit(t, dir, "checkout", "-q", "main")
				writeFile(t, dir, "c.txt", "main\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "main")
				runGit(t, dir, "merge", "--no-ff", "-q", "-m", "merge feat", "feat")
			},
			event:      "pull_request",
			wantStdout: "head-tested=false",
		},
		{
			name:    "pull_request in non-git dir returns error",
			setup:   func(_ *testing.T, _ string) {},
			event:   "pull_request",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			tc.setup(t, dir)
			rt, stdout, _ := makeRT(filepath.Join(dir, "gh-out"), "")
			err := (&coverage.CheckHeadCmd{Event: tc.event, Dir: dir}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, stdout.String(), tc.wantStdout)
		})
	}
}
