package runtime_test

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestRuntimePathFile(t *testing.T) {
	t.Parallel()

	rt := &runtime.Runtime{
		LookupEnv: func(k string) (string, bool) {
			if k == "GITHUB_PATH" {
				return "/tmp/github.path", true
			}
			return "", false
		},
	}
	assert.Equal(t, "/tmp/github.path", rt.PathFile())
}

func TestCopyFileKeepsSibling(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	require.NoError(t, os.WriteFile(src, []byte("new"), 0o600))
	require.NoError(t, os.WriteFile(dst+".tmp", []byte("unrelated"), 0o600))

	require.NoError(t, runtime.CopyFile(src, dst, 0o644))

	for name, want := range map[string]string{dst: "new", dst + ".tmp": "unrelated"} {
		got, err := os.ReadFile(name)
		require.NoError(t, err)
		assert.Equal(t, want, string(got))
	}
	left, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, left, 3)
}

func TestCopyFile(t *testing.T) {
	t.Parallel()

	t.Run("a failed copy leaves no temporary file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		src, taken := filepath.Join(dir, "src"), filepath.Join(dir, "taken")
		require.NoError(t, os.WriteFile(src, []byte("x"), 0o600))
		require.NoError(t, os.MkdirAll(filepath.Join(taken, "child"), 0o750))

		require.Error(t, runtime.CopyFile(src, taken, 0o644))
		require.Error(t, runtime.CopyFile(dir, filepath.Join(dir, "from-dir"), 0o644))
		require.Error(t, runtime.CopyFile(src, filepath.Join(dir, strings.Repeat("x", 300)), 0o644))

		left, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Len(t, left, 2)
	})

	t.Run("copies file atomically with requested mode", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		src := filepath.Join(dir, "src")
		dst := filepath.Join(dir, "sub", "dst")
		require.NoError(t, os.WriteFile(src, []byte("hello"), 0o600))
		require.NoError(t, runtime.CopyFile(src, dst, 0o755))

		data, err := os.ReadFile(dst)
		require.NoError(t, err)
		assert.Equal(t, "hello", string(data))
		info, err := os.Stat(dst)
		require.NoError(t, err)
		if goruntime.GOOS != "windows" {
			assert.NotZero(t, info.Mode()&0o111)
		}
	})

	t.Run("errors on missing source and blocked destination dir", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		blocker := filepath.Join(dir, "file")
		require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))
		require.Error(t, runtime.CopyFile(filepath.Join(dir, "missing"), filepath.Join(dir, "dst"), 0o644))
		require.Error(t, runtime.CopyFile(blocker, filepath.Join(blocker, "dst"), 0o644))
		require.Error(t, runtime.CopyFile(dir, filepath.Join(dir, "out"), 0o644))
	})
}
