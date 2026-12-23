package ciok_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/ciok"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func newRuntime(stdin, outPath, sumPath string) (*runtime.Runtime, *bytes.Buffer) {
	var stdout bytes.Buffer
	env := map[string]string{
		"GITHUB_OUTPUT":       outPath,
		"GITHUB_STEP_SUMMARY": sumPath,
	}
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdin:  strings.NewReader(stdin),
		Stdout: &stdout,
		Stderr: &bytes.Buffer{},
		LookupEnv: func(k string) (string, bool) {
			v, ok := env[k]
			return v, ok
		},
	}
	return rt, &stdout
}

func TestCiOkCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		stdin          string
		cmd            ciok.Cmd
		writeSummary   bool
		wantErr        bool
		wantExitCode   int
		wantStdout     string
		wantStdoutNot  string
		wantOutputAll  []string
		wantSummarySub string
	}{
		{
			name: "object strict mode success with summary",
			cmd: ciok.Cmd{
				Needs:   `{"test":{"result":"success"},"build":{"result":"success"}}`,
				Summary: true,
			},
			writeSummary:   true,
			wantStdout:     "build: success\ntest: success\n",
			wantOutputAll:  []string{"ok=true\n", "complete=true\n"},
			wantSummarySub: "| `build` | `success` | PASS |",
		},
		{
			name: "strict mode rejects skipped job",
			cmd: ciok.Cmd{
				Needs: `{"build":{"result":"success"},"docs":{"result":"skipped"}}`,
			},
			wantErr:      true,
			wantExitCode: 1,
			wantStdout:   "::error::",
		},
		{
			name: "allow skipped and exclude failing job",
			cmd: ciok.Cmd{
				Needs:        `{"build":{"result":"success"},"docs":{"result":"skipped"},"bench":{"result":"failure"}}`,
				AllowSkipped: true,
				Exclude:      []string{"bench"},
			},
			wantStdout:    "docs: skipped",
			wantStdoutNot: "bench:",
		},
		{
			name:  "array stdin with output-complete records failure without exiting non-zero",
			stdin: `["success","failure"]`,
			cmd: ciok.Cmd{
				Needs:          "-",
				OutputComplete: true,
			},
			wantStdout:    "::warning::",
			wantOutputAll: []string{"complete=false\n", "ok=false\n"},
		},
		{
			name:         "empty input fails closed",
			cmd:          ciok.Cmd{Needs: "  "},
			wantErr:      true,
			wantExitCode: 1,
			wantStdout:   "::error::",
		},
		{
			name:         "invalid json fails closed",
			cmd:          ciok.Cmd{Needs: "{bad"},
			wantErr:      true,
			wantExitCode: 1,
			wantStdout:   "::error::",
		},
		{
			name:         "non object or array fails closed",
			cmd:          ciok.Cmd{Needs: `"success"`},
			wantErr:      true,
			wantExitCode: 1,
			wantStdout:   "::error::",
		},
		{
			name:         "empty object fails closed",
			cmd:          ciok.Cmd{Needs: `{}`},
			wantErr:      true,
			wantExitCode: 1,
			wantStdout:   "::error::",
		},
		{
			name:         "all jobs excluded fails closed",
			cmd:          ciok.Cmd{Needs: `{"a":{"result":"success"}}`, Exclude: []string{"a"}},
			wantErr:      true,
			wantExitCode: 1,
			wantStdout:   "::error::",
		},
		{
			name:         "empty array fails closed",
			cmd:          ciok.Cmd{Needs: `[]`},
			wantErr:      true,
			wantExitCode: 1,
			wantStdout:   "::error::",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			outPath := filepath.Join(dir, "out")
			sumPath := ""
			if tc.writeSummary {
				sumPath = filepath.Join(dir, "sum.md")
			}

			rt, stdout := newRuntime(tc.stdin, outPath, sumPath)
			err := tc.cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				assert.Equal(t, tc.wantExitCode, runtime.ExitCodeOf(err))
				assert.Contains(t, stdout.String(), tc.wantStdout)
				return
			}
			require.NoError(t, err)
			if tc.wantStdout != "" {
				assert.Contains(t, stdout.String(), tc.wantStdout)
			}
			if tc.wantStdoutNot != "" {
				assert.NotContains(t, stdout.String(), tc.wantStdoutNot)
			}
			if len(tc.wantOutputAll) > 0 {
				outData, readErr := os.ReadFile(outPath)
				require.NoError(t, readErr)
				for _, want := range tc.wantOutputAll {
					assert.Contains(t, string(outData), want)
				}
			}
			if tc.wantSummarySub != "" {
				sumData, readErr := os.ReadFile(sumPath)
				require.NoError(t, readErr)
				assert.Contains(t, string(sumData), tc.wantSummarySub)
			}
		})
	}
}
