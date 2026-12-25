package check_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/check"
	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

func TestSBOMCmd(t *testing.T) {
	t.Parallel()

	// Ported from semaffore/.github/ci-scripts/test-release-scripts.sh
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
		return p
	}
	full := write("full.json", `{"spdxVersion":"SPDX-2.3","packages":[{"name":"archive"},{"name":"axum"},{"name":"serde"},{"name":"tokio"}]}`)
	one := write("one.json", `{"spdxVersion":"SPDX-2.3","packages":[{"name":"app.tar.gz"}]}`)
	noTokio := write("no-tokio.json", `{"spdxVersion":"SPDX-2.3","packages":[{"name":"axum"},{"name":"serde"}]}`)
	near := write("near.json", `{"spdxVersion":"SPDX-2.3","packages":[{"name":"axum"},{"name":"serde"},{"name":"tokio-util"}]}`)
	broken := write("broken.json", `not json`)

	tests := []struct {
		name       string
		files      []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{name: "lists all required crates", files: []string{full}, wantCode: 0, wantStdout: "4 packages, with axum serde tokio"},
		{name: "archive alone fails", files: []string{one}, wantCode: 1, wantStderr: "missing: axum serde tokio"},
		{name: "missing tokio fails", files: []string{noTokio}, wantCode: 1, wantStderr: "missing: tokio"},
		{name: "prefix match does not satisfy exact name", files: []string{near}, wantCode: 1, wantStderr: "missing: tokio"},
		{name: "one of two fails", files: []string{full, one}, wantCode: 1, wantStdout: "4 packages", wantStderr: "missing:"},
		{name: "invalid JSON fails", files: []string{broken}, wantCode: 1, wantStderr: "not a readable SPDX"},
		{name: "missing file fails", files: []string{filepath.Join(dir, "nope.json")}, wantCode: 1, wantStderr: "not a readable SPDX"},
		{name: "no input exits 2", files: nil, wantCode: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt, stdout, stderr := makeRT("")
			err := (&check.SBOMCmd{Files: tc.files, Require: []string{"axum,serde,tokio"}}).Run(rt)
			assert.Equal(t, tc.wantCode, runtime.ExitCodeOf(err))
			if tc.wantStdout != "" {
				assert.Contains(t, stdout.String(), tc.wantStdout)
			}
			if tc.wantStderr != "" {
				assert.Contains(t, stderr.String(), tc.wantStderr)
			}
		})
	}

	t.Run("image mode checks per-platform SPDX and fails when platform SBOM missing", func(t *testing.T) {
		t.Parallel()
		fakeDocker := filepath.Join(dir, "docker")
		script := `#!/usr/bin/env bash
cat <<'EOF'
{"linux/amd64":{"SPDX":{"spdxVersion":"SPDX-2.3","packages":[{"name":"axum"},{"name":"serde"},{"name":"tokio"}]}},"linux/arm64":{}}
EOF
`
		testhelpers.WriteExec(t, fakeDocker, script)
		rt, stdout, stderr := makeRT("")
		err := (&check.SBOMCmd{
			Image:     "ghcr.io/o/app@sha256:abc",
			Require:   []string{"axum", "serde", "tokio"},
			Platforms: []string{"linux/amd64", "linux/arm64"},
			Docker:    fakeDocker,
		}).Run(rt)
		require.Error(t, err)
		assert.Contains(t, stdout.String(), "linux/amd64")
		assert.Contains(t, stderr.String(), "has no SBOM for linux/arm64")
	})
}
