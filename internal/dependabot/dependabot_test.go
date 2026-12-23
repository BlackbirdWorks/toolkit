package dependabot_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/dependabot"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestSafeCmd(t *testing.T) {
	t.Parallel()

	patch := `{"dependencyName":"a","updateType":"version-update:semver-patch"}`
	minor := `{"dependencyName":"b","updateType":"version-update:semver-minor"}`
	major := `{"dependencyName":"c","updateType":"version-update:semver-major"}`
	allowed := []string{"version-update:semver-patch", "version-update:semver-minor"}

	tests := []struct {
		name  string
		raw   string
		stdin string
		want  string
	}{
		{name: "patches and minors", raw: "[" + patch + "," + minor + "]", want: "true"},
		{name: "single patch", raw: "[" + patch + "]", want: "true"},
		{name: "major in group", raw: "[" + patch + "," + major + "," + minor + "]", want: "false"},
		{name: "single major", raw: "[" + major + "]", want: "false"},
		{name: "unknown type", raw: "[" + patch + `,{"dependencyName":"d","updateType":"something"}]`, want: "false"},
		{name: "missing type", raw: `[{"dependencyName":"d"}]`, want: "false"},
		{name: "empty list", raw: `[]`, want: "false"},
		{name: "not json", raw: `not json`, want: "false"},
		{name: "not a list", raw: `{"updateType":"version-update:semver-patch"}`, want: "false"},
		{name: "empty string", raw: ``, want: "false"},
		{name: "non object entry", raw: `["version-update:semver-patch"]`, want: "false"},
		{name: "reads from stdin", raw: "-", stdin: "[" + patch + "]", want: "true"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			outPath := filepath.Join(t.TempDir(), "out")
			var stdout bytes.Buffer
			rt := &runtime.Runtime{
				Ctx:    context.Background(),
				Stdin:  strings.NewReader(tc.stdin),
				Stdout: &stdout,
				Stderr: &bytes.Buffer{},
				LookupEnv: func(k string) (string, bool) {
					if k == "GITHUB_OUTPUT" {
						return outPath, true
					}
					return "", false
				},
			}
			cmd := dependabot.SafeCmd{DependenciesJSON: tc.raw, Allowed: allowed}
			require.NoError(t, cmd.Run(rt))
			assert.Equal(t, tc.want+"\n", stdout.String())

			data, err := os.ReadFile(outPath)
			require.NoError(t, err)
			assert.Equal(t, "safe="+tc.want+"\n", string(data))
		})
	}
}
