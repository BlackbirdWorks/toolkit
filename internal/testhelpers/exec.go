// Package testhelpers holds helpers shared by the tests.
package testhelpers

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// WriteExec writes an executable file, creating its directory, and returns its path.
//
// It holds syscall.ForkLock while the file is open for writing, so that no parallel test can fork a
// child that inherits the descriptor. Executing the file would otherwise fail with "text file busy".
func WriteExec(t testing.TB, path, content string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	syscall.ForkLock.RLock()
	err := os.WriteFile(path, []byte(content), 0o755)
	syscall.ForkLock.RUnlock()
	require.NoError(t, err)
	return path
}
