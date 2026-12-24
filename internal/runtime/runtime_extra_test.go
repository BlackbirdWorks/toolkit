package runtime_test

import (
	"os"
	"path/filepath"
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

func TestCopyFile(t *testing.T) {
	t.Parallel()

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
		assert.NotZero(t, info.Mode()&0o111)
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
