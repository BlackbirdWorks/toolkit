package check_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/check"
)

func TestActionPinsCmd(t *testing.T) {
	t.Parallel()

	sha64 := strings.Repeat("a", 64)
	sha40 := strings.Repeat("b", 40)

	tests := []struct {
		name       string
		yaml       string
		repos      []string
		length     int
		wantErr    bool
		wantStderr []string
	}{
		{
			name:   "accepts 64-hex pin in block and flow YAML and ignores comments",
			yaml:   "# uses: BlackbirdWorks/toolkit@v0.1.0\nsteps:\n  - uses: BlackbirdWorks/toolkit@" + sha64 + " # v0.2.0\n  - { uses: 'blackbirdworks/toolkit/actions/ci-ok@" + sha64 + "' }\n  - uses: ./local\n  - uses: $/actions/setup\n",
			repos:  []string{"BlackbirdWorks/toolkit"},
			length: 64,
		},
		{
			name:    "flags tag and wrong SHA length in block and flow YAML",
			yaml:    "steps:\n  - uses: BlackbirdWorks/toolkit/actions/ci-ok@v0.1.1\n  - { uses: BlackbirdWorks/toolkit@" + sha40 + " }\n  - uses: actions/checkout@v7\n",
			repos:   []string{"BlackbirdWorks/toolkit"},
			length:  64,
			wantErr: true,
			wantStderr: []string{
				"line 2: BlackbirdWorks/toolkit/actions/ci-ok@v0.1.1 is not pinned to a 64-hex commit",
				"line 3: BlackbirdWorks/toolkit@" + sha40 + " is not pinned to a 64-hex commit",
			},
		},
		{
			name:       "default repo filter checks all non-local uses for 40-hex pins",
			yaml:       "steps:\n  - uses: actions/checkout@" + sha40 + "\n  - uses: foo/bar@main\n",
			length:     40,
			wantErr:    true,
			wantStderr: []string{"line 3: foo/bar@main is not pinned to a 40-hex commit"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			wfDir := filepath.Join(dir, ".github/workflows")
			require.NoError(t, os.MkdirAll(wfDir, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(wfDir, "ci.yaml"), []byte(tc.yaml), 0o600))

			rt, _, stderr := makeRT("")
			err := (&check.ActionPinsCmd{Paths: []string{wfDir}, Repos: tc.repos, Length: tc.length}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			for _, want := range tc.wantStderr {
				assert.Contains(t, stderr.String(), want)
			}
		})
	}
}
