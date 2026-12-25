package lint_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/lint"
	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

func TestChangedCmd_ExtraPaths(t *testing.T) {
	dir := t.TempDir()
	initCmd := exec.Command("git", "-C", dir, "init", "-q", "-b", "main")
	require.NoError(t, initCmd.Run())
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/l\n\ngo 1.24\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".hidden"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".hidden/h.go"), []byte("package hidden\n\nfunc H() {}\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "pkg/tagged"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "pkg/tagged/t.go"),
		[]byte("//go:build (e2e || integration) && !windows && go1.24\n\npackage tagged\n\nfunc T() {}\n"),
		0o600,
	))

	logFile := filepath.Join(dir, "calls.log")
	fakeLint := filepath.Join(dir, "fake-lint")
	testhelpers.WriteExec(t, fakeLint, "#!/usr/bin/env bash\necho \"$*\" >> "+logFile+"\nexit 0\n")

	cacheDir := filepath.Join(dir, "gocache")
	require.NoError(t, os.MkdirAll(cacheDir, 0o755))

	var stdout, stderr bytes.Buffer
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdin:  &bytes.Buffer{},
		Stdout: &stdout,
		Stderr: &stderr,
		LookupEnv: func(k string) (string, bool) {
			if k == "GOFLAGS" {
				return "-p=2", true
			}
			return "", false
		},
	}

	err := (&lint.ChangedCmd{
		Dir:              dir,
		Files:            []string{".hidden/h.go", "pkg/tagged/t.go"},
		IncludeDotDirs:   true,
		GolangciLint:     fakeLint,
		Timeout:          "1m",
		BatchSize:        15,
		LockRetries:      1,
		TrimCache:        "both",
		TrimCacheDir:     cacheDir,
		TrimCacheIfLow:   false,
		TrimCacheMinutes: 60,
	}).Run(rt)
	require.NoError(t, err)
	calls, rErr := os.ReadFile(logFile)
	require.NoError(t, rErr)
	text := string(calls)
	assert.Contains(t, text, "--build-tags e2e,integration")
	assert.Contains(t, text, "./.hidden")

	// Failing linter propagates error while still running cache trim hook cleanly.
	failLint := filepath.Join(dir, "fail-lint")
	testhelpers.WriteExec(t, failLint, "#!/usr/bin/env bash\nexit 1\n")
	err = (&lint.ChangedCmd{
		Dir:              dir,
		Files:            []string{"pkg/tagged/t.go"},
		GolangciLint:     failLint,
		Timeout:          "1m",
		BatchSize:        15,
		LockRetries:      1,
		TrimCache:        "after",
		TrimCacheDir:     filepath.Join(dir, "missing-cache"),
		TrimCacheMinutes: 60,
	}).Run(rt)
	require.Error(t, err)

	// List mode with path-prefix exclusion and --only filter.
	onlyFile := filepath.Join(dir, "only.txt")
	require.NoError(t, os.WriteFile(onlyFile, []byte("./pkg/tagged\n"), 0o600))
	var listOut bytes.Buffer
	rtList := &runtime.Runtime{
		Ctx:       context.Background(),
		Stdin:     &bytes.Buffer{},
		Stdout:    &listOut,
		Stderr:    &bytes.Buffer{},
		LookupEnv: func(string) (string, bool) { return "", false },
	}
	require.NoError(t, (&lint.ChangedCmd{
		Dir:          dir,
		Files:        []string{"pkg/tagged/t.go", ".hidden/h.go"},
		List:         true,
		Only:         onlyFile,
		ExcludeDirs:  []string{"vendor"},
		Timeout:      "1m",
		BatchSize:    15,
		LockRetries:  1,
		FullTrigger:  []string{"go.mod"},
		TrimCache:    "before",
		TrimCacheDir: filepath.Join(dir, "missing-cache"),
	}).Run(rtList))
	assert.Contains(t, listOut.String(), "./pkg/tagged")

	// Path-prefix exclusion skips pkg/tagged cleanly.
	var skipOut bytes.Buffer
	rtSkip := &runtime.Runtime{
		Ctx:       context.Background(),
		Stdin:     &bytes.Buffer{},
		Stdout:    &skipOut,
		Stderr:    &bytes.Buffer{},
		LookupEnv: func(string) (string, bool) { return "", false },
	}
	require.NoError(t, (&lint.ChangedCmd{
		Dir:         dir,
		Files:       []string{"pkg/tagged/t.go"},
		List:        true,
		ExcludeDirs: []string{"pkg/tagged"},
		Timeout:     "1m",
		BatchSize:   15,
		LockRetries: 1,
	}).Run(rtSkip))
	assert.Empty(t, skipOut.String())
}
