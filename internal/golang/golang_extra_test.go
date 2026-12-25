package golang_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/golang"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

func TestGoWrappers_ExtraPaths(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/a\n\ngo 1.24\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "foo.go"), []byte("package a\n\nfunc F() {}\n"), 0o600))
	prof := filepath.Join(dir, "cov.out")
	require.NoError(t, os.WriteFile(prof, []byte("mode: atomic\nexample.com/a/foo.go:3.12,3.14 1 1\n"), 0o600))
	rt, stdout := makeRT("")
	rc := &golang.GoCoverageReportCmd{}
	rc.Profiles = []string{prof}
	rc.Root = dir
	require.NoError(t, rc.Run(rt))
	assert.Contains(t, stdout.String(), "100.00%")

	fr := &golang.GoFuzzRunCmd{}
	fr.Dir = dir
	fr.Target = "FuzzMissing"
	require.Error(t, fr.Run(rt))

	require.Error(t, (&golang.ChangedCmd{
		Committed: filepath.Join(dir, "a.pgo"),
		Candidate: filepath.Join(dir, "missing.pgo"),
	}).Run(rt))

	failGo := filepath.Join(dir, "fail-go")
	testhelpers.WriteExec(t, failGo, "#!/usr/bin/env bash\nexit 1\n")
	require.Error(t, (&golang.ValidateCmd{
		Profile: filepath.Join(dir, "missing.pgo"),
		GoCmd:   failGo,
	}).Run(rt))
	require.Error(t, (&golang.ValidateCmd{
		Profile: prof,
		GoCmd:   failGo,
	}).Run(rt))
}
