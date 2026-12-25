package golang_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/golang"
	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

func makeRT(outPath string) (*runtime.Runtime, *bytes.Buffer) {
	var stdout bytes.Buffer
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdin:  &bytes.Buffer{},
		Stdout: &stdout,
		Stderr: &bytes.Buffer{},
		LookupEnv: func(k string) (string, bool) {
			if k == "GITHUB_OUTPUT" {
				return outPath, outPath != ""
			}
			return "", false
		},
	}
	return rt, &stdout
}

func TestGoPGOAndWrappers(t *testing.T) {
	t.Parallel()

	t.Run("changed detects identical and differing profiles", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		a := filepath.Join(dir, "a.pgo")
		b := filepath.Join(dir, "b.pgo")
		c := filepath.Join(dir, "c.pgo")
		require.NoError(t, os.WriteFile(a, []byte("same"), 0o600))
		require.NoError(t, os.WriteFile(b, []byte("same"), 0o600))
		require.NoError(t, os.WriteFile(c, []byte("diff"), 0o600))

		out := filepath.Join(dir, "gh.out")
		rt, stdout := makeRT(out)
		require.NoError(t, (&golang.ChangedCmd{Committed: a, Candidate: b}).Run(rt))
		assert.Contains(t, stdout.String(), "changed=false")

		rt2, stdout2 := makeRT(out)
		require.NoError(t, (&golang.ChangedCmd{Committed: a, Candidate: c}).Run(rt2))
		assert.Contains(t, stdout2.String(), "changed=true")

		rt3, stdout3 := makeRT(out)
		require.NoError(t, (&golang.ChangedCmd{Committed: filepath.Join(dir, "missing.pgo"), Candidate: c}).Run(rt3))
		assert.Contains(t, stdout3.String(), "changed=true")
	})

	t.Run("validate checks profile non-empty and invokes go tool pprof", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		empty := filepath.Join(dir, "empty.pgo")
		prof := filepath.Join(dir, "ok.pgo")
		require.NoError(t, os.WriteFile(empty, nil, 0o600))
		require.NoError(t, os.WriteFile(prof, []byte("pprof"), 0o600))
		fakeGo := filepath.Join(dir, "fake-go")
		testhelpers.WriteExec(t, fakeGo, "#!/usr/bin/env bash\nexit 0\n")

		rt, stdout := makeRT("")
		require.Error(t, (&golang.ValidateCmd{Profile: empty, GoCmd: fakeGo}).Run(rt))
		require.NoError(t, (&golang.ValidateCmd{Profile: prof, GoCmd: fakeGo}).Run(rt))
		assert.Contains(t, stdout.String(), "valid Go PGO profile")
	})

	t.Run("go fuzz and coverage wrappers default to go", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/g\n\ngo 1.24\n"), 0o600))
		rt, stdout := makeRT("")
		fl := &golang.GoFuzzListCmd{}
		fl.Dir = dir
		fl.Format = "matrix"
		require.NoError(t, fl.Run(rt))
		assert.JSONEq(t, `{"include":[]}`, stdout.String())

		prof := filepath.Join(dir, "p.out")
		require.NoError(t, os.WriteFile(prof, []byte("mode: atomic\n"), 0o600))
		rt2, stdout2 := makeRT("")
		cm := &golang.GoCoverageMergeCmd{}
		cm.Profiles = []string{prof}
		require.NoError(t, cm.Run(rt2))
		assert.Contains(t, stdout2.String(), "mode: atomic")
	})
}
