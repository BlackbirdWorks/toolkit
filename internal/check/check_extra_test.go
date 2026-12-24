package check_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/check"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func makeCheckRT(stdin string) (*runtime.Runtime, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	rt := &runtime.Runtime{
		Ctx:       context.Background(),
		Stdin:     bytes.NewBufferString(stdin),
		Stdout:    &stdout,
		Stderr:    &stderr,
		LookupEnv: func(string) (string, bool) { return "", false },
	}
	return rt, &stdout, &stderr
}

func TestSarifNormalize_ExtraPaths(t *testing.T) {
	t.Parallel()

	in := `{"runs":[{"results":[{"ruleId":"GO-1","stacks":[{"a":1},{"a":1}]}]}]}`

	t.Run("reads stdin and writes stdout", func(t *testing.T) {
		t.Parallel()
		rt, stdout, _ := makeCheckRT(in)
		require.NoError(t, (&check.SarifNormalizeCmd{Input: "-", DefaultURI: "go.mod", DefaultLine: 1}).Run(rt))
		assert.Contains(t, stdout.String(), `"uri": "go.mod"`)
	})

	t.Run("writes to output file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		inPath := filepath.Join(dir, "in.sarif")
		outPath := filepath.Join(dir, "sub", "out.sarif")
		require.NoError(t, os.WriteFile(inPath, []byte(in), 0o600))
		rt, _, _ := makeCheckRT("")
		require.NoError(t, (&check.SarifNormalizeCmd{Input: inPath, Output: outPath}).Run(rt))
		data, err := os.ReadFile(outPath)
		require.NoError(t, err)
		assert.Contains(t, string(data), `"go.mod"`)
	})

	t.Run("error cases", func(t *testing.T) {
		t.Parallel()
		rt, _, _ := makeCheckRT("")
		require.ErrorContains(t, (&check.SarifNormalizeCmd{}).Run(rt), "missing SARIF")
		require.ErrorContains(t, (&check.SarifNormalizeCmd{Input: filepath.Join(t.TempDir(), "nope.sarif")}).Run(rt), "read SARIF")
		rt2, _, _ := makeCheckRT("{bad")
		require.ErrorContains(t, (&check.SarifNormalizeCmd{Input: "-"}).Run(rt2), "parse SARIF JSON")
	})
}

func TestActionPinsAndSBOM_ExtraPaths(t *testing.T) {
	t.Run("action-pins validation and YAML errors", func(t *testing.T) {
		dir := t.TempDir()
		badYAML := filepath.Join(dir, "bad.yml")
		require.NoError(t, os.WriteFile(badYAML, []byte("steps: [unterminated"), 0o600))
		rt, _, _ := makeCheckRT("")
		require.ErrorContains(t, (&check.ActionPinsCmd{Length: 32}).Run(rt), "--length must be 40 or 64")
		require.ErrorContains(t, (&check.ActionPinsCmd{Paths: []string{filepath.Join(dir, "missing")}, Length: 40}).Run(rt), "stat ")
		require.ErrorContains(t, (&check.ActionPinsCmd{Paths: []string{badYAML}, Length: 40}).Run(rt), "parse ")
	})

	t.Run("sbom missing inputs, unreadable file, and docker errors", func(t *testing.T) {
		dir := t.TempDir()
		rt, _, stderr := makeCheckRT("")
		require.ErrorContains(t, (&check.SBOMCmd{Require: []string{"tokio"}}).Run(rt), "specify at least one")
		require.ErrorContains(t, (&check.SBOMCmd{Files: []string{"a.json"}, Require: []string{" , "}}).Run(rt), "--require must list")
		require.Error(t, (&check.SBOMCmd{Files: []string{filepath.Join(dir, "missing.json")}, Require: []string{"tokio"}}).Run(rt))
		assert.Contains(t, stderr.String(), "not a readable SPDX")

		failDocker := filepath.Join(dir, "fail-docker")
		badJSONDocker := filepath.Join(dir, "bad-docker")
		missingPlatDocker := filepath.Join(dir, "miss-docker")
		require.NoError(t, os.WriteFile(failDocker, []byte("#!/usr/bin/env bash\nexit 1\n"), 0o755))
		require.NoError(t, os.WriteFile(badJSONDocker, []byte("#!/usr/bin/env bash\necho '{bad'\n"), 0o755))
		require.NoError(t, os.WriteFile(missingPlatDocker, []byte("#!/usr/bin/env bash\necho '{}'\n"), 0o755))

		rt2, _, stderr2 := makeCheckRT("")
		require.Error(t, (&check.SBOMCmd{Image: "ghcr.io/o/a:1", Require: []string{"tokio"}, Docker: failDocker}).Run(rt2))
		assert.Contains(t, stderr2.String(), "could not inspect SBOM")

		rt3, _, stderr3 := makeCheckRT("")
		require.Error(t, (&check.SBOMCmd{Image: "ghcr.io/o/a:1", Require: []string{"tokio"}, Docker: badJSONDocker}).Run(rt3))
		assert.Contains(t, stderr3.String(), "invalid SBOM JSON")

		rt4, _, stderr4 := makeCheckRT("")
		require.Error(t, (&check.SBOMCmd{Image: "ghcr.io/o/a:1", Require: []string{"tokio"}, Docker: missingPlatDocker}).Run(rt4))
		assert.Contains(t, stderr4.String(), "has no SBOM for linux/amd64")
	})
}
