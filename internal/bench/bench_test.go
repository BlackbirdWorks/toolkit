package bench_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/cli"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

var fakeToolBin string

func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "bench-faketool-*")
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fakeToolBin = filepath.Join(tmp, "faketool")
	cmd := exec.Command("go", "build", "-o", fakeToolBin, "./testdata/faketool")
	if out, bErr := cmd.CombinedOutput(); bErr != nil {
		_, _ = fmt.Fprintf(os.Stderr, "build faketool: %v\n%s\n", bErr, out)
		_ = os.RemoveAll(tmp)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(tmp)
	os.Exit(code)
}

func fakeTool(t *testing.T, dir, name string) string {
	t.Helper()
	dst := filepath.Join(dir, name)
	require.NoError(t, os.Symlink(fakeToolBin, dst))
	return dst
}

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := cli.Main(
		context.Background(),
		args,
		nil,
		&stdout,
		&stderr,
		os.LookupEnv,
		cli.BuildInfo{Version: "test"},
	)
	return code, stdout.String(), stderr.String()
}

func freePort(t *testing.T) int {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	return port
}

func newFakeHealthServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_gopherstack/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	_, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	require.NoError(t, err)
	return port
}

func copyFixtureDir(t *testing.T, src, dst string) {
	t.Helper()
	entries, err := os.ReadDir(src)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dst, 0o755))
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(src, entry.Name()))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dst, entry.Name()), data, 0o600))
	}
}

func TestCompareGen(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	code, stdout, stderr := runCLI(t, "bench", "compare", "gen", runDir)
	require.Equal(t, runtime.ExitOK, code, stderr)
	assert.Equal(t, fmt.Sprintf("generated 100 sets in %s\n", runDir), stdout)

	keysData, err := os.ReadFile(filepath.Join(runDir, "keys.txt"))
	require.NoError(t, err)
	keys := strings.Fields(string(keysData))
	assert.Len(t, keys, 100)
	unique := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		unique[k] = struct{}{}
	}
	assert.Len(t, unique, 100)

	cred, err := os.ReadFile(filepath.Join(runDir, "cred"))
	require.NoError(t, err)
	assert.Len(t, cred, 32)

	for _, name := range []string{"body-plain.jsonl", "body-segment.jsonl"} {
		data, rErr := os.ReadFile(filepath.Join(runDir, name))
		require.NoError(t, rErr)
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		assert.Len(t, lines, 2000)
	}
	bulk, err := os.ReadFile(filepath.Join(runDir, "body-bulk.json"))
	require.NoError(t, err)
	assert.Equal(t, `{"context":{"targetingKey":"m-0007","tier":"vip"}}`, string(bulk))

	state, err := os.ReadFile(filepath.Join(runDir, "state.json"))
	require.NoError(t, err)
	assert.Equal(t, "{}", strings.TrimSpace(string(state)))

	flag0, err := os.ReadFile(filepath.Join(runDir, "data/flags/f000.yaml"))
	require.NoError(t, err)
	assert.Contains(t, string(flag0), `targetingKey in segment("seg-000")`)
	assert.Contains(t, string(flag0), `tier eq "vip"`)
	assert.Contains(t, string(flag0), `percentage: {enabled: 50, disabled: 50}`)
}

func TestCompareReport(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
	}{
		{name: "clean"},
		{name: "diffs_and_missing"},
		{name: "edge_values"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := filepath.Join("testdata", "report", tc.name)
			runDir := t.TempDir()
			copyFixtureDir(t, src, runDir)
			want, err := os.ReadFile(filepath.Join(src, "want.md"))
			require.NoError(t, err)

			code, stdout, stderr := runCLI(t, "bench", "compare", "report", runDir)
			require.Equal(t, runtime.ExitOK, code, stderr)
			assert.Equal(t, string(want), stdout)

			gotFile, err := os.ReadFile(filepath.Join(runDir, "result.md"))
			require.NoError(t, err)
			assert.Equal(t, string(want), string(gotFile))
		})
	}
}

func TestCompareReportErrors(t *testing.T) {
	t.Run("missing go.json", func(t *testing.T) {
		t.Parallel()
		runDir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "compare", "report", runDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "go.json")
	})
	t.Run("missing rust.json", func(t *testing.T) {
		t.Parallel()
		runDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.json"), []byte(`{}`), 0o600))
		code, _, stderr := runCLI(t, "bench", "compare", "report", runDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "rust.json")
	})
	t.Run("invalid equality json", func(t *testing.T) {
		t.Parallel()
		runDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.json"), []byte(`{}`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "rust.json"), []byte(`{}`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.equality.json"), []byte(`{}`), 0o600))
		code, _, stderr := runCLI(t, "bench", "compare", "report", runDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "expected JSON array")
	})
	t.Run("invalid cluster ports", func(t *testing.T) {
		t.Parallel()
		binDir := t.TempDir()
		docker := fakeTool(t, binDir, "fake-docker")
		aws := fakeTool(t, binDir, "fake-aws")
		runDir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "proving", "cluster",
			"--docker", docker, "--aws", aws, "--cluster-ports", "notaport",
			runDir, "a", "b")
		assert.Equal(t, runtime.ExitUsage, code)
		assert.Contains(t, stderr, "cluster")
	})
	t.Run("missing state for up down relay", func(t *testing.T) {
		t.Parallel()
		runDir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "compare", "up", runDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "state.json")
		code, _, stderr = runCLI(t, "bench", "compare", "down", runDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "state.json")
		code, _, stderr = runCLI(t, "bench", "compare", "relay", runDir, "go", "missing-bin")
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "state.json")
	})
	t.Run("invalid json in state and equality files", func(t *testing.T) {
		t.Parallel()
		runDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "state.json"), []byte("{bad"), 0o600))
		code, _, stderr := runCLI(t, "bench", "compare", "up", runDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "parse state.json")

		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.json"), []byte(`[]`), 0o600))
		code, _, stderr = runCLI(t, "bench", "compare", "report", runDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "expected JSON object")

		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.json"), []byte(`{}`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "rust.json"), []byte(`{}`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.equality.json"), []byte(`[1]`), 0o600))
		code, _, stderr = runCLI(t, "bench", "compare", "report", runDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "expected array of objects")

		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.equality.json"), []byte(`{bad`), 0o600))
		code, _, stderr = runCLI(t, "bench", "compare", "report", runDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "go.equality.json")

		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.equality.json"), []byte(`[]`), 0o600))
		code, _, stderr = runCLI(t, "bench", "compare", "report", runDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "rust.equality.json")
	})

	t.Run("compare up missing seed.valkey and cred", func(t *testing.T) {
		binDir := t.TempDir()
		docker := fakeTool(t, binDir, "fake-docker")
		aws := fakeTool(t, binDir, "fake-aws")
		s3Port := newFakeHealthServer(t)
		t.Setenv("FAKE_S3_PORT", s3Port)

		rDir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "compare", "gen", rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		require.NoError(t, os.Remove(filepath.Join(rDir, "seed.valkey")))
		code, _, stderr = runCLI(t, "bench", "compare", "up",
			"--docker", docker, "--aws", aws, "--poll-interval", "0s", rDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "seed.valkey")

		require.NoError(t, os.Remove(filepath.Join(rDir, "cred")))
		code, _, stderr = runCLI(t, "bench", "compare", "up",
			"--docker", docker, "--aws", aws, "--poll-interval", "0s", rDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "cred")
	})

	t.Run("compare relay fails during writeEquality on closed api", func(t *testing.T) {
		binDir := t.TempDir()
		docker := fakeTool(t, binDir, "fake-docker")
		aws := fakeTool(t, binDir, "fake-aws")
		loadgen := fakeTool(t, binDir, "fake-loadgen")
		relayBin := filepath.Join(binDir, "relay-bin")
		require.NoError(t, os.WriteFile(relayBin, []byte("binary"), 0o755))
		s3Port := newFakeHealthServer(t)
		t.Setenv("FAKE_S3_PORT", s3Port)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/readyz" {
				w.WriteHeader(http.StatusOK)
				return
			}
			hj, ok := w.(http.Hijacker)
			if ok {
				if conn, _, hErr := hj.Hijack(); hErr == nil {
					_ = conn.Close()
				}
			}
		}))
		defer srv.Close()
		apiAddr := strings.TrimPrefix(srv.URL, "http://")

		rDir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "compare", "gen", "--api-addr", apiAddr, rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		code, _, stderr = runCLI(t, "bench", "compare", "up",
			"--docker", docker, "--aws", aws, "--poll-interval", "0s", rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		code, _, stderr = runCLI(t, "bench", "compare", "relay",
			"--docker", docker, "--aws", aws, "--loadgen", loadgen,
			"--api-addr", apiAddr, "--proc-root", t.TempDir(),
			"--poll-interval", "0s", rDir, "rust", relayBin)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "EOF")
	})
	t.Run("compare gen fails when run path is a file", func(t *testing.T) {
		t.Parallel()
		filePath := filepath.Join(t.TempDir(), "not-a-dir")
		require.NoError(t, os.WriteFile(filePath, []byte("x"), 0o600))
		code, _, stderr := runCLI(t, "bench", "compare", "gen", filePath)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "data/sets")
	})
	t.Run("compare relay missing binary", func(t *testing.T) {
		t.Parallel()
		runDir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "compare", "gen", runDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		code, _, stderr = runCLI(t, "bench", "compare", "relay", runDir, "rust", filepath.Join(runDir, "no-such-bin"))
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "stat binary")
	})
}

func TestBenchFailureModes(t *testing.T) {
	binDir := t.TempDir()
	docker := fakeTool(t, binDir, "fake-docker")
	aws := fakeTool(t, binDir, "fake-aws")
	loadgen := fakeTool(t, binDir, "fake-loadgen")
	relay := fakeTool(t, binDir, "fake-relay")
	s3Port := newFakeHealthServer(t)
	t.Setenv("FAKE_S3_PORT", s3Port)

	tests := []struct {
		name    string
		env     map[string]string
		args    func(runDir, apiAddr, procRoot string) []string
		wantErr string
	}{
		{
			name:    "up docker port fails",
			env:     map[string]string{"FAKE_DOCKER_FAIL_PORT": "1"},
			wantErr: "docker port s3",
			args: func(r, _, _ string) []string {
				return []string{"bench", "compare", "up", "--docker", docker, "--aws", aws, "--poll-interval", "0s", r}
			},
		},
		{
			name:    "up docker port bad format",
			env:     map[string]string{"FAKE_DOCKER_FAIL_PORT": "bad"},
			wantErr: "unexpected docker port",
			args: func(r, _, _ string) []string {
				return []string{"bench", "compare", "up", "--docker", docker, "--aws", aws, "--poll-interval", "0s", r}
			},
		},
		{
			name:    "up aws fails",
			env:     map[string]string{"FAKE_AWS_FAIL": "1"},
			wantErr: "aws s3 mb",
			args: func(r, _, _ string) []string {
				return []string{"bench", "compare", "up", "--docker", docker, "--aws", aws, "--poll-interval", "0s", r}
			},
		},
		{
			name:    "up valkey exec fails",
			env:     map[string]string{"FAKE_DOCKER_FAIL_EXEC": "1"},
			wantErr: "seed valkey",
			args: func(r, _, _ string) []string {
				return []string{"bench", "compare", "up", "--docker", docker, "--aws", aws, "--poll-interval", "0s", r}
			},
		},
		{
			name:    "cluster not ready",
			env:     map[string]string{"FAKE_CLUSTER_NOT_READY": "1"},
			wantErr: "cluster not ready",
			args: func(r, a, _ string) []string {
				ports := fmt.Sprintf("%d,%d,%d", freePort(t), freePort(t), freePort(t))
				return []string{
					"bench", "proving", "cluster", "--docker", docker, "--aws", aws,
					"--api-addr", a, "--cluster-ports", ports, "--poll-interval", "0s", r, relay, relay,
				}
			},
		},
		{
			name:    "proving request loadgen fail",
			env:     map[string]string{"FAKE_LOADGEN_FAIL": "1"},
			wantErr: "loadgen",
			args: func(r, a, p string) []string {
				return []string{
					"bench", "proving", "request", "--docker", docker, "--aws", aws,
					"--loadgen", loadgen, "--api-addr", a, "--proc-root", p,
					"--cases", "single_plain", "--rounds", "1", "--poll-interval", "5ms", r, relay, relay,
				}
			},
		},
		{
			name:    "proving request loadgen bad json",
			env:     map[string]string{"FAKE_LOADGEN_BAD_JSON": "1"},
			wantErr: "parse loadgen",
			args: func(r, a, p string) []string {
				return []string{
					"bench", "proving", "request", "--docker", docker, "--aws", aws,
					"--loadgen", loadgen, "--api-addr", a, "--proc-root", p,
					"--cases", "single_plain", "--rounds", "1", "--poll-interval", "5ms", r, relay, relay,
				}
			},
		},
		{
			name:    "train loadgen fail",
			env:     map[string]string{"FAKE_LOADGEN_FAIL": "1"},
			wantErr: "loadgen failed",
			args: func(r, a, _ string) []string {
				return []string{
					"bench", "train", "--docker", docker, "--aws", aws,
					"--api-addr", a, "--poll-interval", "5ms", r, relay, loadgen,
				}
			},
		},
		{
			name:    "train loadgen bad json",
			env:     map[string]string{"FAKE_LOADGEN_BAD_JSON": "1"},
			wantErr: "parse loadgen",
			args: func(r, a, _ string) []string {
				return []string{
					"bench", "train", "--docker", docker, "--aws", aws,
					"--api-addr", a, "--poll-interval", "5ms", r, relay, loadgen,
				}
			},
		},
		{
			name:    "compare relay loadgen fail",
			env:     map[string]string{"FAKE_LOADGEN_FAIL": "1"},
			wantErr: "loadgen",
			args: func(r, a, p string) []string {
				return []string{
					"bench", "compare", "relay", "--docker", docker, "--aws", aws,
					"--loadgen", loadgen, "--api-addr", a, "--proc-root", p,
					"--poll-interval", "0s", "--sample-interval", "1ms",
					"--idle-wait", "0s", "--s3-poll", "0s",
					"--warm-seconds", "0", "--run-seconds", "0", r, "rust", relay,
				}
			},
		},
		{
			name:    "up aws sync fails",
			env:     map[string]string{"FAKE_AWS_FAIL_SYNC": "1"},
			wantErr: "aws s3 sync",
			args: func(r, _, _ string) []string {
				return []string{"bench", "compare", "up", "--docker", docker, "--aws", aws, "--poll-interval", "0s", r}
			},
		},
		{
			name:    "up valkey scard fails",
			env:     map[string]string{"FAKE_DOCKER_FAIL_SCARD": "1"},
			wantErr: "valkey SCARD",
			args: func(r, _, _ string) []string {
				return []string{"bench", "compare", "up", "--docker", docker, "--aws", aws, "--poll-interval", "0s", r}
			},
		},
		{
			name:    "compare relay docker run fails",
			env:     map[string]string{"FAKE_DOCKER_FAIL_RELAY": "1"},
			wantErr: "start rust container",
			args: func(r, a, p string) []string {
				return []string{
					"bench", "compare", "relay", "--docker", docker, "--aws", aws,
					"--loadgen", loadgen, "--api-addr", a, "--proc-root", p,
					"--poll-interval", "0s", r, "rust", relay,
				}
			},
		},
		{
			name:    "train missing relay binary",
			wantErr: "start relay",
			args: func(r, a, _ string) []string {
				return []string{
					"bench", "train", "--docker", docker, "--aws", aws,
					"--api-addr", a, "--poll-interval", "5ms", r, filepath.Join(r, "nope-bin"), loadgen,
				}
			},
		},
		{
			name:    "proving request missing relay binary",
			wantErr: "start relay",
			args: func(r, a, p string) []string {
				return []string{
					"bench", "proving", "request", "--docker", docker, "--aws", aws,
					"--loadgen", loadgen, "--api-addr", a, "--proc-root", p,
					"--cases", "single_plain", "--rounds", "1", "--poll-interval", "5ms",
					r, filepath.Join(r, "nope-bin"), relay,
				}
			},
		},
		{
			name:    "compare relay loadgen bad json",
			env:     map[string]string{"FAKE_LOADGEN_BAD_JSON": "1"},
			wantErr: "parse loadgen",
			args: func(r, a, p string) []string {
				return []string{
					"bench", "compare", "relay", "--docker", docker, "--aws", aws,
					"--loadgen", loadgen, "--api-addr", a, "--proc-root", p,
					"--poll-interval", "0s", "--sample-interval", "1ms",
					"--idle-wait", "0s", "--s3-poll", "0s",
					"--warm-seconds", "0", "--run-seconds", "0", r, "rust", relay,
				}
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"flags":[]}`))
	}))
	defer srv.Close()
	srvAddr := strings.TrimPrefix(srv.URL, "http://")

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			runDir := t.TempDir()
			procRoot := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(procRoot, "loadavg"), []byte("0.1 0.1 0.1 1/1 1\n"), 0o600))
			apiAddr := srvAddr
			if strings.HasPrefix(tc.name, "train ") || strings.HasPrefix(tc.name, "proving ") {
				apiAddr = fmt.Sprintf("127.0.0.1:%d", freePort(t))
				meta, err := json.Marshal(map[string]any{"addr": apiAddr, "proc_root": procRoot})
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(runDir, "fake-relay.json"), meta, 0o600))
			} else {
				code, _, stderr := runCLI(t, "bench", "compare", "gen", "--api-addr", apiAddr, runDir)
				require.Equal(t, runtime.ExitOK, code, stderr)
			}
			if strings.HasPrefix(tc.name, "compare relay") {
				code, _, stderr := runCLI(
					t, "bench", "compare", "up",
					"--docker", docker, "--aws", aws, "--poll-interval", "0s", runDir,
				)
				require.Equal(t, runtime.ExitOK, code, stderr)
			}
			code, _, stderr := runCLI(t, tc.args(runDir, apiAddr, procRoot)...)
			assert.Equal(t, runtime.ExitFailure, code, stderr)
			assert.Contains(t, stderr, tc.wantErr)
		})
	}
}

func TestCompareUpAndDown(t *testing.T) {
	s3Port := newFakeHealthServer(t)
	t.Setenv("FAKE_S3_PORT", s3Port)

	binDir := t.TempDir()
	docker := fakeTool(t, binDir, "fake-docker")
	aws := fakeTool(t, binDir, "fake-aws")
	runDir := t.TempDir()

	code, _, stderr := runCLI(t, "bench", "compare", "gen", runDir)
	require.Equal(t, runtime.ExitOK, code, stderr)

	code, stdout, stderr := runCLI(t, "bench", "compare", "up",
		"--docker", docker, "--aws", aws, "--poll-interval", "0s", runDir)
	require.Equal(t, runtime.ExitOK, code, stderr)
	assert.Equal(t, fmt.Sprintf("up: s3 http://127.0.0.1:%s valkey scard 1000\n", s3Port), stdout)

	code, _, stderr = runCLI(t, "bench", "compare", "down", "--docker", docker, runDir)
	require.Equal(t, runtime.ExitOK, code, stderr)

	stateBytes, err := os.ReadFile(filepath.Join(runDir, "state.json"))
	require.NoError(t, err)
	assert.NotContains(t, string(stateBytes), "cid-test-123")
}

func TestCompareUpDockerFailure(t *testing.T) {
	t.Setenv("FAKE_DOCKER_FAIL_RUN", "1")
	binDir := t.TempDir()
	docker := fakeTool(t, binDir, "fake-docker")
	aws := fakeTool(t, binDir, "fake-aws")
	runDir := t.TempDir()
	code, _, stderr := runCLI(t, "bench", "compare", "gen", runDir)
	require.Equal(t, runtime.ExitOK, code, stderr)
	code, _, stderr = runCLI(t, "bench", "compare", "up",
		"--docker", docker, "--aws", aws, "--poll-interval", "0s", runDir)
	assert.Equal(t, runtime.ExitFailure, code)
	assert.Contains(t, stderr, "docker run vk failed")
}

func TestCompareRelay(t *testing.T) {
	binDir := t.TempDir()
	docker := fakeTool(t, binDir, "fake-docker")
	aws := fakeTool(t, binDir, "fake-aws")
	loadgen := fakeTool(t, binDir, "fake-loadgen")
	relayBin := filepath.Join(binDir, "relay-bin")
	require.NoError(t, os.WriteFile(relayBin, []byte("binary"), 0o755))

	changedMarker := filepath.Join(t.TempDir(), "changed")
	t.Setenv("FAKE_S3_CHANGED_FILE", changedMarker)

	procRoot := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(procRoot, "loadavg"), []byte("0.42 0.30 0.25 1/100 1\n"), 0o600))

	fakeRelay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/readyz":
			w.WriteHeader(http.StatusOK)
		case "/ofrep/v1/evaluate/flags/flag-00":
			_, err := os.Stat(changedMarker)
			val := err != nil
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"key":"flag-00","value":%t}`, val)
		case "/ofrep/v1/evaluate/flags":
			if inm := r.Header.Get("If-None-Match"); inm == `"etag-a"` || inm == `W/"etag-a"` || inm == "*" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"etag-a"`)
			w.Header().Set("Vary", "X-API-Key")
			_, _ = w.Write([]byte(`{"flags":[]}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"key":"other","value":false}`))
		}
	}))
	defer fakeRelay.Close()
	apiAddr := strings.TrimPrefix(fakeRelay.URL, "http://")

	s3Port := newFakeHealthServer(t)
	t.Setenv("FAKE_S3_PORT", s3Port)

	for _, kind := range []string{"go", "rust"} {
		t.Run(kind, func(t *testing.T) {
			_ = os.Remove(changedMarker)
			runDir := t.TempDir()
			code, _, stderr := runCLI(t, "bench", "compare", "gen", "--api-addr", apiAddr, runDir)
			require.Equal(t, runtime.ExitOK, code, stderr)
			code, _, stderr = runCLI(t, "bench", "compare", "up",
				"--docker", docker, "--aws", aws, "--poll-interval", "0s", runDir)
			require.Equal(t, runtime.ExitOK, code, stderr)
			code, stdout, stderr := runCLI(t, "bench", "compare", "relay",
				"--docker", docker, "--aws", aws, "--loadgen", loadgen,
				"--api-addr", apiAddr, "--proc-root", procRoot,
				"--poll-interval", "0s", "--sample-interval", "1ms",
				"--idle-wait", "0s", "--s3-poll", "0s",
				"--warm-seconds", "0", "--run-seconds", "0",
				runDir, kind, relayBin)
			require.Equal(t, runtime.ExitOK, code, stderr)
			assert.Contains(t, stdout, `"kind": "`+kind+`"`)
			assert.Contains(t, stdout, `"a_single_plain"`)
			assert.FileExists(t, filepath.Join(runDir, kind+".equality.json"))
			assert.FileExists(t, filepath.Join(runDir, kind+".json"))
			assert.FileExists(t, filepath.Join(runDir, kind+".log"))
		})
	}
}

func TestCompareRelayNotReady(t *testing.T) {
	binDir := t.TempDir()
	docker := fakeTool(t, binDir, "fake-docker")
	aws := fakeTool(t, binDir, "fake-aws")
	relayBin := filepath.Join(binDir, "relay-bin")
	require.NoError(t, os.WriteFile(relayBin, []byte("binary"), 0o755))

	closedPort := freePort(t)
	apiAddr := fmt.Sprintf("127.0.0.1:%d", closedPort)
	s3Port := newFakeHealthServer(t)
	t.Setenv("FAKE_S3_PORT", s3Port)

	runDir := t.TempDir()
	code, _, stderr := runCLI(t, "bench", "compare", "gen", "--api-addr", apiAddr, runDir)
	require.Equal(t, runtime.ExitOK, code, stderr)
	code, _, stderr = runCLI(t, "bench", "compare", "up",
		"--docker", docker, "--aws", aws, "--poll-interval", "0s", runDir)
	require.Equal(t, runtime.ExitOK, code, stderr)
	code, stdout, stderr := runCLI(t, "bench", "compare", "relay",
		"--docker", docker, "--aws", aws, "--api-addr", apiAddr,
		"--ready-timeout", "20ms", "--poll-interval", "5ms",
		runDir, "rust", relayBin)
	require.Equal(t, runtime.ExitOK, code, stderr)
	assert.Contains(t, stdout, "not ready in 120 s")
}

func TestTrain(t *testing.T) {
	binDir := t.TempDir()
	docker := fakeTool(t, binDir, "fake-docker")
	aws := fakeTool(t, binDir, "fake-aws")
	loadgen := fakeTool(t, binDir, "fake-loadgen")
	relay := fakeTool(t, binDir, "fake-relay")
	s3Port := newFakeHealthServer(t)
	t.Setenv("FAKE_S3_PORT", s3Port)
	t.Setenv("FAKE_TRAIN_CHECK_WRONG", "1")

	tests := []struct {
		name      string
		badStatus string
		exitCode  int
		early     bool
		wantCode  int
		wantOut   string
		wantErr   string
	}{
		{
			name:     "all ten mix rows pass",
			wantCode: runtime.ExitOK,
			wantOut:  "single plain: 20000 x 200, 1234 req/s, p50 0.75 ms, p99 2.50 ms",
		},
		{
			name:      "unexpected status code fails and tails relay log",
			badStatus: "500",
			wantCode:  runtime.ExitFailure,
			wantErr:   "last lines of relay.log",
		},
		{
			name:     "non-zero relay exit fails",
			exitCode: 7,
			wantCode: runtime.ExitFailure,
			wantErr:  "the relay ended with 7",
		},
		{
			name:     "early relay exit fails",
			early:    true,
			wantCode: runtime.ExitFailure,
			wantErr:  "the relay did not get ready",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.badStatus != "" {
				t.Setenv("FAKE_LOADGEN_BAD_STATUS", tc.badStatus)
			}
			runDir := t.TempDir()
			apiAddr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
			meta, err := json.Marshal(map[string]any{
				"addr":      apiAddr,
				"exit_code": tc.exitCode,
				"early":     tc.early,
			})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(runDir, "fake-relay.json"), meta, 0o600))

			code, stdout, stderr := runCLI(t, "bench", "train",
				"--docker", docker, "--aws", aws, "--api-addr", apiAddr,
				"--poll-interval", "5ms", "--ready-timeout", "5s",
				runDir, relay, loadgen)
			assert.Equal(t, tc.wantCode, code, stderr)
			if tc.wantOut != "" {
				assert.Contains(t, stdout, tc.wantOut)
				assert.Contains(t, stdout, "unknown flag: 1000 x 404")
				assert.Contains(t, stdout, "wrong key: 1000 x 401")
				assert.Contains(t, stdout, "bulk If-None-Match hit: 5000 x 304")
			}
			if tc.wantErr != "" {
				assert.Contains(t, stderr, tc.wantErr)
			}
		})
	}
}

func TestProving(t *testing.T) {
	binDir := t.TempDir()
	docker := fakeTool(t, binDir, "fake-docker")
	aws := fakeTool(t, binDir, "fake-aws")
	loadgen := fakeTool(t, binDir, "fake-loadgen")
	relay := fakeTool(t, binDir, "fake-relay")
	s3Port := newFakeHealthServer(t)
	t.Setenv("FAKE_S3_PORT", s3Port)

	setupRun := func(t *testing.T) (string, string, string) {
		t.Helper()
		runDir := t.TempDir()
		procRoot := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(procRoot, "loadavg"), []byte("0.33 0.20 0.10 1/10 1\n"), 0o600))
		apiAddr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
		meta, err := json.Marshal(map[string]any{"addr": apiAddr, "proc_root": procRoot})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "fake-relay.json"), meta, 0o600))
		return runDir, procRoot, apiAddr
	}

	t.Run("request mode with filter", func(t *testing.T) {
		runDir, procRoot, apiAddr := setupRun(t)
		code, stdout, stderr := runCLI(t, "bench", "proving", "request",
			"--docker", docker, "--aws", aws, "--loadgen", loadgen,
			"--api-addr", apiAddr, "--proc-root", procRoot,
			"--cases", "single_plain,single_enrichment", "--rounds", "1",
			"--poll-interval", "5ms", "--ready-timeout", "5s",
			runDir, relay, relay)
		require.Equal(t, runtime.ExitOK, code, stderr)
		lines := strings.Split(strings.TrimSpace(stdout), "\n")
		assert.Len(t, lines, 6)
		assert.Contains(t, lines[0], "generated 100 sets")
		assert.Contains(t, lines[1], "up: s3 ")
		assert.Contains(t, stdout, `"case":"single_plain"`)
		assert.Contains(t, stdout, `"case":"single_enrichment"`)
		assert.Contains(t, stdout, `"cpu_us_per_request":`)
	})

	t.Run("public mode with in-process proxy", func(t *testing.T) {
		runDir, procRoot, apiAddr := setupRun(t)
		proxyPort := freePort(t)
		code, stdout, stderr := runCLI(t, "bench", "proving", "public",
			"--docker", docker, "--aws", aws,
			"--api-addr", apiAddr, "--proc-root", procRoot,
			"--proxy-port", strconv.Itoa(proxyPort), "--delay", "0s",
			"--rounds", "1", "--poll-interval", "5ms", "--ready-timeout", "5s",
			runDir, relay, relay)
		require.Equal(t, runtime.ExitOK, code, stderr)
		lines := strings.Split(strings.TrimSpace(stdout), "\n")
		assert.Len(t, lines, 4)
		assert.Contains(t, lines[0], "generated 100 sets")
		assert.Contains(t, lines[1], "up: s3 ")
		assert.Contains(t, stdout, `"case":"bulk_8_public_sets"`)
		assert.Contains(t, stdout, `"status_flags_errors":[[200,1,0]]`)
	})

	t.Run("cluster mode", func(t *testing.T) {
		runDir, procRoot, apiAddr := setupRun(t)
		ports := fmt.Sprintf("%d,%d,%d", freePort(t), freePort(t), freePort(t))
		code, stdout, stderr := runCLI(t, "bench", "proving", "cluster",
			"--docker", docker, "--aws", aws, "--loadgen", loadgen,
			"--api-addr", apiAddr, "--proc-root", procRoot,
			"--cluster-ports", ports, "--rounds", "1",
			"--poll-interval", "0s", "--ready-timeout", "5s",
			runDir, relay, relay)
		require.Equal(t, runtime.ExitOK, code, stderr)
		lines := strings.Split(strings.TrimSpace(stdout), "\n")
		assert.Len(t, lines, 4)
		assert.Contains(t, lines[0], "generated 100 sets")
		assert.Contains(t, lines[1], "up: s3 ")
		assert.Contains(t, stdout, `"case":"bulk_16_misses_cluster"`)
		assert.Contains(t, stdout, `"nodes":[`)
	})

	t.Run("standalone proxy forwards bytes and stops on cancel", func(t *testing.T) {
		var lc net.ListenConfig
		upLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = upLn.Close() }()
		go func() {
			conn, aErr := upLn.Accept()
			if aErr != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			_, _ = io.Copy(conn, conn)
		}()
		upPort := upLn.Addr().(*net.TCPAddr).Port
		proxyPort := freePort(t)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan int, 1)
		go func() {
			var out, errBuf bytes.Buffer
			done <- cli.Main(ctx, []string{
				"bench", "proving", "proxy",
				"--valkey-port", strconv.Itoa(upPort),
				"--proxy-port", strconv.Itoa(proxyPort),
				"--delay", "1ms",
			}, nil, &out, &errBuf, os.LookupEnv, cli.BuildInfo{Version: "test"})
		}()
		var conn net.Conn
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			var dErr error
			conn, dErr = net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", proxyPort), 50*time.Millisecond)
			if dErr == nil {
				break
			}
		}
		require.NotNil(t, conn)
		_, err = conn.Write([]byte("ping"))
		require.NoError(t, err)
		buf := make([]byte, 4)
		_, err = io.ReadFull(conn, buf)
		require.NoError(t, err)
		assert.Equal(t, "ping", string(buf))
		_ = conn.Close()
		cancel()
		assert.Equal(t, runtime.ExitOK, <-done)
	})
}

func TestDockerStatsAndProcfsEdges(t *testing.T) {
	binDir := t.TempDir()
	docker := fakeTool(t, binDir, "fake-docker")
	aws := fakeTool(t, binDir, "fake-aws")
	loadgen := fakeTool(t, binDir, "fake-loadgen")
	relayBin := filepath.Join(binDir, "relay-bin")
	require.NoError(t, os.WriteFile(relayBin, []byte("binary"), 0o755))
	s3Port := newFakeHealthServer(t)
	t.Setenv("FAKE_S3_PORT", s3Port)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"flags":[]}`))
	}))
	defer srv.Close()
	apiAddr := strings.TrimPrefix(srv.URL, "http://")

	// Each compare relay run calls docker stats at least twice (measureIdle), so batching
	// all 8 modes across 4 runs guarantees every mode executes deterministically with no sleeps.
	batches := [][]string{
		{"B", "KiB"},
		{"GiB", "badjson"},
		{"badmem", "badunit"},
		{"fail", "MiB"},
	}
	t.Setenv("FAKE_LONG_LOGS", "1")
	for i, modes := range batches {
		t.Run(fmt.Sprintf("stats_batch_%d", i), func(t *testing.T) {
			seqFile := filepath.Join(t.TempDir(), "stats.seq")
			t.Setenv("FAKE_STATS_SEQ_FILE", seqFile)
			t.Setenv("FAKE_STATS_MODES", strings.Join(modes, ","))
			runDir := t.TempDir()
			code, _, stderr := runCLI(t, "bench", "compare", "gen", "--api-addr", apiAddr, runDir)
			require.Equal(t, runtime.ExitOK, code, stderr)
			code, _, stderr = runCLI(t, "bench", "compare", "up",
				"--docker", docker, "--aws", aws, "--poll-interval", "0s", runDir)
			require.Equal(t, runtime.ExitOK, code, stderr)
			code, stdout, stderr := runCLI(t, "bench", "compare", "relay",
				"--docker", docker, "--aws", aws, "--loadgen", loadgen,
				"--api-addr", apiAddr, "--proc-root", t.TempDir(),
				"--poll-interval", "0s", "--sample-interval", "1ms",
				"--idle-wait", "0s", "--s3-poll", "0s", "--s3-timeout", "5ms",
				"--warm-seconds", "0", "--run-seconds", "0",
				runDir, "rust", relayBin)
			require.Equal(t, runtime.ExitOK, code, stderr)
			assert.Contains(t, stdout, `"kind": "rust"`)
			logBytes, err := os.ReadFile(filepath.Join(runDir, "rust.log"))
			require.NoError(t, err)
			assert.LessOrEqual(t, len(logBytes), 8000)

			seqBytes, err := os.ReadFile(seqFile)
			require.NoError(t, err)
			count, err := strconv.Atoi(strings.TrimSpace(string(seqBytes)))
			require.NoError(t, err)
			assert.GreaterOrEqual(t, count, len(modes))
		})
	}

	relay := fakeTool(t, binDir, "fake-relay")
	procCases := []struct {
		name       string
		statText   string
		statusText string
		wantErr    string
	}{
		{name: "stat without paren", statText: "malformed", wantErr: "malformed stat"},
		{name: "stat too short", statText: "1 (a) R 1", wantErr: "short stat"},
		{name: "bad utime", statText: "1 (a) R 1 1 1 0 -1 0 0 0 0 0 bad 1", wantErr: "parse utime"},
		{name: "bad stime", statText: "1 (a) R 1 1 1 0 -1 0 0 0 0 0 1 bad", wantErr: "parse stime"},
		{name: "missing VmRSS", statusText: "VmHWM:\t10 kB\n", wantErr: "missing VmRSS"},
		{name: "missing VmHWM", statusText: "VmRSS:\t10 kB\n", wantErr: "missing VmHWM"},
	}
	for _, tc := range procCases {
		t.Run(tc.name, func(t *testing.T) {
			rDir := t.TempDir()
			pRoot := t.TempDir()
			api := fmt.Sprintf("127.0.0.1:%d", freePort(t))
			meta, mErr := json.Marshal(map[string]any{
				"addr": api, "proc_root": pRoot,
				"stat_text": tc.statText, "status_text": tc.statusText,
			})
			require.NoError(t, mErr)
			require.NoError(t, os.WriteFile(filepath.Join(rDir, "fake-relay.json"), meta, 0o600))
			c, _, se := runCLI(t, "bench", "proving", "request",
				"--docker", docker, "--aws", aws, "--loadgen", loadgen,
				"--api-addr", api, "--proc-root", pRoot,
				"--cases", "single_plain", "--rounds", "1",
				"--poll-interval", "5ms", "--ready-timeout", "5s",
				rDir, relay, relay)
			assert.Equal(t, runtime.ExitFailure, c, se)
			assert.Contains(t, se, tc.wantErr)
		})
	}

	t.Run("train truncates relay log tail over 50 lines", func(t *testing.T) {
		rDir := t.TempDir()
		api := fmt.Sprintf("127.0.0.1:%d", freePort(t))
		meta, mErr := json.Marshal(map[string]any{"addr": api, "early": true, "log_lines": 60})
		require.NoError(t, mErr)
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "fake-relay.json"), meta, 0o600))
		c, _, se := runCLI(t, "bench", "train",
			"--docker", docker, "--aws", aws, "--api-addr", api,
			"--poll-interval", "5ms", "--ready-timeout", "5s",
			rDir, relay, loadgen)
		assert.Equal(t, runtime.ExitFailure, c)
		assert.Contains(t, se, "relay log line 59")
		assert.NotContains(t, se, "relay log line 5\n")
	})

	t.Run("compare report covers pyRepr and jsonValuesEqual edges", func(t *testing.T) {
		t.Parallel()
		runDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.json"), []byte(`{"cases":{}}`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "rust.json"), []byte(`{"cases":{}}`), 0o600))
		ge := `[` +
			`{"req":["POST","/r","",{"a":"x\ry"}],"status":200,"body":"[1,2]"},` +
			`{"req":["POST","/m","",{}],"status":200,"body":"{\"a\":1,\"b\":2}"},` +
			`{"req":["POST","/s","",{}],"status":200,"body":"true"},` +
			`{"req":["POST","/n","",{}],"status":200,"body":"null"}` +
			`]`
		re := `[` +
			`{"req":["POST","/r","",{"a":"x\ry"}],"status":200,"body":"[1]"},` +
			`{"req":["POST","/m","",{}],"status":200,"body":"{\"a\":1}"},` +
			`{"req":["POST","/s","",{}],"status":200,"body":"\"str\""},` +
			`{"req":["POST","/n","",{}],"status":200,"body":"1"}` +
			`]`
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.equality.json"), []byte(ge), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "rust.equality.json"), []byte(re), 0o600))
		c, so, se := runCLI(t, "bench", "compare", "report", runDir)
		require.Equal(t, runtime.ExitOK, c, se)
		assert.Contains(t, so, "status and JSON body equal 0")
	})

	t.Run("proving proxy fails when port is in use", func(t *testing.T) {
		var lc net.ListenConfig
		ln, lErr := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, lErr)
		defer func() { _ = ln.Close() }()
		port := ln.Addr().(*net.TCPAddr).Port
		c, _, se := runCLI(t, "bench", "proving", "proxy", "--proxy-port", strconv.Itoa(port))
		assert.Equal(t, runtime.ExitFailure, c)
		assert.Contains(t, se, "listen proxy")
	})

	t.Run("proving public fails when proxy port is in use", func(t *testing.T) {
		var lc net.ListenConfig
		ln, lErr := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, lErr)
		defer func() { _ = ln.Close() }()
		port := ln.Addr().(*net.TCPAddr).Port
		rDir := t.TempDir()
		c, _, se := runCLI(t, "bench", "proving", "public",
			"--docker", docker, "--aws", aws,
			"--proxy-port", strconv.Itoa(port), "--poll-interval", "0s",
			rDir, relay, relay)
		assert.Equal(t, runtime.ExitFailure, c)
		assert.Contains(t, se, "listen proxy")
	})

	t.Run("proving request with empty cases runs all", func(t *testing.T) {
		rDir := t.TempDir()
		pRoot := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(pRoot, "loadavg"), []byte(""), 0o600))
		api := fmt.Sprintf("127.0.0.1:%d", freePort(t))
		meta, mErr := json.Marshal(map[string]any{"addr": api, "proc_root": pRoot})
		require.NoError(t, mErr)
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "fake-relay.json"), meta, 0o600))
		c, so, se := runCLI(t, "bench", "proving", "request",
			"--docker", docker, "--aws", aws, "--loadgen", loadgen,
			"--api-addr", api, "--proc-root", pRoot,
			"--rounds", "1", "--poll-interval", "5ms", "--ready-timeout", "5s",
			rDir, relay, relay)
		require.Equal(t, runtime.ExitOK, c, se)
		assert.Contains(t, so, `"case":"refused_401"`)
		assert.Contains(t, so, `"case":"bulk_20"`)
	})

	t.Run("cluster exec failure returns error", func(t *testing.T) {
		t.Setenv("FAKE_DOCKER_FAIL_CLUSTER_EXEC", "1")
		rDir := t.TempDir()
		ports := fmt.Sprintf("%d,%d,%d", freePort(t), freePort(t), freePort(t))
		c, _, se := runCLI(t, "bench", "proving", "cluster",
			"--docker", docker, "--aws", aws,
			"--cluster-ports", ports, "--poll-interval", "0s",
			rDir, relay, relay)
		assert.Equal(t, runtime.ExitFailure, c)
		assert.Contains(t, se, "valkey-cli")
	})

	t.Run("proving public counts flag errorCode", func(t *testing.T) {
		rDir := t.TempDir()
		pRoot := t.TempDir()
		api := fmt.Sprintf("127.0.0.1:%d", freePort(t))
		meta, mErr := json.Marshal(map[string]any{"addr": api, "proc_root": pRoot, "flag_err": true})
		require.NoError(t, mErr)
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "fake-relay.json"), meta, 0o600))
		c, so, se := runCLI(t, "bench", "proving", "public",
			"--docker", docker, "--aws", aws,
			"--api-addr", api, "--proc-root", pRoot,
			"--proxy-port", strconv.Itoa(freePort(t)), "--delay", "0s",
			"--rounds", "1", "--poll-interval", "5ms", "--ready-timeout", "5s",
			rDir, relay, relay)
		require.Equal(t, runtime.ExitOK, c, se)
		assert.Contains(t, so, `"status_flags_errors":[[200,1,1]]`)
	})
}

func TestBenchErrorPaths(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		setup    func(t *testing.T, dir string) []string
		wantCode int
		wantErr  string
	}{
		{
			name: "compare gen on file path fails",
			setup: func(t *testing.T, dir string) []string {
				blocker := filepath.Join(dir, "blocker")
				require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))
				return []string{"bench", "compare", "gen", blocker}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "create data/sets",
		},
		{
			name: "compare up missing state",
			setup: func(_ *testing.T, dir string) []string {
				return []string{"bench", "compare", "up", dir}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "read state.json",
		},
		{
			name: "compare down missing state",
			setup: func(_ *testing.T, dir string) []string {
				return []string{"bench", "compare", "down", dir}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "read state.json",
		},
		{
			name: "compare relay invalid kind",
			setup: func(_ *testing.T, dir string) []string {
				return []string{"bench", "compare", "relay", dir, "zig", "bin"}
			},
			wantCode: runtime.ExitUsage,
			wantErr:  "invalid relay kind",
		},
		{
			name: "compare relay missing state",
			setup: func(_ *testing.T, dir string) []string {
				return []string{"bench", "compare", "relay", dir, "rust", filepath.Join(dir, "missing")}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "read state.json",
		},
		{
			name: "compare report missing files",
			setup: func(_ *testing.T, dir string) []string {
				return []string{"bench", "compare", "report", dir}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "read",
		},
		{
			name: "compare report invalid json",
			setup: func(t *testing.T, dir string) []string {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "go.json"), []byte("{"), 0o600))
				return []string{"bench", "compare", "report", dir}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "yaml",
		},
		{
			name: "compare report non-object json",
			setup: func(t *testing.T, dir string) []string {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "go.json"), []byte("[]"), 0o600))
				return []string{"bench", "compare", "report", dir}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "expected JSON object",
		},
		{
			name: "compare report non-array equality",
			setup: func(t *testing.T, dir string) []string {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "go.json"), []byte(`{}`), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "rust.json"), []byte(`{}`), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "go.equality.json"), []byte(`{}`), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "rust.equality.json"), []byte(`[]`), 0o600))
				return []string{"bench", "compare", "report", dir}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "expected JSON array",
		},
		{
			name: "compare report missing cases succeeds",
			setup: func(t *testing.T, dir string) []string {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "go.json"), []byte(`{}`), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "rust.json"), []byte(`{}`), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "go.equality.json"), []byte(`[]`), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "rust.equality.json"), []byte(`[]`), 0o600))
				return []string{"bench", "compare", "report", dir}
			},
			wantCode: runtime.ExitOK,
			wantErr:  "",
		},
		{
			name: "compare report invalid equality json",
			setup: func(t *testing.T, dir string) []string {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "go.json"), []byte(`{}`), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "rust.json"), []byte(`{}`), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "go.equality.json"), []byte(`[`), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "rust.equality.json"), []byte(`[]`), 0o600))
				return []string{"bench", "compare", "report", dir}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "parse",
		},
		{
			name: "proving cluster empty ports",
			setup: func(_ *testing.T, dir string) []string {
				return []string{"bench", "proving", "cluster", "--cluster-ports", " , ", dir, "a", "b"}
			},
			wantCode: runtime.ExitUsage,
			wantErr:  "cluster-ports",
		},
		{
			name: "compare gen write into directory fails",
			setup: func(t *testing.T, dir string) []string {
				require.NoError(t, os.MkdirAll(filepath.Join(dir, "data", "sets", "s000.yaml"), 0o750))
				return []string{"bench", "compare", "gen", dir}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "create",
		},
		{
			name: "compare up missing docker fails",
			setup: func(t *testing.T, dir string) []string {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{}`), 0o600))
				return []string{"bench", "compare", "up", "--docker", filepath.Join(dir, "no-docker"), dir}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "docker run vk failed",
		},
		{
			name: "compare relay missing binary fails",
			setup: func(t *testing.T, dir string) []string {
				require.NoError(
					t,
					os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"endpoint":"http://127.0.0.1:1"}`), 0o600),
				)
				require.NoError(t, os.WriteFile(filepath.Join(dir, "keys.txt"), []byte("k1\n"), 0o600))
				return []string{"bench", "compare", "relay", dir, "rust", filepath.Join(dir, "missing-bin")}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "stat binary",
		},
		{
			name: "compare report covers quoting and non-json equality",
			setup: func(t *testing.T, dir string) []string {
				goJSON := `{"s3_change_s":0.0,"cases":{"c":{"rps":100,"p50_ms":0.0,"p99_ms":1.0,"codes":{"200":10},"errors":{}}}}`
				rsJSON := `{"s3_change_s":0,"cases":{"c":{"rps":100,"p50_ms":0.0,"p99_ms":1.0,"codes":{"200":10},"errors":{}}}}`
				ge := `[{"req":["POST","/q","",{"k":"it's \"here\"\t\r\n"}],"status":200,"body":"not-json"},` +
					`{"req":["POST","/q2","",{"k":"only'one"}],"status":200,"body":"{\"a\":1}"}]`
				re := `[{"req":["POST","/q","",{"k":"it's \"here\"\t\r\n"}],"status":200,"body":"other"},` +
					`{"req":["POST","/q2","",{"k":"only'one"}],"status":200,"body":"not-json"}]`
				require.NoError(t, os.WriteFile(filepath.Join(dir, "go.json"), []byte(goJSON), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "rust.json"), []byte(rsJSON), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "go.equality.json"), []byte(ge), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "rust.equality.json"), []byte(re), 0o600))
				return []string{"bench", "compare", "report", dir}
			},
			wantCode: runtime.ExitOK,
			wantErr:  "",
		},
		{
			name: "compare up corrupt state fails",
			setup: func(t *testing.T, dir string) []string {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{`), 0o600))
				return []string{"bench", "compare", "up", dir}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "parse state.json",
		},
		{
			name: "compare relay missing keys fails",
			setup: func(t *testing.T, dir string) []string {
				require.NoError(
					t,
					os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"endpoint":"http://127.0.0.1:1"}`), 0o600),
				)
				return []string{"bench", "compare", "relay", dir, "rust", filepath.Join(dir, "bin")}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "read keys.txt",
		},
		{
			name: "compare relay missing docker fails",
			setup: func(t *testing.T, dir string) []string {
				bin := filepath.Join(dir, "relay-bin")
				require.NoError(t, os.WriteFile(bin, []byte("x"), 0o600))
				require.NoError(
					t,
					os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"endpoint":"http://127.0.0.1:1"}`), 0o600),
				)
				require.NoError(t, os.WriteFile(filepath.Join(dir, "keys.txt"), []byte("k1\n"), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "cred"), []byte("c"), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "bootstrap.tmpl.yaml"), []byte("ENDPOINT\n"), 0o600))
				return []string{
					"bench",
					"compare",
					"relay",
					"--docker",
					filepath.Join(dir, "no-docker"),
					dir,
					"rust",
					bin,
				}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "start rust container",
		},
		{
			name: "proving request missing docker fails",
			setup: func(_ *testing.T, dir string) []string {
				return []string{
					"bench",
					"proving",
					"request",
					"--docker",
					filepath.Join(dir, "no-docker"),
					dir,
					"a",
					"b",
				}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "docker run vk failed",
		},
		{
			name: "train missing docker fails",
			setup: func(_ *testing.T, dir string) []string {
				return []string{"bench", "train", "--docker", filepath.Join(dir, "no-docker"), dir, "a", "b"}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "docker run vk failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			args := tc.setup(t, dir)
			code, _, stderr := runCLI(t, args...)
			assert.Equal(t, tc.wantCode, code, stderr)
			if tc.wantErr != "" {
				assert.Contains(t, stderr, tc.wantErr)
			}
		})
	}
}
