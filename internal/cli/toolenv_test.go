package cli_test

import (
	"encoding/base64"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

// TestMainBinary runs the built binary so each row owns its environment.
func TestMainBinary(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the fake gh")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "toolkit")
	out, err := exec.Command("go", "build", "-o", bin, "github.com/blackbirdworks/toolkit/cmd/toolkit").CombinedOutput()
	require.NoError(t, err, "%s", out)
	testhelpers.WriteExec(t, filepath.Join(dir, "gh"), "#!/bin/sh\necho 'gh version 2.0.0'\n")

	decoded, err := base64.StdEncoding.DecodeString("bm90LWEtcmVhbC1zZWNyZXQtdmFsdWU=")
	require.NoError(t, err)
	secret := string(decoded)

	verify := []string{
		"release", "verify-files", "--repo", "o/r", "--release-id", "1", "--identity", "i",
		"--issuer", "s", "--source-digest", "a", "--min-gh-version", "9.0.0",
	}

	tests := []struct {
		name string
		env  string
		want string
	}{
		{name: "GH ignored", env: "GH=" + secret, want: "older than 9.0.0"},
		{name: "COSIGN ignored", env: "COSIGN=" + secret, want: "older than 9.0.0"},
		{name: "TOOLKIT_GH missing name", env: "TOOLKIT_GH=" + secret, want: "not found"},
		{name: "TOOLKIT_GH missing path", env: "TOOLKIT_GH=/nonexistent/" + secret, want: "no such file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(bin, verify...)
			cmd.Env = []string{"PATH=" + dir, tt.env}
			got, err := cmd.CombinedOutput()
			require.Error(t, err)
			assert.Contains(t, string(got), tt.want)
			assert.NotContains(t, strings.ToLower(string(got)), secret)
		})
	}
}
