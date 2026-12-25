package coverage_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/coverage"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestMergeOutput(t *testing.T) {
	t.Parallel()

	const (
		goProfile = "mode: set\na/a.go:1.1,2.2 1 1\n"
		lcov      = "SF:a.rs\nDA:1,1\nend_of_record\n"
	)
	tests := []struct {
		name    string
		profile string
		// output is below the temporary directory, which holds the file "file" and the directory "dir"
		output  string
		want    string
		wantErr string
	}{
		{name: "go to stdout", profile: goProfile, want: "a/a.go:1.1,2.2 1 1"},
		{name: "lcov to stdout", profile: lcov, want: "SF:a.rs"},
		{name: "go below a file", profile: goProfile, output: "file/out", wantErr: "create output directory"},
		{name: "lcov below a file", profile: lcov, output: "file/out", wantErr: "create output directory"},
		{name: "go onto a directory", profile: goProfile, output: "dir", wantErr: "is a directory"},
		{name: "lcov onto a directory", profile: lcov, output: "dir", wantErr: "is a directory"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			in := filepath.Join(dir, "in")
			require.NoError(t, os.WriteFile(in, []byte(tc.profile), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), nil, 0o644))
			require.NoError(t, os.Mkdir(filepath.Join(dir, "dir"), 0o755))
			output := ""
			if tc.output != "" {
				output = filepath.Join(dir, tc.output)
			}
			var stdout bytes.Buffer
			err := (&coverage.MergeCmd{Profiles: []string{in}, Output: output, Format: "auto"}).Run(
				&runtime.Runtime{Ctx: context.Background(), Stdout: &stdout})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, stdout.String(), tc.want)
		})
	}
}
