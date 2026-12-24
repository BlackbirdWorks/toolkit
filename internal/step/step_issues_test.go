package step_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/cli"
)

func TestMainStep(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		args     []string
		posix    bool
		wantCode int
		wantOut  string
		wantFile string
	}{
		{
			name:  "signalled command exits 128 plus signal",
			args:  []string{"step", "soft", "--", "bash", "-c", "kill -TERM $$"},
			posix: true, wantCode: 143, wantFile: "cause=exit 143: no output\n",
		},
		{
			name:  "signalled retry exits 128 plus signal",
			args:  []string{"retry", "--attempts", "1", "--", "bash", "-c", "kill -KILL $$"},
			posix: true, wantCode: 137,
		},
		{
			name:     "comma in a step value",
			args:     []string{"step", "report", "--step", "build=failure=exit 1: x, y, z"},
			wantOut:  "::warning title=PGO::build: exit 1: x, y, z\n",
			wantFile: "failed=build: exit 1: x, y, z\n",
		},
		{
			name:     "repeated step flags",
			args:     []string{"step", "report", "--step", "a=failure=one", "--step", "b=failure=two"},
			wantOut:  "::warning title=PGO::a: one\n::warning title=PGO::b: two\n",
			wantFile: "failed=a: one | b: two\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if tt.posix && runtime.GOOS == "windows" {
				t.Skip("POSIX signals")
			}
			output := filepath.Join(t.TempDir(), "output")
			env := func(key string) (string, bool) {
				if key == "GITHUB_OUTPUT" {
					return output, true
				}
				return "", false
			}
			var stdout, stderr bytes.Buffer

			code := cli.Main(context.Background(), tt.args, nil, &stdout, &stderr, env, cli.BuildInfo{})

			require.Equal(t, tt.wantCode, code, stderr.String())
			assert.Equal(t, tt.wantOut, stdout.String())
			if tt.wantFile != "" {
				got, err := os.ReadFile(output)
				require.NoError(t, err)
				assert.Equal(t, tt.wantFile, string(got))
			}
		})
	}
}
