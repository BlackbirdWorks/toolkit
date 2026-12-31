//go:build unix

package bench_test

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestTrainReapsWrapperChildOnLoadgenFailure(t *testing.T) {
	t.Parallel()
	baseBin := buildFakeToolBin(t)
	s3Port := newFakeHealthServer(t)
	ft := newFakeTools(t, baseBin, fakeConfig{
		S3Port:      s3Port,
		LoadgenFail: true,
	})
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer apiSrv.Close()
	apiAddr := strings.TrimPrefix(apiSrv.URL, "http://")
	_, _, err := net.SplitHostPort(apiAddr)
	require.NoError(t, err)

	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	wrapper := filepath.Join(dir, "wrapper-relay")
	script := fmt.Sprintf("#!/bin/sh\n(sleep 600) &\necho $! > %q\nwait\n", pidFile)
	require.NoError(t, os.WriteFile(wrapper, []byte(script), 0o700))

	code, _, stderr := runCLI(t, "bench", "train",
		"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
		"--api-addr", apiAddr, "--health-interval", "0s", "--ready-timeout", "5s",
		dir, wrapper, ft.loadgen)
	require.Equal(t, runtime.ExitFailure, code, stderr)

	rawPID, err := os.ReadFile(pidFile)
	require.NoError(t, err)
	var pid int
	_, err = fmt.Sscanf(strings.TrimSpace(string(rawPID)), "%d", &pid)
	require.NoError(t, err)
	assert.Eventually(t, func() bool {
		return syscall.Kill(pid, 0) != nil
	}, 5*time.Second, 5*time.Millisecond, "wrapper child %d should be reaped", pid)
}
