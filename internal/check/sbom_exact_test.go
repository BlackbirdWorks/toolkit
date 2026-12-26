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

const (
	treeList = "app v1.0.0 (/src/app)\naxum v0.8.1\nserde v1.0.200\nserde v1.0.200 (*)\n\ntokio v1.40.0\n"
	spdxTwo  = `{"packages":[{"name":"app","versionInfo":"1.0.0"},{"name":"axum","versionInfo":"0.8.1"},` +
		`{"name":"serde","versionInfo":"1.0.200"},{"name":"tokio","versionInfo":"1.40.0"}]}`
	spdxExtra = `{"packages":[{"name":"app","versionInfo":"1.0.0"},{"name":"axum","versionInfo":"0.8.1"},` +
		`{"name":"serde","versionInfo":"1.0.200"},{"name":"tokio","versionInfo":"1.40.0"},` +
		`{"name":"hyper","versionInfo":"1.4.0"}]}`
	spdxOld = `{"packages":[{"name":"app","versionInfo":"1.0.0"},{"name":"axum","versionInfo":"0.8.1"},` +
		`{"name":"serde","versionInfo":"1.0.199"},{"name":"tokio","versionInfo":"1.40.0"}]}`
)

func TestSBOMExact(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		list       string
		sbom       string
		require    []string
		wantCode   int
		wantStdout string
		wantStderr []string
	}{
		{name: "same set", list: treeList, sbom: spdxTwo, wantStdout: "4 packages, exactly the listed crates"},
		{name: "with require", list: treeList, sbom: spdxTwo, require: []string{"axum"}, wantStdout: "exactly"},
		{
			name: "extra crate in the sbom", list: treeList, sbom: spdxExtra, wantCode: 1,
			wantStderr: []string{"only in the SBOM: hyper 1.4.0"},
		},
		{
			name: "crate missing from the sbom", list: treeList + "uuid v1.0.0\n", sbom: spdxTwo, wantCode: 1,
			wantStderr: []string{"only in the list: uuid 1.0.0"},
		},
		{
			name: "version differs, both sides print", list: treeList, sbom: spdxOld, wantCode: 1,
			wantStderr: []string{"only in the SBOM: serde 1.0.199", "only in the list: serde 1.0.200"},
		},
		{name: "empty list refused", list: "\n", sbom: spdxTwo, wantCode: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			list := filepath.Join(dir, "crates.txt")
			sbom := filepath.Join(dir, "sbom.json")
			require.NoError(t, os.WriteFile(list, []byte(tc.list), 0o600))
			require.NoError(t, os.WriteFile(sbom, []byte(tc.sbom), 0o600))
			rt, stdout, stderr := makeRT("")
			err := (&check.SBOMCmd{Files: []string{sbom}, Exact: list, Require: tc.require}).Run(rt)
			assert.Equal(t, tc.wantCode, runtime.ExitCodeOf(err))
			assert.Contains(t, stdout.String(), tc.wantStdout)
			for _, want := range tc.wantStderr {
				assert.Contains(t, stderr.String(), want)
			}
		})
	}
}

func TestSBOMExactUsage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cmd  check.SBOMCmd
	}{
		{name: "unreadable list", cmd: check.SBOMCmd{Files: []string{"a"}, Exact: "/nope/list"}},
		{name: "exact-image without image", cmd: check.SBOMCmd{
			Files: []string{"a"}, Require: []string{"x"}, ExactImg: []string{"linux/amd64=f"},
		}},
		{name: "exact-image without a file", cmd: check.SBOMCmd{Image: "i", ExactImg: []string{"linux/amd64"}}},
		{name: "exact-image for a platform not checked", cmd: check.SBOMCmd{
			Image: "i", Platforms: []string{"linux/amd64"}, ExactImg: []string{"linux/arm64=f"},
		}},
		{name: "nothing to check", cmd: check.SBOMCmd{Files: []string{"a"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt, _, _ := makeRT("")
			assert.Equal(t, runtime.ExitUsage, runtime.ExitCodeOf(tc.cmd.Run(rt)))
		})
	}
}

func TestSBOMExactImage(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	amd := filepath.Join(dir, "amd64.txt")
	arm := filepath.Join(dir, "arm64.txt")
	require.NoError(t, os.WriteFile(amd, []byte(treeList), 0o600))
	require.NoError(t, os.WriteFile(arm, []byte(treeList+"uuid v1.0.0\n"), 0o600))
	docker := filepath.Join(dir, "docker")
	testhelpers.WriteExec(t, docker, `#!/usr/bin/env bash
cat <<'EOF'
{"linux/amd64":{"SPDX":`+spdxTwo+`},"linux/arm64":{"SPDX":`+spdxTwo+`}}
EOF
`)
	rt, stdout, stderr := makeRT("")
	err := (&check.SBOMCmd{
		Image: "ghcr.io/o/app@sha256:abc", Docker: docker,
		Platforms: []string{"linux/amd64", "linux/arm64"},
		ExactImg:  []string{"linux/amd64=" + amd, "linux/arm64=" + arm},
	}).Run(rt)
	assert.Equal(t, 1, runtime.ExitCodeOf(err))
	assert.Contains(t, stdout.String(), "linux/amd64): 4 packages, exactly")
	assert.Contains(t, stderr.String(), "only in the list: uuid 1.0.0")
}
