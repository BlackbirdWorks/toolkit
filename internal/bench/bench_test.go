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
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/bench"
	"github.com/blackbirdworks/toolkit/internal/cli"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

type fakeConfig struct {
	DockerLog             string   `json:"docker_log,omitempty"`
	DockerFailRun         bool     `json:"docker_fail_run,omitempty"`
	DockerFailRelay       bool     `json:"docker_fail_relay,omitempty"`
	DockerFailRelayWithID bool     `json:"docker_fail_relay_with_id,omitempty"`
	DockerFailPort        string   `json:"docker_fail_port,omitempty"`
	DockerFailExec        bool     `json:"docker_fail_exec,omitempty"`
	DockerFailCluster     bool     `json:"docker_fail_cluster,omitempty"`
	DockerFailSCARD       bool     `json:"docker_fail_scard,omitempty"`
	DockerFailRM          bool     `json:"docker_fail_rm,omitempty"`
	DockerFailInspect     bool     `json:"docker_fail_inspect,omitempty"`
	DockerFailPingCount   int      `json:"docker_fail_ping_count,omitempty"`
	PingSeqFile           string   `json:"ping_seq_file,omitempty"`
	DockerFailCmdStats    int      `json:"docker_fail_cmd_stats_call,omitempty"`
	CmdStatsSeqFile       string   `json:"cmd_stats_seq_file,omitempty"`
	ClusterNotReady       bool     `json:"cluster_not_ready,omitempty"`
	ClusterFailInfo       bool     `json:"cluster_fail_info,omitempty"`
	S3Port                string   `json:"s3_port,omitempty"`
	StatsUnit             string   `json:"stats_unit,omitempty"`
	StatsSeqFile          string   `json:"stats_seq_file,omitempty"`
	StatsModes            []string `json:"stats_modes,omitempty"`
	StatsRaw              string   `json:"stats_raw,omitempty"`
	StatsZeroCPU          bool     `json:"stats_zero_cpu,omitempty"`
	IncCmdStats           bool     `json:"inc_cmd_stats,omitempty"`
	LongLogs              bool     `json:"long_logs,omitempty"`
	AWSFail               bool     `json:"aws_fail,omitempty"`
	AWSFailSync           bool     `json:"aws_fail_sync,omitempty"`
	AWSFailCpChanged      bool     `json:"aws_fail_cp_changed,omitempty"`
	AWSFailCpRestore      bool     `json:"aws_fail_cp_restore,omitempty"`
	S3ChangedFile         string   `json:"s3_changed_file,omitempty"`
	AWSLog                string   `json:"aws_log,omitempty"`
	LoadgenFail           bool     `json:"loadgen_fail,omitempty"`
	LoadgenFailWarmup     bool     `json:"loadgen_fail_warmup,omitempty"`
	LoadgenBadJSON        bool     `json:"loadgen_bad_json,omitempty"`
	LoadgenBadStatus      string   `json:"loadgen_bad_status,omitempty"`
	TrainCheckWrong       bool     `json:"train_check_wrong,omitempty"`
}

type fakeRelayMeta struct {
	Addr     string `json:"addr"`
	ProcRoot string `json:"proc_root,omitempty"`
	Early    bool   `json:"early,omitempty"`
	LogLines int    `json:"log_lines,omitempty"`
	FlagErr  bool   `json:"flag_err,omitempty"`
}

type fakeTools struct {
	dir     string
	docker  string
	aws     string
	loadgen string
	relay   string
}

func buildFakeToolBin(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "faketool")
	cmd := exec.Command("go", "build", "-o", bin, "./testdata/faketool")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "build faketool: %s", out)
	return bin
}

func newFakeTools(t *testing.T, baseBin string, cfg fakeConfig) fakeTools {
	t.Helper()
	dir := t.TempDir()
	writeFakeConfig(t, dir, cfg)
	link := func(name string) string {
		dst := filepath.Join(dir, name)
		require.NoError(t, os.Symlink(baseBin, dst))
		return dst
	}
	return fakeTools{
		dir:     dir,
		docker:  link("fake-docker"),
		aws:     link("fake-aws"),
		loadgen: link("fake-loadgen"),
		relay:   link("fake-relay"),
	}
}

func writeFakeConfig(t *testing.T, dir string, cfg fakeConfig) {
	t.Helper()
	data, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "faketool.json"), data, 0o600))
}

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	return runCLICtx(context.Background(), args...)
}

func runCLICtx(ctx context.Context, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := cli.Main(
		ctx,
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
	for _, name := range []string{"clean", "diffs_and_missing", "edge_values"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := filepath.Join("testdata", "report", name)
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

func TestCompareReportRegressions(t *testing.T) {
	t.Parallel()

	t.Run("missing rust case returns error instead of panicking", func(t *testing.T) {
		t.Parallel()
		runDir := t.TempDir()
		goJSON := `{"kind":"go","cases":{"a_single_plain":{"rps":100,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":5},"errors":{}}}}`
		rsJSON := `{"kind":"rust","ready_s":null,"error":"not ready in 120 s"}`
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.json"), []byte(goJSON), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "rust.json"), []byte(rsJSON), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.equality.json"), []byte(`[]`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "rust.equality.json"), []byte(`[]`), 0o600))

		code, _, stderr := runCLI(t, "bench", "compare", "report", runDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "a_single_plain")
		assert.Contains(t, stderr, "not ready in 120 s")
	})

	t.Run("zero go rps returns error instead of Inf", func(t *testing.T) {
		t.Parallel()
		runDir := t.TempDir()
		goJSON := `{"kind":"go","cases":{"a_single_plain":{"rps":0,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":5},"errors":{}}}}`
		rsJSON := `{"kind":"rust","cases":{"a_single_plain":{"rps":10,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":5},"errors":{}}}}`
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.json"), []byte(goJSON), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "rust.json"), []byte(rsJSON), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.equality.json"), []byte(`[]`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "rust.equality.json"), []byte(`[]`), 0o600))

		code, _, stderr := runCLI(t, "bench", "compare", "report", runDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "non-positive rps")
	})

	t.Run("go json with no cases returns error and omits result.md", func(t *testing.T) {
		t.Parallel()
		runDir := t.TempDir()
		goJSON := `{"kind":"go","ready_s":null,"error":"not ready in 120 s"}`
		rsJSON := `{"kind":"rust","cases":{"a_single_plain":{"rps":10,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":5},"errors":{}}}}`
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.json"), []byte(goJSON), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "rust.json"), []byte(rsJSON), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.equality.json"), []byte(`[]`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "rust.equality.json"), []byte(`[]`), 0o600))

		code, _, stderr := runCLI(t, "bench", "compare", "report", runDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "go.json has no cases")
		assert.Contains(t, stderr, "not ready in 120 s")
		_, statErr := os.Stat(filepath.Join(runDir, "result.md"))
		assert.ErrorIs(t, statErr, os.ErrNotExist)
	})

	t.Run("rust case missing rps returns error and omits result.md", func(t *testing.T) {
		t.Parallel()
		runDir := t.TempDir()
		goJSON := `{"kind":"go","cases":{"a_single_plain":{"rps":100,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":5},"errors":{}}}}`
		rsJSON := `{"kind":"rust","cases":{"a_single_plain":{"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":5},"errors":{}}}}`
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.json"), []byte(goJSON), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "rust.json"), []byte(rsJSON), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.equality.json"), []byte(`[]`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "rust.equality.json"), []byte(`[]`), 0o600))

		code, _, stderr := runCLI(t, "bench", "compare", "report", runDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "rust.json")
		assert.Contains(t, stderr, "rps")
		_, statErr := os.Stat(filepath.Join(runDir, "result.md"))
		assert.ErrorIs(t, statErr, os.ErrNotExist)
	})

	t.Run("python rounding boundaries 2.665, 2.675, 2.685 and float 0.0", func(t *testing.T) {
		t.Parallel()
		runDir := t.TempDir()
		goJSON := `{"kind":"go","ready_s":2.665,"idle_after_load_cpu_pct":0.0,"peak_mib":12.0,"s3_change_s":2.675,"cases":{"c":{"rps":100,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":1},"errors":{}}}}`
		rsJSON := `{"kind":"rust","ready_s":2.685,"idle_after_load_cpu_pct":0.0,"peak_mib":12.0,"s3_change_s":2.685,"cases":{"c":{"rps":100,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":1},"errors":{}}}}`
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.json"), []byte(goJSON), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "rust.json"), []byte(rsJSON), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.equality.json"), []byte(`[]`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "rust.equality.json"), []byte(`[]`), 0o600))

		code, stdout, stderr := runCLI(t, "bench", "compare", "report", runDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		assert.Contains(t, stdout, "| start to /readyz (s) | 2.67 | 2.69 |")
		assert.Contains(t, stdout, "| S3 change to new answer (s, poll 30 s) | 2.67 | 2.69 |")
		assert.Contains(t, stdout, "| idle after load CPU (%) | 0.0 | 0.0 |")
		assert.Contains(t, stdout, "| peak RSS during load (MiB) | 12.0 | 12.0 |")
	})

	t.Run("json equality preserves large integer precision and 1 vs 1.0 equivalence", func(t *testing.T) {
		t.Parallel()
		runDir := t.TempDir()
		require.NoError(
			t,
			os.WriteFile(
				filepath.Join(runDir, "go.json"),
				[]byte(`{"cases":{"c":{"rps":100,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":1},"errors":{}}}}`),
				0o600,
			),
		)
		require.NoError(
			t,
			os.WriteFile(
				filepath.Join(runDir, "rust.json"),
				[]byte(`{"cases":{"c":{"rps":100,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":1},"errors":{}}}}`),
				0o600,
			),
		)
		ge := `[` +
			`{"req":["POST","/big","",{}],"status":200,"body":"{\"n\":9007199254740992}"},` +
			`{"req":["POST","/eq","",{}],"status":200,"body":"{\"n\":1}"}` +
			`]`
		re := `[` +
			`{"req":["POST","/big","",{}],"status":200,"body":"{\"n\":9007199254740993}"},` +
			`{"req":["POST","/eq","",{}],"status":200,"body":"{\"n\":1.0}"}` +
			`]`
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.equality.json"), []byte(ge), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "rust.equality.json"), []byte(re), 0o600))

		code, stdout, stderr := runCLI(t, "bench", "compare", "report", runDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		assert.Contains(t, stdout, "Equality: 2 requests; status equal 2; status and JSON body equal 1;")
		assert.Contains(t, stdout, "- DIFF /big {}")
	})

	t.Run("rejects non-JSON YAML in report", func(t *testing.T) {
		t.Parallel()
		runDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "go.json"), []byte("cases: {}\n"), 0o600))
		code, _, stderr := runCLI(t, "bench", "compare", "report", runDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "invalid character")
	})
}

func TestCompareReportErrors(t *testing.T) {
	t.Parallel()
	baseBin := buildFakeToolBin(t)

	t.Run("missing go.json", func(t *testing.T) {
		t.Parallel()
		code, _, stderr := runCLI(t, "bench", "compare", "report", t.TempDir())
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
		ft := newFakeTools(t, baseBin, fakeConfig{})
		code, _, stderr := runCLI(t, "bench", "proving", "cluster",
			"--docker", ft.docker, "--aws", ft.aws, "--cluster-ports", "notaport",
			t.TempDir(), "a", "b")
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
		t.Parallel()
		s3Port := newFakeHealthServer(t)
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
		rDir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "compare", "gen", rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		require.NoError(t, os.Remove(filepath.Join(rDir, "seed.valkey")))
		code, _, stderr = runCLI(t, "bench", "compare", "up",
			"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", rDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "seed.valkey")

		rDir2 := t.TempDir()
		code, _, stderr = runCLI(t, "bench", "compare", "gen", rDir2)
		require.Equal(t, runtime.ExitOK, code, stderr)
		require.NoError(t, os.Remove(filepath.Join(rDir2, "cred")))
		code, _, stderr = runCLI(t, "bench", "compare", "up",
			"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", rDir2)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "cred")
	})
	t.Run("compare relay fails during writeEquality on closed api", func(t *testing.T) {
		t.Parallel()
		s3Port := newFakeHealthServer(t)
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
		relayBin := filepath.Join(t.TempDir(), "relay-bin")
		require.NoError(t, os.WriteFile(relayBin, []byte("binary"), 0o755))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/readyz" {
				w.WriteHeader(http.StatusOK)
				return
			}
			if hj, ok := w.(http.Hijacker); ok {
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
			"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		code, _, stderr = runCLI(t, "bench", "compare", "relay",
			"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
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

func TestTeardownAndHealthRegressions(t *testing.T) {
	t.Parallel()
	baseBin := buildFakeToolBin(t)

	t.Run("compare up refuses retry when state still has ids", func(t *testing.T) {
		t.Parallel()
		s3Port := newFakeHealthServer(t)
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
		rDir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "compare", "gen", rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "state.json"), []byte(`{"ids":{"vk":"keep-me"}}`), 0o600))
		code, _, stderr = runCLI(t, "bench", "compare", "up",
			"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", rDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "compare down")
		stateBytes, err := os.ReadFile(filepath.Join(rDir, "state.json"))
		require.NoError(t, err)
		assert.Contains(t, string(stateBytes), "keep-me")
	})

	t.Run("compare down retains id when docker rm fails", func(t *testing.T) {
		t.Parallel()
		ft := newFakeTools(t, baseBin, fakeConfig{DockerFailRM: true})
		rDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "state.json"), []byte(`{"ids":{"vk":"keep-vk"}}`), 0o600))
		code, _, stderr := runCLI(t, "bench", "compare", "down", "--docker", ft.docker, rDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "docker rm -f vk")
		stateBytes, err := os.ReadFile(filepath.Join(rDir, "state.json"))
		require.NoError(t, err)
		assert.Contains(t, string(stateBytes), "keep-vk")
	})

	t.Run("compare down still runs docker rm when context is cancelled", func(t *testing.T) {
		t.Parallel()
		logPath := filepath.Join(t.TempDir(), "docker.log")
		ft := newFakeTools(t, baseBin, fakeConfig{DockerLog: logPath})
		rDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "state.json"), []byte(`{"ids":{"vk":"cid-vk"}}`), 0o600))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		code, _, stderr := runCLICtx(ctx, "bench", "compare", "down", "--docker", ft.docker, rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		logBytes, err := os.ReadFile(logPath)
		require.NoError(t, err)
		assert.Contains(t, string(logBytes), "rm -f cid-vk")
	})

	t.Run("train tears down started containers when up fails", func(t *testing.T) {
		t.Parallel()
		logPath := filepath.Join(t.TempDir(), "docker.log")
		ft := newFakeTools(t, baseBin, fakeConfig{DockerLog: logPath, DockerFailPort: "1"})
		rDir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "train",
			"--docker", ft.docker, "--aws", ft.aws, rDir, ft.relay, ft.loadgen)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "docker port s3")
		logBytes, err := os.ReadFile(logPath)
		require.NoError(t, err)
		assert.Contains(t, string(logBytes), "rm -f cid-test-123")
	})

	t.Run("proving tears down started containers when up fails", func(t *testing.T) {
		t.Parallel()
		logPath := filepath.Join(t.TempDir(), "docker.log")
		ft := newFakeTools(t, baseBin, fakeConfig{DockerLog: logPath, DockerFailPort: "1"})
		rDir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "proving", "request",
			"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen, rDir, ft.relay, ft.relay)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "docker port s3")
		logBytes, err := os.ReadFile(logPath)
		require.NoError(t, err)
		assert.Contains(t, string(logBytes), "rm -f cid-test-123")
	})

	t.Run("s3 health retries past 503 until 200", func(t *testing.T) {
		t.Parallel()
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/_gopherstack/health" {
				if hits.Add(1) < 3 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		_, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
		require.NoError(t, err)
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: port})
		rDir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "compare", "gen", rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		code, _, stderr = runCLI(t, "bench", "compare", "up",
			"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		assert.GreaterOrEqual(t, hits.Load(), int32(3))
	})

	t.Run("cluster waits for PING before cluster create", func(t *testing.T) {
		t.Parallel()
		s3Port := newFakeHealthServer(t)
		logPath := filepath.Join(t.TempDir(), "docker.log")
		seqPath := filepath.Join(t.TempDir(), "ping.seq")
		ft := newFakeTools(t, baseBin, fakeConfig{
			S3Port:              s3Port,
			DockerLog:           logPath,
			DockerFailPingCount: 2,
			PingSeqFile:         seqPath,
		})
		rDir := t.TempDir()
		procRoot := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(procRoot, "loadavg"), []byte("0.1 0.1 0.1 1/1 1\n"), 0o600))
		apiAddr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
		meta, err := json.Marshal(fakeRelayMeta{Addr: apiAddr, ProcRoot: procRoot})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "fake-relay.json"), meta, 0o600))
		ports := fmt.Sprintf("%d,%d,%d", freePort(t), freePort(t), freePort(t))
		code, _, stderr := runCLI(t, "bench", "proving", "cluster",
			"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
			"--api-addr", apiAddr, "--proc-root", procRoot,
			"--cluster-ports", ports, "--rounds", "1",
			"--poll-interval", "0s", "--health-interval", "0s", "--ready-timeout", "5s",
			rDir, ft.relay, ft.relay)
		require.Equal(t, runtime.ExitOK, code, stderr)
		logBytes, err := os.ReadFile(logPath)
		require.NoError(t, err)
		logStr := string(logBytes)
		pingIdx := strings.Index(logStr, " PING")
		createIdx := strings.Index(logStr, "--cluster create")
		require.NotEqual(t, -1, pingIdx, "expected PING in docker log:\n%s", logStr)
		require.NotEqual(t, -1, createIdx, "expected --cluster create in docker log:\n%s", logStr)
		assert.Less(t, pingIdx, createIdx)
	})

	t.Run("train cancelled mid-run still calls docker rm", func(t *testing.T) {
		t.Parallel()
		logPath := filepath.Join(t.TempDir(), "docker.log")
		var hits atomic.Int32
		ctx, cancel := context.WithCancel(context.Background())
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/_gopherstack/health" {
				if hits.Add(1) == 1 {
					cancel()
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		_, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
		require.NoError(t, err)
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: port, DockerLog: logPath})
		rDir := t.TempDir()
		code, _, _ := runCLICtx(ctx, "bench", "train",
			"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "50ms",
			rDir, ft.relay, ft.loadgen)
		assert.Equal(t, runtime.ExitFailure, code)
		logBytes, err := os.ReadFile(logPath)
		require.NoError(t, err)
		assert.Contains(t, string(logBytes), "rm -f cid-test-123")
	})

	t.Run("compare up cancelled during 503 health wait", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/_gopherstack/health" {
				cancel()
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		_, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
		require.NoError(t, err)
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: port})
		rDir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "compare", "gen", rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		code, _, stderr = runCLICtx(ctx, "bench", "compare", "up",
			"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "50ms", rDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "context canceled")
	})

	t.Run("proving public fails on valkeyCalls error", func(t *testing.T) {
		t.Parallel()
		s3Port := newFakeHealthServer(t)
		seqFile := filepath.Join(t.TempDir(), "cs.seq")
		ft := newFakeTools(t, baseBin, fakeConfig{
			S3Port:             s3Port,
			DockerFailCmdStats: 1,
			CmdStatsSeqFile:    seqFile,
		})
		rDir := t.TempDir()
		pRoot := t.TempDir()
		api := fmt.Sprintf("127.0.0.1:%d", freePort(t))
		meta, err := json.Marshal(fakeRelayMeta{Addr: api, ProcRoot: pRoot})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "fake-relay.json"), meta, 0o600))
		code, _, stderr := runCLI(t, "bench", "proving", "public",
			"--docker", ft.docker, "--aws", ft.aws,
			"--api-addr", api, "--proc-root", pRoot,
			"--proxy-port", strconv.Itoa(freePort(t)), "--delay", "0s",
			"--rounds", "1", "--poll-interval", "5ms", "--health-interval", "0s", "--ready-timeout", "5s",
			rDir, ft.relay, ft.relay)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "valkey commandstats")
	})

	t.Run("proving cluster PING timeout returns error", func(t *testing.T) {
		t.Parallel()
		s3Port := newFakeHealthServer(t)
		seqFile := filepath.Join(t.TempDir(), "ping.seq")
		ft := newFakeTools(t, baseBin, fakeConfig{
			S3Port:              s3Port,
			DockerFailPingCount: 200,
			PingSeqFile:         seqFile,
		})
		rDir := t.TempDir()
		ports := fmt.Sprintf("%d,%d,%d", freePort(t), freePort(t), freePort(t))
		code, _, stderr := runCLI(t, "bench", "proving", "cluster",
			"--docker", ft.docker, "--aws", ft.aws,
			"--cluster-ports", ports, "--poll-interval", "0s", "--health-interval", "0s",
			rDir, ft.relay, ft.relay)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "did not answer PING")
	})

	t.Run("compare relay zero CPU and ordered valkey_calls appear in report", func(t *testing.T) {
		t.Parallel()
		s3Port := newFakeHealthServer(t)
		csSeq := filepath.Join(t.TempDir(), "cs.seq")
		ft := newFakeTools(t, baseBin, fakeConfig{
			S3Port:          s3Port,
			StatsZeroCPU:    true,
			IncCmdStats:     true,
			CmdStatsSeqFile: csSeq,
		})
		relayBin := filepath.Join(t.TempDir(), "relay-bin")
		require.NoError(t, os.WriteFile(relayBin, []byte("binary"), 0o755))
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
		rDir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "compare", "gen", "--api-addr", apiAddr, rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		code, _, stderr = runCLI(t, "bench", "compare", "up",
			"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		code, _, stderr = runCLI(t, "bench", "compare", "relay",
			"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
			"--api-addr", apiAddr, "--proc-root", t.TempDir(),
			"--poll-interval", "0s", "--sample-interval", "1ms",
			"--idle-wait", "0s", "--s3-poll", "0s", "--s3-timeout", "5ms",
			"--warm-seconds", "0", "--run-seconds", "0",
			rDir, "rust", relayBin)
		require.Equal(t, runtime.ExitOK, code, stderr)
		raw, err := os.ReadFile(filepath.Join(rDir, "rust.json"))
		require.NoError(t, err)
		text := string(raw)
		assert.Contains(t, text, `"idle_after_load_cpu_pct": 0.0`)
		assert.Contains(t, text, `"s3_change_s": null`)
		assert.Less(t, strings.Index(text, `"smismember": 1`), strings.Index(text, `"sismember": 2`))
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "go.json"), raw, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "go.equality.json"), []byte(`[]`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "rust.equality.json"), []byte(`[]`), 0o600))
		code, stdout, stderr := runCLI(t, "bench", "compare", "report", rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		assert.Contains(t, stdout, "| idle after load CPU (%) | 0.0 | 0.0 |")
		assert.Contains(t, stdout, "{'smismember': 1, 'sismember': 2}")
	})

	t.Run("compare relay empty body-plain returns error", func(t *testing.T) {
		t.Parallel()
		s3Port := newFakeHealthServer(t)
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
		relayBin := filepath.Join(t.TempDir(), "relay-bin")
		require.NoError(t, os.WriteFile(relayBin, []byte("binary"), 0o755))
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
		rDir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "compare", "gen", "--api-addr", apiAddr, rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		code, _, stderr = runCLI(t, "bench", "compare", "up",
			"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "body-plain.jsonl"), []byte(""), 0o600))
		code, _, stderr = runCLI(t, "bench", "compare", "relay",
			"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
			"--api-addr", apiAddr, "--proc-root", t.TempDir(),
			"--poll-interval", "0s", rDir, "rust", relayBin)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "no context rows")
	})

	t.Run("compare report rejects trailing token and non-object case", func(t *testing.T) {
		t.Parallel()
		rDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "go.json"), []byte(`{} {}`), 0o600))
		code, _, stderr := runCLI(t, "bench", "compare", "report", rDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "trailing JSON token")

		require.NoError(t, os.WriteFile(filepath.Join(rDir, "go.json"), []byte(`{"cases":{"a":1}}`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "rust.json"), []byte(`{"cases":{}}`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "go.equality.json"), []byte(`[]`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "rust.equality.json"), []byte(`[]`), 0o600))
		code, _, stderr = runCLI(t, "bench", "compare", "report", rDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "missing or not an object")

		require.NoError(
			t,
			os.WriteFile(
				filepath.Join(rDir, "go.json"),
				[]byte(`{"cases":{"a":{"rps":100,"p50_ms":1,"p99_ms":1,"codes":{"200":1},"errors":{}}}}`),
				0o600,
			),
		)
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "rust.json"), []byte(`{"cases":{"a":1}}`), 0o600))
		code, _, stderr = runCLI(t, "bench", "compare", "report", rDir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "missing case")
	})

	t.Run("proving public fails when relay drops bulk connection", func(t *testing.T) {
		t.Parallel()
		s3Port := newFakeHealthServer(t)
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/readyz" {
				w.WriteHeader(http.StatusOK)
				return
			}
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, hErr := hj.Hijack(); hErr == nil {
					_ = conn.Close()
				}
			}
		}))
		defer srv.Close()
		api := strings.TrimPrefix(srv.URL, "http://")
		rDir := t.TempDir()
		pRoot := t.TempDir()
		meta, err := json.Marshal(fakeRelayMeta{Addr: api, ProcRoot: pRoot})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "fake-relay.json"), meta, 0o600))
		code, _, stderr := runCLI(t, "bench", "proving", "public",
			"--docker", ft.docker, "--aws", ft.aws,
			"--api-addr", api, "--proc-root", pRoot,
			"--proxy-port", strconv.Itoa(freePort(t)), "--delay", "0s",
			"--rounds", "1", "--poll-interval", "5ms", "--health-interval", "0s", "--ready-timeout", "5s",
			rDir, ft.relay, ft.relay)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "EOF")
	})

	t.Run("compare relay conditionalRecords, etag, bad stats and bad body-plain", func(t *testing.T) {
		t.Parallel()
		s3Port := newFakeHealthServer(t)
		for _, failAt := range []int32{201, 206, 221, 264} {
			t.Run(fmt.Sprintf("drop_at_%d", failAt), func(t *testing.T) {
				t.Parallel()
				var count atomic.Int32
				dropSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/readyz" {
						w.WriteHeader(http.StatusOK)
						return
					}
					if count.Add(1) == failAt {
						if hj, ok := w.(http.Hijacker); ok {
							if conn, _, hErr := hj.Hijack(); hErr == nil {
								_ = conn.Close()
								return
							}
						}
					}
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("ETag", `"e1"`)
					_, _ = w.Write([]byte(`{"flags":[]}`))
				}))
				t.Cleanup(dropSrv.Close)
				api := strings.TrimPrefix(dropSrv.URL, "http://")
				ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
				rDir := t.TempDir()
				code, _, stderr := runCLI(t, "bench", "compare", "gen", "--api-addr", api, rDir)
				require.Equal(t, runtime.ExitOK, code, stderr)
				code, _, stderr = runCLI(t, "bench", "compare", "up",
					"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", rDir)
				require.Equal(t, runtime.ExitOK, code, stderr)
				code, _, _ = runCLI(t, "bench", "compare", "relay",
					"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
					"--api-addr", api, "--proc-root", t.TempDir(),
					"--poll-interval", "0s", "--sample-interval", "1ms",
					"--idle-wait", "0s", "--s3-poll", "0s", "--s3-timeout", "5ms",
					"--warm-seconds", "0", "--run-seconds", "0",
					rDir, "rust", ft.relay)
				assert.Equal(t, runtime.ExitFailure, code)
			})
		}

		okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/readyz" {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"flags":[]}`))
		}))
		t.Cleanup(okSrv.Close)
		okAPI := strings.TrimPrefix(okSrv.URL, "http://")
		extraRelays := []struct {
			name   string
			cfg    fakeConfig
			mutate func(t *testing.T, r string)
		}{
			{
				name: "bad mem float",
				cfg:  fakeConfig{S3Port: s3Port, StatsRaw: `{"MemUsage":". / 250MiB","CPUPerc":"1%"}`},
			},
			{
				name: "bad cpu float",
				cfg:  fakeConfig{S3Port: s3Port, StatsRaw: `{"MemUsage":"10MiB / 250MiB","CPUPerc":"bad%"}`},
			},
			{
				name: "equality blocked",
				cfg:  fakeConfig{S3Port: s3Port},
				mutate: func(t *testing.T, r string) {
					require.NoError(t, os.MkdirAll(filepath.Join(r, "rust.equality.json"), 0o750))
				},
			},
			{
				name: "bad body-plain json",
				cfg:  fakeConfig{S3Port: s3Port},
				mutate: func(t *testing.T, r string) {
					require.NoError(t, os.WriteFile(filepath.Join(r, "body-plain.jsonl"), []byte("{bad\n"), 0o600))
				},
			},
		}
		for _, tc := range extraRelays {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ft := newFakeTools(t, baseBin, tc.cfg)
				rDir := t.TempDir()
				code, _, stderr := runCLI(t, "bench", "compare", "gen", "--api-addr", okAPI, rDir)
				require.Equal(t, runtime.ExitOK, code, stderr)
				code, _, stderr = runCLI(t, "bench", "compare", "up",
					"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", rDir)
				require.Equal(t, runtime.ExitOK, code, stderr)
				if tc.mutate != nil {
					tc.mutate(t, rDir)
				}
				code, _, _ = runCLI(t, "bench", "compare", "relay",
					"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
					"--api-addr", okAPI, "--proc-root", t.TempDir(),
					"--poll-interval", "0s", "--sample-interval", "1ms",
					"--idle-wait", "0s", "--s3-poll", "0s", "--s3-timeout", "5ms",
					"--warm-seconds", "0", "--run-seconds", "0",
					rDir, "rust", ft.relay)
				assert.Equal(t, runtime.ExitFailure, code)
			})
		}
	})

	t.Run("proving proxy handles unreachable upstream", func(t *testing.T) {
		t.Parallel()
		var lc net.ListenConfig
		proxyLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		closedAddr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- bench.ServeDelayedProxy(ctx, proxyLn, closedAddr, 0)
		}()
		var dialer net.Dialer
		conn, err := dialer.DialContext(ctx, "tcp", proxyLn.Addr().String())
		require.NoError(t, err)
		buf := make([]byte, 1)
		_, _ = conn.Read(buf)
		_ = conn.Close()
		cancel()
		assert.NoError(t, <-done)
	})
}

func TestBenchAdditionalEdgeCoverage(t *testing.T) {
	t.Parallel()
	baseBin := buildFakeToolBin(t)
	s3Port := newFakeHealthServer(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"flags":[]}`))
	}))
	t.Cleanup(srv.Close)
	apiAddr := strings.TrimPrefix(srv.URL, "http://")

	t.Run("compare report malformed JSON tokens and formatting", func(t *testing.T) {
		t.Parallel()
		badInputs := []struct {
			name string
			data string
		}{
			{name: "non-string key", data: `{1:2}`},
			{name: "truncated object value", data: `{"a":`},
			{name: "truncated array", data: `[1`},
			{name: "truncated object", data: `{"a":1`},
		}
		for _, tc := range badInputs {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				rDir := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(rDir, "go.json"), []byte(tc.data), 0o600))
				code, _, _ := runCLI(t, "bench", "compare", "report", rDir)
				assert.Equal(t, runtime.ExitFailure, code)
			})
		}
		rDir := t.TempDir()
		goJSON := `{"ready_s":1.5e2,"s3_change_s":-0.0,"peak_mib":0.004,"idle_after_load_cpu_pct":0,"binary_bytes":null,"oom":true,"load_start":false,"load_end":1e99999,"cases":{"c":{"rps":100,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":1},"errors":{}}}}`
		rsJSON := `{"ready_s":150,"s3_change_s":0.0,"peak_mib":0.004,"idle_after_load_cpu_pct":"text","binary_bytes":10,"oom":false,"load_start":[1,2],"load_end":1e99999,"cases":{"c":{"rps":100,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":1},"errors":{}}}}`
		ge := `[` +
			`{"req":["POST","/o","",{"a":1}],"status":200,"body":"{\"a\":1,\"b\":2}"},` +
			`{"req":["POST","/k","",{}],"status":200,"body":"{\"a\":1}"},` +
			`{"req":["POST","/t","",{}],"status":200,"body":"{\"a\":1}"},` +
			`{"req":["POST","/e","",{}],"status":200,"body":"1.5e2"},` +
			`{"req":["POST","/p","",{}],"status":200,"body":"{\"k\":1}"},` +
			`{"req":["POST","/bigexp","",{}],"status":200,"body":"1e99999"},` +
			`{"req":["POST","/bigexp2","",{}],"status":200,"body":"1e99999"},` +
			`{"req":["POST","/bool","",{}],"status":200,"body":"true"},` +
			`{"req":["POST","/bool2","",{}],"status":200,"body":"false"},` +
			`{"req":["POST","/null","",{}],"status":200,"body":"null"}` +
			`]`
		re := `[` +
			`{"req":["POST","/o","",{"a":1}],"status":200,"body":"{\"a\":1}"},` +
			`{"req":["POST","/k","",{}],"status":200,"body":"{\"b\":1}"},` +
			`{"req":["POST","/t","",{}],"status":200,"body":"1"},` +
			`{"req":["POST","/e","",{}],"status":200,"body":"150"},` +
			`{"req":["POST","/p","",{}],"status":200,"body":"{\"k\":1}"},` +
			`{"req":["POST","/bigexp","",{}],"status":200,"body":"1e99999"},` +
			`{"req":["POST","/bigexp2","",{}],"status":200,"body":"1e99998"},` +
			`{"req":["POST","/bool","",{}],"status":200,"body":"true"},` +
			`{"req":["POST","/bool2","",{}],"status":200,"body":"true"},` +
			`{"req":["POST","/null","",{}],"status":200,"body":"null"}` +
			`]`
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "go.json"), []byte(goJSON), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "rust.json"), []byte(rsJSON), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "go.equality.json"), []byte(ge), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "rust.equality.json"), []byte(re), 0o600))
		code, stdout, stderr := runCLI(t, "bench", "compare", "report", rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		assert.Contains(t, stdout, "status and JSON body equal 5")

		// result.md blocked by directory returns error.
		rDir2 := t.TempDir()
		require.NoError(
			t,
			os.WriteFile(
				filepath.Join(rDir2, "go.json"),
				[]byte(`{"cases":{"c":{"rps":100,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":1},"errors":{}}}}`),
				0o600,
			),
		)
		require.NoError(
			t,
			os.WriteFile(
				filepath.Join(rDir2, "rust.json"),
				[]byte(`{"cases":{"c":{"rps":100,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":1},"errors":{}}}}`),
				0o600,
			),
		)
		require.NoError(t, os.WriteFile(filepath.Join(rDir2, "go.equality.json"), []byte(`[]`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(rDir2, "rust.equality.json"), []byte(`[]`), 0o600))
		require.NoError(t, os.MkdirAll(filepath.Join(rDir2, "result.md"), 0o750))
		code, _, _ = runCLI(t, "bench", "compare", "report", rDir2)
		assert.Equal(t, runtime.ExitFailure, code)
	})

	t.Run("compare down skips empty id", func(t *testing.T) {
		t.Parallel()
		ft := newFakeTools(t, baseBin, fakeConfig{})
		rDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "state.json"), []byte(`{"ids":{"vk":""}}`), 0o600))
		code, _, stderr := runCLI(t, "bench", "compare", "down", "--docker", ft.docker, rDir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		data, err := os.ReadFile(filepath.Join(rDir, "state.json"))
		require.NoError(t, err)
		assert.Equal(t, `{"ids":{}}`, strings.Join(strings.Fields(string(data)), ""))
	})

	t.Run("compare relay config, segment, commandstats, s3 and finish errors", func(t *testing.T) {
		t.Parallel()
		prep := func(t *testing.T, ft fakeTools) string {
			t.Helper()
			rDir := t.TempDir()
			code, _, stderr := runCLI(t, "bench", "compare", "gen", "--api-addr", apiAddr, rDir)
			require.Equal(t, runtime.ExitOK, code, stderr)
			upFT := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
			code, _, stderr = runCLI(t, "bench", "compare", "up",
				"--docker", upFT.docker, "--aws", upFT.aws, "--health-interval", "0s", rDir)
			require.Equal(t, runtime.ExitOK, code, stderr)
			_ = ft
			return rDir
		}

		cases := []struct {
			name    string
			kind    string
			cfg     func(tmp string) fakeConfig
			mutate  func(t *testing.T, rDir string)
			wantErr string
		}{
			{
				name: "go missing extra yaml",
				kind: "go",
				cfg:  func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				mutate: func(t *testing.T, r string) {
					require.NoError(t, os.Remove(filepath.Join(r, "bootstrap-extra-go.yaml")))
				},
				wantErr: "bootstrap-extra-go.yaml",
			},
			{
				name:    "missing cred",
				kind:    "rust",
				cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				mutate:  func(t *testing.T, r string) { require.NoError(t, os.Remove(filepath.Join(r, "cred"))) },
				wantErr: "cred",
			},
			{
				name:    "missing bootstrap tmpl",
				kind:    "rust",
				cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				mutate:  func(t *testing.T, r string) { require.NoError(t, os.Remove(filepath.Join(r, "bootstrap.tmpl.yaml"))) },
				wantErr: "bootstrap.tmpl.yaml",
			},
			{
				name: "empty body-segment",
				kind: "rust",
				cfg:  func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				mutate: func(t *testing.T, r string) {
					require.NoError(t, os.WriteFile(filepath.Join(r, "body-segment.jsonl"), []byte(""), 0o600))
				},
				wantErr: "no context rows",
			},
			{
				name:    "missing body-segment",
				kind:    "rust",
				cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				mutate:  func(t *testing.T, r string) { require.NoError(t, os.Remove(filepath.Join(r, "body-segment.jsonl"))) },
				wantErr: "body-segment.jsonl",
			},
			{
				name:    "missing f005 flag file for s3Change",
				kind:    "rust",
				cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				mutate:  func(t *testing.T, r string) { require.NoError(t, os.Remove(filepath.Join(r, "data/flags/f005.yaml"))) },
				wantErr: "f005.yaml",
			},
			{
				name: "second commandstats read fails",
				kind: "rust",
				cfg: func(tmp string) fakeConfig {
					return fakeConfig{
						S3Port:             s3Port,
						DockerFailCmdStats: 2,
						CmdStatsSeqFile:    filepath.Join(tmp, "cs.seq"),
					}
				},
				wantErr: "valkey commandstats",
			},
			{
				name:    "finishRelay blocked by directory",
				kind:    "rust",
				cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				mutate:  func(t *testing.T, r string) { require.NoError(t, os.MkdirAll(filepath.Join(r, "rust.json"), 0o750)) },
				wantErr: "rust.json",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ft := newFakeTools(t, baseBin, tc.cfg(t.TempDir()))
				rDir := prep(t, ft)
				if tc.mutate != nil {
					tc.mutate(t, rDir)
				}
				code, _, stderr := runCLI(t, "bench", "compare", "relay",
					"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
					"--api-addr", apiAddr, "--proc-root", t.TempDir(),
					"--poll-interval", "0s", "--sample-interval", "1ms",
					"--idle-wait", "0s", "--s3-poll", "0s", "--s3-timeout", "5ms",
					"--warm-seconds", "0", "--run-seconds", "0",
					rDir, tc.kind, ft.relay)
				assert.Equal(t, runtime.ExitFailure, code)
				assert.Contains(t, stderr, tc.wantErr)
			})
		}
	})

	t.Run("proving and train additional error paths", func(t *testing.T) {
		t.Parallel()
		t.Run("proving request aws sync fail", func(t *testing.T) {
			t.Parallel()
			ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port, AWSFailSync: true})
			code, _, stderr := runCLI(t, "bench", "proving", "request",
				"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s",
				t.TempDir(), ft.relay, ft.relay)
			assert.Equal(t, runtime.ExitFailure, code)
			assert.Contains(t, stderr, "aws s3 sync")
		})
		t.Run("proving request output file is directory", func(t *testing.T) {
			t.Parallel()
			ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
			rDir := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(rDir, "request.jsonl"), 0o750))
			code, _, stderr := runCLI(t, "bench", "proving", "request",
				"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s",
				rDir, ft.relay, ft.relay)
			assert.Equal(t, runtime.ExitFailure, code)
			assert.Contains(t, stderr, "request.jsonl")
		})
		t.Run("proving cluster commandstats fail", func(t *testing.T) {
			t.Parallel()
			seqFile := filepath.Join(t.TempDir(), "cs.seq")
			ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port, DockerFailCmdStats: 1, CmdStatsSeqFile: seqFile})
			rDir := t.TempDir()
			pRoot := t.TempDir()
			api := fmt.Sprintf("127.0.0.1:%d", freePort(t))
			meta, err := json.Marshal(fakeRelayMeta{Addr: api, ProcRoot: pRoot})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(rDir, "fake-relay.json"), meta, 0o600))
			ports := fmt.Sprintf("%d,%d,%d", freePort(t), freePort(t), freePort(t))
			code, _, stderr := runCLI(t, "bench", "proving", "cluster",
				"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
				"--api-addr", api, "--proc-root", pRoot,
				"--cluster-ports", ports, "--rounds", "1",
				"--poll-interval", "0s", "--health-interval", "0s", "--ready-timeout", "15s",
				rDir, ft.relay, ft.relay)
			assert.Equal(t, runtime.ExitFailure, code)
			assert.Contains(t, stderr, "commandstats")
		})
		t.Run("proving public missing stat file fails", func(t *testing.T) {
			t.Parallel()
			ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
			rDir := t.TempDir()
			api := fmt.Sprintf("127.0.0.1:%d", freePort(t))
			meta, err := json.Marshal(fakeRelayMeta{Addr: api})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(rDir, "fake-relay.json"), meta, 0o600))
			code, _, stderr := runCLI(t, "bench", "proving", "public",
				"--docker", ft.docker, "--aws", ft.aws,
				"--api-addr", api, "--proc-root", t.TempDir(),
				"--proxy-port", strconv.Itoa(freePort(t)), "--delay", "0s",
				"--rounds", "1", "--poll-interval", "5ms", "--health-interval", "0s", "--ready-timeout", "15s",
				rDir, ft.relay, ft.relay)
			assert.Equal(t, runtime.ExitFailure, code)
			assert.Contains(t, stderr, "stat")
		})
		t.Run("train missing loadgen binary fails", func(t *testing.T) {
			t.Parallel()
			ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
			rDir := t.TempDir()
			api := fmt.Sprintf("127.0.0.1:%d", freePort(t))
			meta, err := json.Marshal(fakeRelayMeta{Addr: api})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(rDir, "fake-relay.json"), meta, 0o600))
			code, _, stderr := runCLI(t, "bench", "train",
				"--docker", ft.docker, "--aws", ft.aws, "--api-addr", api,
				"--poll-interval", "5ms", "--health-interval", "0s", "--ready-timeout", "15s",
				rDir, ft.relay, filepath.Join(rDir, "missing-loadgen"))
			assert.Equal(t, runtime.ExitFailure, code)
			assert.Contains(t, stderr, "loadgen failed")
		})
	})

	t.Run("blocked file paths cover remaining error branches", func(t *testing.T) {
		t.Parallel()
		table := []struct {
			name    string
			cfg     func(tmp string) fakeConfig
			block   string
			needsUp bool
			args    func(ft fakeTools, r, api string) []string
		}{
			{
				name:  "gen body-plain blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "body-plain.jsonl",
				args:  func(_ fakeTools, r, _ string) []string { return []string{"bench", "compare", "gen", r} },
			},
			{
				name:  "gen body-segment blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "body-segment.jsonl",
				args:  func(_ fakeTools, r, _ string) []string { return []string{"bench", "compare", "gen", r} },
			},
			{
				name:  "gen body-bulk blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "body-bulk.json",
				args:  func(_ fakeTools, r, _ string) []string { return []string{"bench", "compare", "gen", r} },
			},
			{
				name:  "gen keys blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "keys.txt",
				args:  func(_ fakeTools, r, _ string) []string { return []string{"bench", "compare", "gen", r} },
			},
			{
				name:  "gen state blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "state.json",
				args:  func(_ fakeTools, r, _ string) []string { return []string{"bench", "compare", "gen", r} },
			},
			{
				name:    "relay bootstrap blocked",
				cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block:   "cfg/bootstrap.yaml",
				needsUp: true,
				args: func(ft fakeTools, r, api string) []string {
					return []string{
						"bench",
						"compare",
						"relay",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--api-addr",
						api,
						r,
						"rust",
						ft.relay,
					}
				},
			},
			{
				name:    "relay binary copy blocked",
				cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block:   "cfg/relay",
				needsUp: true,
				args: func(ft fakeTools, r, api string) []string {
					return []string{
						"bench",
						"compare",
						"relay",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--api-addr",
						api,
						r,
						"rust",
						ft.relay,
					}
				},
			},
			{
				name:    "relay changed.yaml blocked",
				cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block:   "changed.yaml",
				needsUp: true,
				args: func(ft fakeTools, r, api string) []string {
					return []string{
						"bench",
						"compare",
						"relay",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--loadgen",
						ft.loadgen,
						"--api-addr",
						api,
						"--proc-root",
						t.TempDir(),
						"--poll-interval",
						"0s",
						"--sample-interval",
						"1ms",
						"--idle-wait",
						"0s",
						"--s3-poll",
						"0s",
						"--s3-timeout",
						"5ms",
						"--warm-seconds",
						"0",
						"--run-seconds",
						"0",
						r,
						"rust",
						ft.relay,
					}
				},
			},
			{
				name:  "proving request gen blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "data/sets/s000.yaml",
				args: func(ft fakeTools, r, _ string) []string {
					return []string{
						"bench",
						"proving",
						"request",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name:  "proving request segs blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "data/segs/g000.yaml",
				args: func(ft fakeTools, r, _ string) []string {
					return []string{
						"bench",
						"proving",
						"request",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name:  "proving request bootstrap blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "cfg/bootstrap.yaml",
				args: func(ft fakeTools, r, _ string) []string {
					return []string{
						"bench",
						"proving",
						"request",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name:  "proving request enriched blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "cfg/enriched.yaml",
				args: func(ft fakeTools, r, _ string) []string {
					return []string{
						"bench",
						"proving",
						"request",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name:  "proving request relay.log blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "relay.log",
				args: func(ft fakeTools, r, _ string) []string {
					return []string{
						"bench",
						"proving",
						"request",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name:  "proving public sets blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "data/sets/p0.yaml",
				args: func(ft fakeTools, r, _ string) []string {
					return []string{
						"bench",
						"proving",
						"public",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name: "proving public aws sync fail",
				cfg:  func(string) fakeConfig { return fakeConfig{S3Port: s3Port, AWSFailSync: true} },
				args: func(ft fakeTools, r, _ string) []string {
					return []string{
						"bench",
						"proving",
						"public",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name: "proving public second commandstats fail",
				cfg: func(tmp string) fakeConfig {
					return fakeConfig{
						S3Port:             s3Port,
						DockerFailCmdStats: 2,
						CmdStatsSeqFile:    filepath.Join(tmp, "cs.seq"),
					}
				},
				args: func(ft fakeTools, r, api string) []string {
					return []string{
						"bench",
						"proving",
						"public",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--api-addr",
						api,
						"--proc-root",
						t.TempDir(),
						"--proxy-port",
						strconv.Itoa(freePort(t)),
						"--delay",
						"0s",
						"--rounds",
						"1",
						"--poll-interval",
						"5ms",
						"--health-interval",
						"0s",
						"--ready-timeout",
						"15s",
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name: "proving cluster aws sync fail",
				cfg:  func(string) fakeConfig { return fakeConfig{S3Port: s3Port, AWSFailSync: true} },
				args: func(ft fakeTools, r, _ string) []string {
					ports := fmt.Sprintf("%d,%d,%d", freePort(t), freePort(t), freePort(t))
					return []string{
						"bench",
						"proving",
						"cluster",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--cluster-ports",
						ports,
						"--poll-interval",
						"0s",
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name: "proving cluster loadgen fail",
				cfg:  func(string) fakeConfig { return fakeConfig{S3Port: s3Port, LoadgenFail: true} },
				args: func(ft fakeTools, r, api string) []string {
					ports := fmt.Sprintf("%d,%d,%d", freePort(t), freePort(t), freePort(t))
					return []string{
						"bench",
						"proving",
						"cluster",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--loadgen",
						ft.loadgen,
						"--api-addr",
						api,
						"--proc-root",
						t.TempDir(),
						"--cluster-ports",
						ports,
						"--rounds",
						"1",
						"--poll-interval",
						"0s",
						"--health-interval",
						"0s",
						"--ready-timeout",
						"15s",
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name:  "train public.yaml blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "data/sets/public.yaml",
				args: func(ft fakeTools, r, _ string) []string {
					return []string{
						"bench",
						"train",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.loadgen,
					}
				},
			},
			{
				name:  "train relay.log blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "relay.log",
				args: func(ft fakeTools, r, _ string) []string {
					return []string{
						"bench",
						"train",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.loadgen,
					}
				},
			},
			{
				name:  "train bootstrap blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "cfg/bootstrap.yaml",
				args: func(ft fakeTools, r, _ string) []string {
					return []string{
						"bench",
						"train",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.loadgen,
					}
				},
			},
			{
				name:  "train plan.jsonl blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "plan.jsonl",
				args: func(ft fakeTools, r, api string) []string {
					return []string{
						"bench", "train", "--docker", ft.docker, "--aws", ft.aws, "--api-addr", api,
						"--poll-interval", "5ms", "--health-interval", "0s", "--ready-timeout", "15s",
						r, ft.relay, ft.loadgen,
					}
				},
			},
			{
				name:  "train cfg cred blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "cfg/cred",
				args: func(ft fakeTools, r, api string) []string {
					return []string{
						"bench",
						"train",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--api-addr",
						api,
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.loadgen,
					}
				},
			},
			{
				name: "train docker rm fail in defer",
				cfg:  func(string) fakeConfig { return fakeConfig{S3Port: s3Port, DockerFailRM: true, AWSFail: true} },
				args: func(ft fakeTools, r, api string) []string {
					return []string{
						"bench",
						"train",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--api-addr",
						api,
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.loadgen,
					}
				},
			},
			{
				name: "proving request docker rm fail in defer",
				cfg:  func(string) fakeConfig { return fakeConfig{S3Port: s3Port, DockerFailRM: true, AWSFail: true} },
				args: func(ft fakeTools, r, api string) []string {
					return []string{
						"bench",
						"proving",
						"request",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--api-addr",
						api,
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name:  "proving request plan blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "plan-req-plain.jsonl",
				args: func(ft fakeTools, r, api string) []string {
					return []string{
						"bench",
						"proving",
						"request",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--api-addr",
						api,
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name:  "proving public bootstrap blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "cfg/bootstrap.yaml",
				args: func(ft fakeTools, r, api string) []string {
					return []string{
						"bench",
						"proving",
						"public",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--api-addr",
						api,
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name:  "proving cluster sets blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "data/sets/c.yaml",
				args: func(ft fakeTools, r, _ string) []string {
					ports := fmt.Sprintf("%d,%d,%d", freePort(t), freePort(t), freePort(t))
					return []string{
						"bench",
						"proving",
						"cluster",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--cluster-ports",
						ports,
						"--poll-interval",
						"0s",
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name:  "proving cluster measured plan blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "plan-cl-id.jsonl",
				args: func(ft fakeTools, r, _ string) []string {
					ports := fmt.Sprintf("%d,%d,%d", freePort(t), freePort(t), freePort(t))
					return []string{
						"bench",
						"proving",
						"cluster",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--cluster-ports",
						ports,
						"--poll-interval",
						"0s",
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name:  "proving cluster warm plan blocked",
				cfg:   func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block: "plan-cl-warm.jsonl",
				args: func(ft fakeTools, r, _ string) []string {
					ports := fmt.Sprintf("%d,%d,%d", freePort(t), freePort(t), freePort(t))
					return []string{
						"bench",
						"proving",
						"cluster",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--cluster-ports",
						ports,
						"--poll-interval",
						"0s",
						"--health-interval",
						"0s",
						r,
						ft.relay,
						ft.relay,
					}
				},
			},
			{
				name:    "relay plan blocked",
				cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
				block:   "plan-rust-a.jsonl",
				needsUp: true,
				args: func(ft fakeTools, r, api string) []string {
					return []string{
						"bench",
						"compare",
						"relay",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--loadgen",
						ft.loadgen,
						"--api-addr",
						api,
						"--proc-root",
						t.TempDir(),
						"--poll-interval",
						"0s",
						r,
						"rust",
						ft.relay,
					}
				},
			},
			{
				name:    "relay idle stats fail",
				cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, StatsUnit: "fail"} },
				needsUp: true,
				args: func(ft fakeTools, r, api string) []string {
					return []string{
						"bench",
						"compare",
						"relay",
						"--docker",
						ft.docker,
						"--aws",
						ft.aws,
						"--loadgen",
						ft.loadgen,
						"--api-addr",
						api,
						"--proc-root",
						t.TempDir(),
						"--poll-interval",
						"0s",
						"--sample-interval",
						"1ms",
						"--idle-wait",
						"0s",
						"--s3-poll",
						"0s",
						"--s3-timeout",
						"5ms",
						"--warm-seconds",
						"0",
						"--run-seconds",
						"0",
						r,
						"rust",
						ft.relay,
					}
				},
			},
			{
				name: "proving public first cmdstats fail",
				cfg:  func(string) fakeConfig { return fakeConfig{S3Port: s3Port, DockerFailExec: true} },
				args: func(ft fakeTools, r, api string) []string {
					return []string{
						"bench", "proving", "public", "--docker", ft.docker, "--aws", ft.aws,
						"--api-addr", api, "--health-interval", "0s", r, ft.relay, ft.relay,
					}
				},
			},
		}
		for _, tc := range table {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ft := newFakeTools(t, baseBin, tc.cfg(t.TempDir()))
				rDir := t.TempDir()
				targetAPI := apiAddr
				if tc.needsUp {
					code, _, stderr := runCLI(t, "bench", "compare", "gen", "--api-addr", apiAddr, rDir)
					require.Equal(t, runtime.ExitOK, code, stderr)
					upFT := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
					code, _, stderr = runCLI(t, "bench", "compare", "up",
						"--docker", upFT.docker, "--aws", upFT.aws, "--health-interval", "0s", rDir)
					require.Equal(t, runtime.ExitOK, code, stderr)
				} else if strings.HasPrefix(tc.name, "proving ") || strings.HasPrefix(tc.name, "train ") {
					targetAPI = fmt.Sprintf("127.0.0.1:%d", freePort(t))
					pRoot := t.TempDir()
					meta, err := json.Marshal(fakeRelayMeta{Addr: targetAPI, ProcRoot: pRoot})
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(filepath.Join(rDir, "fake-relay.json"), meta, 0o600))
				}
				if tc.block != "" {
					require.NoError(t, os.MkdirAll(filepath.Join(rDir, tc.block), 0o750))
				}
				code, _, _ := runCLI(t, tc.args(ft, rDir, targetAPI)...)
				assert.Equal(t, runtime.ExitFailure, code)
			})
		}
	})
}

func TestBenchFailureModes(t *testing.T) {
	t.Parallel()
	baseBin := buildFakeToolBin(t)
	s3Port := newFakeHealthServer(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"flags":[]}`))
	}))
	t.Cleanup(srv.Close)
	srvAddr := strings.TrimPrefix(srv.URL, "http://")

	tests := []struct {
		name    string
		cfg     func(tmp string) fakeConfig
		setup   func(t *testing.T, runDir string)
		args    func(ft fakeTools, runDir, apiAddr, procRoot string) []string
		wantErr string
	}{
		{
			name:    "up docker port fails",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, DockerFailPort: "1"} },
			wantErr: "docker port s3",
			args: func(ft fakeTools, r, _, _ string) []string {
				return []string{
					"bench",
					"compare",
					"up",
					"--docker",
					ft.docker,
					"--aws",
					ft.aws,
					"--health-interval",
					"0s",
					r,
				}
			},
		},
		{
			name:    "up docker port bad format",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, DockerFailPort: "bad"} },
			wantErr: "unexpected docker port",
			args: func(ft fakeTools, r, _, _ string) []string {
				return []string{
					"bench",
					"compare",
					"up",
					"--docker",
					ft.docker,
					"--aws",
					ft.aws,
					"--health-interval",
					"0s",
					r,
				}
			},
		},
		{
			name:    "up aws fails",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, AWSFail: true} },
			wantErr: "aws s3 mb",
			args: func(ft fakeTools, r, _, _ string) []string {
				return []string{
					"bench",
					"compare",
					"up",
					"--docker",
					ft.docker,
					"--aws",
					ft.aws,
					"--health-interval",
					"0s",
					r,
				}
			},
		},
		{
			name:    "up valkey exec fails",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, DockerFailExec: true} },
			wantErr: "seed valkey",
			args: func(ft fakeTools, r, _, _ string) []string {
				return []string{
					"bench",
					"compare",
					"up",
					"--docker",
					ft.docker,
					"--aws",
					ft.aws,
					"--health-interval",
					"0s",
					r,
				}
			},
		},
		{
			name:    "cluster not ready",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, ClusterNotReady: true} },
			wantErr: "cluster not ready",
			args: func(ft fakeTools, r, a, _ string) []string {
				ports := fmt.Sprintf("%d,%d,%d", freePort(t), freePort(t), freePort(t))
				return []string{
					"bench", "proving", "cluster", "--docker", ft.docker, "--aws", ft.aws,
					"--api-addr", a, "--cluster-ports", ports, "--poll-interval", "0s", "--health-interval", "0s",
					r, ft.relay, ft.relay,
				}
			},
		},
		{
			name:    "cluster counters fail",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, ClusterFailInfo: true} },
			wantErr: "stats",
			args: func(ft fakeTools, r, a, p string) []string {
				ports := fmt.Sprintf("%d,%d,%d", freePort(t), freePort(t), freePort(t))
				return []string{
					"bench", "proving", "cluster", "--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
					"--api-addr", a, "--proc-root", p, "--cluster-ports", ports, "--rounds", "1",
					"--poll-interval", "0s", "--health-interval", "0s", "--ready-timeout", "30s",
					r, ft.relay, ft.relay,
				}
			},
		},
		{
			name:    "proving request loadgen fail",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, LoadgenFail: true} },
			wantErr: "loadgen",
			args: func(ft fakeTools, r, a, p string) []string {
				return []string{
					"bench", "proving", "request", "--docker", ft.docker, "--aws", ft.aws,
					"--loadgen", ft.loadgen, "--api-addr", a, "--proc-root", p,
					"--cases", "single_plain", "--rounds", "1", "--poll-interval", "5ms", "--health-interval", "0s",
					r, ft.relay, ft.relay,
				}
			},
		},
		{
			name:    "proving request loadgen bad json",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, LoadgenBadJSON: true} },
			wantErr: "parse loadgen",
			args: func(ft fakeTools, r, a, p string) []string {
				return []string{
					"bench", "proving", "request", "--docker", ft.docker, "--aws", ft.aws,
					"--loadgen", ft.loadgen, "--api-addr", a, "--proc-root", p,
					"--cases", "single_plain", "--rounds", "1", "--poll-interval", "5ms", "--health-interval", "0s",
					r, ft.relay, ft.relay,
				}
			},
		},
		{
			name:    "train loadgen fail",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, LoadgenFail: true} },
			wantErr: "loadgen failed",
			args: func(ft fakeTools, r, a, _ string) []string {
				return []string{
					"bench", "train", "--docker", ft.docker, "--aws", ft.aws,
					"--api-addr", a, "--poll-interval", "5ms", "--health-interval", "0s", r, ft.relay, ft.loadgen,
				}
			},
		},
		{
			name:    "train loadgen bad json",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, LoadgenBadJSON: true} },
			wantErr: "parse loadgen",
			args: func(ft fakeTools, r, a, _ string) []string {
				return []string{
					"bench", "train", "--docker", ft.docker, "--aws", ft.aws,
					"--api-addr", a, "--poll-interval", "5ms", "--health-interval", "0s", r, ft.relay, ft.loadgen,
				}
			},
		},
		{
			name:    "compare relay loadgen fail",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, LoadgenFail: true} },
			wantErr: "loadgen",
			args: func(ft fakeTools, r, a, p string) []string {
				return []string{
					"bench", "compare", "relay", "--docker", ft.docker, "--aws", ft.aws,
					"--loadgen", ft.loadgen, "--api-addr", a, "--proc-root", p,
					"--poll-interval", "0s", "--sample-interval", "1ms",
					"--idle-wait", "0s", "--s3-poll", "0s",
					"--warm-seconds", "0", "--run-seconds", "0", r, "rust", ft.relay,
				}
			},
		},
		{
			name:    "compare relay warmup loadgen fail",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, LoadgenFailWarmup: true} },
			wantErr: "warm-up loadgen failed",
			args: func(ft fakeTools, r, a, p string) []string {
				return []string{
					"bench", "compare", "relay", "--docker", ft.docker, "--aws", ft.aws,
					"--loadgen", ft.loadgen, "--api-addr", a, "--proc-root", p,
					"--poll-interval", "0s", "--sample-interval", "1ms",
					"--idle-wait", "0s", "--s3-poll", "0s",
					"--warm-seconds", "1", "--run-seconds", "0", r, "rust", ft.relay,
				}
			},
		},
		{
			name:    "compare relay s3 change upload fails",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, AWSFailCpChanged: true} },
			wantErr: "aws s3 cp changed",
			args: func(ft fakeTools, r, a, p string) []string {
				return []string{
					"bench", "compare", "relay", "--docker", ft.docker, "--aws", ft.aws,
					"--loadgen", ft.loadgen, "--api-addr", a, "--proc-root", p,
					"--poll-interval", "0s", "--sample-interval", "1ms",
					"--idle-wait", "0s", "--s3-poll", "0s", "--s3-timeout", "5ms",
					"--warm-seconds", "0", "--run-seconds", "0", r, "rust", ft.relay,
				}
			},
		},
		{
			name:    "compare relay s3 restore fails",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, AWSFailCpRestore: true} },
			wantErr: "aws s3 cp restore",
			args: func(ft fakeTools, r, a, p string) []string {
				return []string{
					"bench", "compare", "relay", "--docker", ft.docker, "--aws", ft.aws,
					"--loadgen", ft.loadgen, "--api-addr", a, "--proc-root", p,
					"--poll-interval", "0s", "--sample-interval", "1ms",
					"--idle-wait", "0s", "--s3-poll", "0s", "--s3-timeout", "5ms",
					"--warm-seconds", "0", "--run-seconds", "0", r, "rust", ft.relay,
				}
			},
		},
		{
			name:    "compare relay inspect fails",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, DockerFailInspect: true} },
			wantErr: "docker inspect OOMKilled",
			args: func(ft fakeTools, r, a, p string) []string {
				return []string{
					"bench", "compare", "relay", "--docker", ft.docker, "--aws", ft.aws,
					"--loadgen", ft.loadgen, "--api-addr", a, "--proc-root", p,
					"--poll-interval", "0s", "--sample-interval", "1ms",
					"--idle-wait", "0s", "--s3-poll", "0s", "--s3-timeout", "5ms",
					"--warm-seconds", "0", "--run-seconds", "0", r, "rust", ft.relay,
				}
			},
		},
		{
			name: "compare relay valkey commandstats fail",
			cfg: func(tmp string) fakeConfig {
				return fakeConfig{
					S3Port:             s3Port,
					DockerFailCmdStats: 1,
					CmdStatsSeqFile:    filepath.Join(tmp, "cs.seq"),
				}
			},
			wantErr: "valkey commandstats",
			args: func(ft fakeTools, r, a, p string) []string {
				return []string{
					"bench", "compare", "relay", "--docker", ft.docker, "--aws", ft.aws,
					"--loadgen", ft.loadgen, "--api-addr", a, "--proc-root", p,
					"--poll-interval", "0s", "--sample-interval", "1ms",
					"--idle-wait", "0s", "--s3-poll", "0s", "--s3-timeout", "5ms",
					"--warm-seconds", "0", "--run-seconds", "0", r, "rust", ft.relay,
				}
			},
		},
		{
			name: "compare relay short keys.txt fails",
			cfg:  func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
			setup: func(t *testing.T, r string) {
				require.NoError(t, os.WriteFile(filepath.Join(r, "keys.txt"), []byte("k1\n"), 0o600))
			},
			wantErr: "need at least 78 keys",
			args: func(ft fakeTools, r, a, p string) []string {
				return []string{
					"bench", "compare", "relay", "--docker", ft.docker, "--aws", ft.aws,
					"--loadgen", ft.loadgen, "--api-addr", a, "--proc-root", p,
					"--poll-interval", "0s", r, "rust", ft.relay,
				}
			},
		},
		{
			name:    "up aws sync fails",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, AWSFailSync: true} },
			wantErr: "aws s3 sync",
			args: func(ft fakeTools, r, _, _ string) []string {
				return []string{
					"bench",
					"compare",
					"up",
					"--docker",
					ft.docker,
					"--aws",
					ft.aws,
					"--health-interval",
					"0s",
					r,
				}
			},
		},
		{
			name:    "up valkey scard fails",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, DockerFailSCARD: true} },
			wantErr: "valkey SCARD",
			args: func(ft fakeTools, r, _, _ string) []string {
				return []string{
					"bench",
					"compare",
					"up",
					"--docker",
					ft.docker,
					"--aws",
					ft.aws,
					"--health-interval",
					"0s",
					r,
				}
			},
		},
		{
			name:    "compare relay docker run fails",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, DockerFailRelay: true} },
			wantErr: "start rust container",
			args: func(ft fakeTools, r, a, p string) []string {
				return []string{
					"bench", "compare", "relay", "--docker", ft.docker, "--aws", ft.aws,
					"--loadgen", ft.loadgen, "--api-addr", a, "--proc-root", p,
					"--poll-interval", "0s", r, "rust", ft.relay,
				}
			},
		},
		{
			name:    "train missing relay binary",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
			wantErr: "start relay",
			args: func(ft fakeTools, r, a, _ string) []string {
				return []string{
					"bench", "train", "--docker", ft.docker, "--aws", ft.aws,
					"--api-addr", a, "--poll-interval", "5ms", "--health-interval", "0s",
					r, filepath.Join(r, "nope-bin"), ft.loadgen,
				}
			},
		},
		{
			name:    "proving request missing relay binary",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port} },
			wantErr: "start relay",
			args: func(ft fakeTools, r, a, p string) []string {
				return []string{
					"bench", "proving", "request", "--docker", ft.docker, "--aws", ft.aws,
					"--loadgen", ft.loadgen, "--api-addr", a, "--proc-root", p,
					"--cases", "single_plain", "--rounds", "1", "--poll-interval", "5ms", "--health-interval", "0s",
					r, filepath.Join(r, "nope-bin"), ft.relay,
				}
			},
		},
		{
			name:    "compare relay loadgen bad json",
			cfg:     func(string) fakeConfig { return fakeConfig{S3Port: s3Port, LoadgenBadJSON: true} },
			wantErr: "parse loadgen",
			args: func(ft fakeTools, r, a, p string) []string {
				return []string{
					"bench", "compare", "relay", "--docker", ft.docker, "--aws", ft.aws,
					"--loadgen", ft.loadgen, "--api-addr", a, "--proc-root", p,
					"--poll-interval", "0s", "--sample-interval", "1ms",
					"--idle-wait", "0s", "--s3-poll", "0s",
					"--warm-seconds", "0", "--run-seconds", "0", r, "rust", ft.relay,
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			ft := newFakeTools(t, baseBin, tc.cfg(tmp))
			runDir := t.TempDir()
			procRoot := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(procRoot, "loadavg"), []byte("0.1 0.1 0.1 1/1 1\n"), 0o600))
			apiAddr := srvAddr
			if strings.HasPrefix(tc.name, "train ") || strings.HasPrefix(tc.name, "proving ") {
				apiAddr = fmt.Sprintf("127.0.0.1:%d", freePort(t))
				meta, err := json.Marshal(fakeRelayMeta{Addr: apiAddr, ProcRoot: procRoot})
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(runDir, "fake-relay.json"), meta, 0o600))
			} else {
				code, _, stderr := runCLI(t, "bench", "compare", "gen", "--api-addr", apiAddr, runDir)
				require.Equal(t, runtime.ExitOK, code, stderr)
			}
			if strings.HasPrefix(tc.name, "compare relay") {
				upFT := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
				code, _, stderr := runCLI(t, "bench", "compare", "up",
					"--docker", upFT.docker, "--aws", upFT.aws, "--health-interval", "0s", runDir)
				require.Equal(t, runtime.ExitOK, code, stderr)
			}
			if tc.setup != nil {
				tc.setup(t, runDir)
			}
			code, _, stderr := runCLI(t, tc.args(ft, runDir, apiAddr, procRoot)...)
			assert.Equal(t, runtime.ExitFailure, code, stderr)
			assert.Contains(t, stderr, tc.wantErr)
		})
	}
}

func TestCompareUpAndDown(t *testing.T) {
	t.Parallel()
	baseBin := buildFakeToolBin(t)
	s3Port := newFakeHealthServer(t)
	ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
	runDir := t.TempDir()

	code, _, stderr := runCLI(t, "bench", "compare", "gen", runDir)
	require.Equal(t, runtime.ExitOK, code, stderr)

	code, stdout, stderr := runCLI(t, "bench", "compare", "up",
		"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", runDir)
	require.Equal(t, runtime.ExitOK, code, stderr)
	assert.Equal(t, fmt.Sprintf("up: s3 http://127.0.0.1:%s valkey scard 1000\n", s3Port), stdout)

	code, _, stderr = runCLI(t, "bench", "compare", "down", "--docker", ft.docker, runDir)
	require.Equal(t, runtime.ExitOK, code, stderr)

	stateBytes, err := os.ReadFile(filepath.Join(runDir, "state.json"))
	require.NoError(t, err)
	assert.NotContains(t, string(stateBytes), "cid-test-123")
}

func TestCompareUpDockerFailure(t *testing.T) {
	t.Parallel()
	baseBin := buildFakeToolBin(t)
	ft := newFakeTools(t, baseBin, fakeConfig{DockerFailRun: true})
	runDir := t.TempDir()
	code, _, stderr := runCLI(t, "bench", "compare", "gen", runDir)
	require.Equal(t, runtime.ExitOK, code, stderr)
	code, _, stderr = runCLI(t, "bench", "compare", "up",
		"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", runDir)
	assert.Equal(t, runtime.ExitFailure, code)
	assert.Contains(t, stderr, "docker run vk failed")
}

func TestCompareRelay(t *testing.T) {
	t.Parallel()
	baseBin := buildFakeToolBin(t)
	s3Port := newFakeHealthServer(t)

	for _, kind := range []string{"go", "rust"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			changedMarker := filepath.Join(t.TempDir(), "changed")
			ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port, S3ChangedFile: changedMarker})
			relayBin := filepath.Join(t.TempDir(), "relay-bin")
			require.NoError(t, os.WriteFile(relayBin, []byte("binary"), 0o755))
			procRoot := t.TempDir()
			require.NoError(
				t,
				os.WriteFile(filepath.Join(procRoot, "loadavg"), []byte("0.42 0.30 0.25 1/100 1\n"), 0o600),
			)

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

			runDir := t.TempDir()
			code, _, stderr := runCLI(t, "bench", "compare", "gen", "--api-addr", apiAddr, runDir)
			require.Equal(t, runtime.ExitOK, code, stderr)
			code, _, stderr = runCLI(t, "bench", "compare", "up",
				"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", runDir)
			require.Equal(t, runtime.ExitOK, code, stderr)
			code, stdout, stderr := runCLI(t, "bench", "compare", "relay",
				"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
				"--api-addr", apiAddr, "--proc-root", procRoot,
				"--poll-interval", "0s", "--sample-interval", "1ms",
				"--idle-wait", "0s", "--s3-poll", "0s",
				"--warm-seconds", "0", "--run-seconds", "0",
				runDir, kind, relayBin)
			require.Equal(t, runtime.ExitOK, code, stderr)

			// Verify Python-style progress line and typed JSON key order / values.
			assert.Contains(t, stdout, kind+" a_single_plain 1234 rps {'200': 1000} {}")
			rawJSON, err := os.ReadFile(filepath.Join(runDir, kind+".json"))
			require.NoError(t, err)
			text := string(rawJSON)
			assert.Less(t, strings.Index(text, `"kind"`), strings.Index(text, `"binary_bytes"`))
			assert.Less(t, strings.Index(text, `"binary_bytes"`), strings.Index(text, `"load_start"`))
			assert.Less(t, strings.Index(text, `"load_start"`), strings.Index(text, `"ready_s"`))
			assert.Less(t, strings.Index(text, `"cases"`), strings.Index(text, `"s3_change_s"`))
			assert.Contains(t, text, `"oom": "false"`)
			assert.Contains(t, text, `"load_start": "0.42"`)
			assert.Contains(t, text, `"rps": 1234.5`)

			eqBytes, err := os.ReadFile(filepath.Join(runDir, kind+".equality.json"))
			require.NoError(t, err)
			var recs []map[string]any
			require.NoError(t, json.Unmarshal(eqBytes, &recs))
			// 200 sample requests + 3 * (4 base + 16 If-None-Match + 1 cross) conditional checks.
			assert.Len(t, recs, 263)
			assert.Equal(t, float64(200), recs[0]["status"])
		})
	}
}

func TestCompareRelayNotReady(t *testing.T) {
	t.Parallel()
	baseBin := buildFakeToolBin(t)
	s3Port := newFakeHealthServer(t)
	ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
	relayBin := filepath.Join(t.TempDir(), "relay-bin")
	require.NoError(t, os.WriteFile(relayBin, []byte("binary"), 0o755))

	apiAddr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	runDir := t.TempDir()
	code, _, stderr := runCLI(t, "bench", "compare", "gen", "--api-addr", apiAddr, runDir)
	require.Equal(t, runtime.ExitOK, code, stderr)
	code, _, stderr = runCLI(t, "bench", "compare", "up",
		"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", runDir)
	require.Equal(t, runtime.ExitOK, code, stderr)
	code, stdout, stderr := runCLI(t, "bench", "compare", "relay",
		"--docker", ft.docker, "--aws", ft.aws, "--api-addr", apiAddr,
		"--ready-timeout", "20ms", "--poll-interval", "5ms",
		runDir, "rust", relayBin)
	require.Equal(t, runtime.ExitOK, code, stderr)
	assert.Contains(t, stdout, "not ready in 120 s")
}

func TestTrain(t *testing.T) {
	t.Parallel()
	baseBin := buildFakeToolBin(t)
	s3Port := newFakeHealthServer(t)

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
			t.Parallel()
			ft := newFakeTools(t, baseBin, fakeConfig{
				S3Port:           s3Port,
				TrainCheckWrong:  true,
				LoadgenBadStatus: tc.badStatus,
			})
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
				"--docker", ft.docker, "--aws", ft.aws, "--api-addr", apiAddr,
				"--poll-interval", "5ms", "--health-interval", "0s", "--ready-timeout", "5s",
				runDir, ft.relay, ft.loadgen)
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
	t.Parallel()
	baseBin := buildFakeToolBin(t)
	s3Port := newFakeHealthServer(t)

	setupRun := func(t *testing.T) (string, string, string) {
		t.Helper()
		runDir := t.TempDir()
		procRoot := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(procRoot, "loadavg"), []byte("0.33 0.20 0.10 1/10 1\n"), 0o600))
		apiAddr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
		meta, err := json.Marshal(fakeRelayMeta{Addr: apiAddr, ProcRoot: procRoot})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(runDir, "fake-relay.json"), meta, 0o600))
		return runDir, procRoot, apiAddr
	}

	t.Run("request mode with filter", func(t *testing.T) {
		t.Parallel()
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
		runDir, procRoot, apiAddr := setupRun(t)
		code, stdout, stderr := runCLI(t, "bench", "proving", "request",
			"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
			"--api-addr", apiAddr, "--proc-root", procRoot,
			"--cases", "single_plain,single_enrichment", "--rounds", "1",
			"--poll-interval", "5ms", "--health-interval", "0s", "--ready-timeout", "5s",
			runDir, ft.relay, ft.relay)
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
		t.Parallel()
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
		runDir, procRoot, apiAddr := setupRun(t)
		proxyPort := freePort(t)
		code, stdout, stderr := runCLI(t, "bench", "proving", "public",
			"--docker", ft.docker, "--aws", ft.aws,
			"--api-addr", apiAddr, "--proc-root", procRoot,
			"--proxy-port", strconv.Itoa(proxyPort), "--delay", "0s",
			"--rounds", "1", "--poll-interval", "5ms", "--health-interval", "0s", "--ready-timeout", "5s",
			runDir, ft.relay, ft.relay)
		require.Equal(t, runtime.ExitOK, code, stderr)
		lines := strings.Split(strings.TrimSpace(stdout), "\n")
		assert.Len(t, lines, 4)
		assert.Contains(t, lines[0], "generated 100 sets")
		assert.Contains(t, lines[1], "up: s3 ")
		assert.Contains(t, stdout, `"case":"bulk_8_public_sets"`)
		assert.Contains(t, stdout, `"status_flags_errors":[[200,1,0]]`)
	})

	t.Run("cluster mode", func(t *testing.T) {
		t.Parallel()
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
		runDir, procRoot, apiAddr := setupRun(t)
		ports := fmt.Sprintf("%d,%d,%d", freePort(t), freePort(t), freePort(t))
		code, stdout, stderr := runCLI(t, "bench", "proving", "cluster",
			"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
			"--api-addr", apiAddr, "--proc-root", procRoot,
			"--cluster-ports", ports, "--rounds", "1",
			"--poll-interval", "0s", "--health-interval", "0s", "--ready-timeout", "5s",
			runDir, ft.relay, ft.relay)
		require.Equal(t, runtime.ExitOK, code, stderr)
		lines := strings.Split(strings.TrimSpace(stdout), "\n")
		assert.Len(t, lines, 4)
		assert.Contains(t, lines[0], "generated 100 sets")
		assert.Contains(t, lines[1], "up: s3 ")
		assert.Contains(t, stdout, `"case":"bulk_16_misses_cluster"`)
		assert.Contains(t, stdout, `"nodes":[`)
	})

	t.Run("proxy forwards bytes and stops on cancel without busy polling", func(t *testing.T) {
		t.Parallel()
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
		proxyLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		proxyAddr := proxyLn.Addr().String()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- bench.ServeDelayedProxy(ctx, proxyLn, upLn.Addr().String(), time.Millisecond)
		}()
		var dialer net.Dialer
		conn, err := dialer.DialContext(ctx, "tcp", proxyAddr)
		require.NoError(t, err)
		_, err = conn.Write([]byte("ping"))
		require.NoError(t, err)
		buf := make([]byte, 4)
		_, err = io.ReadFull(conn, buf)
		require.NoError(t, err)
		assert.Equal(t, "ping", string(buf))
		_ = conn.Close()
		cancel()
		assert.NoError(t, <-done)
	})

	t.Run("proxy exits cleanly when upstream closes during flood", func(t *testing.T) {
		t.Parallel()
		var lc net.ListenConfig
		upLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = upLn.Close() }()
		go func() {
			conn, aErr := upLn.Accept()
			if aErr != nil {
				return
			}
			_ = conn.Close()
		}()
		proxyLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		proxyAddr := proxyLn.Addr().String()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- bench.ServeDelayedProxy(ctx, proxyLn, upLn.Addr().String(), 20*time.Millisecond)
		}()
		var dialer net.Dialer
		conn, err := dialer.DialContext(ctx, "tcp", proxyAddr)
		require.NoError(t, err)
		require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
		payload := bytes.Repeat([]byte("a"), 1024)
		sawErr := false
		for range 400 {
			if _, wErr := conn.Write(payload); wErr != nil {
				sawErr = true
				break
			}
		}
		if !sawErr {
			var b [1]byte
			_, rErr := conn.Read(b[:])
			sawErr = rErr != nil
		}
		assert.True(t, sawErr, "expected proxied connection to close after upstream closed")
		_ = conn.Close()
		cancel()
		assert.NoError(t, <-done)
	})
}

func TestDockerStatsAndProcfsEdges(t *testing.T) {
	t.Parallel()
	baseBin := buildFakeToolBin(t)
	s3Port := newFakeHealthServer(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"flags":[]}`))
	}))
	t.Cleanup(srv.Close)
	apiAddr := strings.TrimPrefix(srv.URL, "http://")

	t.Run("stats unit and error parsing", func(t *testing.T) {
		t.Parallel()
		batches := []struct {
			modes []string
			ok    bool
		}{
			{modes: []string{"B", "KiB"}, ok: true},
			{modes: []string{"GiB", "MiB"}, ok: true},
			{modes: []string{"badjson", "badjson"}, ok: false},
			{modes: []string{"badmem", "badmem"}, ok: false},
			{modes: []string{"badunit", "badunit"}, ok: false},
			{modes: []string{"fail", "fail"}, ok: false},
		}
		for i, batch := range batches {
			t.Run(fmt.Sprintf("batch_%d", i), func(t *testing.T) {
				t.Parallel()
				seqFile := filepath.Join(t.TempDir(), "stats.seq")
				ft := newFakeTools(t, baseBin, fakeConfig{
					S3Port:       s3Port,
					LongLogs:     true,
					StatsSeqFile: seqFile,
					StatsModes:   batch.modes,
				})
				runDir := t.TempDir()
				code, _, stderr := runCLI(t, "bench", "compare", "gen", "--api-addr", apiAddr, runDir)
				require.Equal(t, runtime.ExitOK, code, stderr)
				code, _, stderr = runCLI(t, "bench", "compare", "up",
					"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", runDir)
				require.Equal(t, runtime.ExitOK, code, stderr)
				code, stdout, stderr := runCLI(t, "bench", "compare", "relay",
					"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
					"--api-addr", apiAddr, "--proc-root", t.TempDir(),
					"--poll-interval", "0s", "--sample-interval", "1ms",
					"--idle-wait", "0s", "--s3-poll", "0s", "--s3-timeout", "5ms",
					"--warm-seconds", "0", "--run-seconds", "0",
					runDir, "rust", ft.relay)
				if batch.ok {
					require.Equal(t, runtime.ExitOK, code, stderr)
					assert.Contains(t, stdout, `"kind": "rust"`)
					logBytes, err := os.ReadFile(filepath.Join(runDir, "rust.log"))
					require.NoError(t, err)
					assert.LessOrEqual(t, len(logBytes), 8000)
				} else {
					assert.Equal(t, runtime.ExitFailure, code)
				}
			})
		}
	})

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
			t.Parallel()
			ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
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
				"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
				"--api-addr", api, "--proc-root", pRoot,
				"--cases", "single_plain", "--rounds", "1",
				"--poll-interval", "5ms", "--health-interval", "0s", "--ready-timeout", "5s",
				rDir, ft.relay, ft.relay)
			assert.Equal(t, runtime.ExitFailure, c, se)
			assert.Contains(t, se, tc.wantErr)
		})
	}

	t.Run("train truncates relay log tail over 50 lines", func(t *testing.T) {
		t.Parallel()
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
		rDir := t.TempDir()
		api := fmt.Sprintf("127.0.0.1:%d", freePort(t))
		meta, mErr := json.Marshal(fakeRelayMeta{Addr: api, Early: true, LogLines: 60})
		require.NoError(t, mErr)
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "fake-relay.json"), meta, 0o600))
		c, _, se := runCLI(t, "bench", "train",
			"--docker", ft.docker, "--aws", ft.aws, "--api-addr", api,
			"--poll-interval", "5ms", "--health-interval", "0s", "--ready-timeout", "5s",
			rDir, ft.relay, ft.loadgen)
		assert.Equal(t, runtime.ExitFailure, c)
		assert.Contains(t, se, "relay log line 59")
		assert.NotContains(t, se, "relay log line 5\n")
	})

	t.Run("compare report covers pyRepr and jsonValuesEqual edges", func(t *testing.T) {
		t.Parallel()
		runDir := t.TempDir()
		require.NoError(
			t,
			os.WriteFile(
				filepath.Join(runDir, "go.json"),
				[]byte(`{"cases":{"c":{"rps":100,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":1},"errors":{}}}}`),
				0o600,
			),
		)
		require.NoError(
			t,
			os.WriteFile(
				filepath.Join(runDir, "rust.json"),
				[]byte(`{"cases":{"c":{"rps":100,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":1},"errors":{}}}}`),
				0o600,
			),
		)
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
		t.Parallel()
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
		t.Parallel()
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
		var lc net.ListenConfig
		ln, lErr := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, lErr)
		defer func() { _ = ln.Close() }()
		port := ln.Addr().(*net.TCPAddr).Port
		rDir := t.TempDir()
		c, _, se := runCLI(t, "bench", "proving", "public",
			"--docker", ft.docker, "--aws", ft.aws,
			"--proxy-port", strconv.Itoa(port), "--health-interval", "0s",
			rDir, ft.relay, ft.relay)
		assert.Equal(t, runtime.ExitFailure, c)
		assert.Contains(t, se, "listen proxy")
	})

	t.Run("proving request with empty cases runs all", func(t *testing.T) {
		t.Parallel()
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
		rDir := t.TempDir()
		pRoot := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(pRoot, "loadavg"), []byte(""), 0o600))
		api := fmt.Sprintf("127.0.0.1:%d", freePort(t))
		meta, mErr := json.Marshal(fakeRelayMeta{Addr: api, ProcRoot: pRoot})
		require.NoError(t, mErr)
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "fake-relay.json"), meta, 0o600))
		c, so, se := runCLI(t, "bench", "proving", "request",
			"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
			"--api-addr", api, "--proc-root", pRoot,
			"--rounds", "1", "--poll-interval", "5ms", "--health-interval", "0s", "--ready-timeout", "5s",
			rDir, ft.relay, ft.relay)
		require.Equal(t, runtime.ExitOK, c, se)
		assert.Contains(t, so, `"case":"refused_401"`)
		assert.Contains(t, so, `"case":"bulk_20"`)
	})

	t.Run("cluster exec failure returns error", func(t *testing.T) {
		t.Parallel()
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port, DockerFailCluster: true})
		rDir := t.TempDir()
		ports := fmt.Sprintf("%d,%d,%d", freePort(t), freePort(t), freePort(t))
		c, _, se := runCLI(t, "bench", "proving", "cluster",
			"--docker", ft.docker, "--aws", ft.aws,
			"--cluster-ports", ports, "--poll-interval", "0s", "--health-interval", "0s",
			rDir, ft.relay, ft.relay)
		assert.Equal(t, runtime.ExitFailure, c)
		assert.Contains(t, se, "valkey-cli")
	})

	t.Run("proving public counts flag errorCode", func(t *testing.T) {
		t.Parallel()
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port})
		rDir := t.TempDir()
		pRoot := t.TempDir()
		api := fmt.Sprintf("127.0.0.1:%d", freePort(t))
		meta, mErr := json.Marshal(fakeRelayMeta{Addr: api, ProcRoot: pRoot, FlagErr: true})
		require.NoError(t, mErr)
		require.NoError(t, os.WriteFile(filepath.Join(rDir, "fake-relay.json"), meta, 0o600))
		c, so, se := runCLI(t, "bench", "proving", "public",
			"--docker", ft.docker, "--aws", ft.aws,
			"--api-addr", api, "--proc-root", pRoot,
			"--proxy-port", strconv.Itoa(freePort(t)), "--delay", "0s",
			"--rounds", "1", "--poll-interval", "5ms", "--health-interval", "0s", "--ready-timeout", "5s",
			rDir, ft.relay, ft.relay)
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
			name: "compare relay invalid kind",
			setup: func(_ *testing.T, dir string) []string {
				return []string{"bench", "compare", "relay", dir, "zig", "bin"}
			},
			wantCode: runtime.ExitUsage,
			wantErr:  "invalid relay kind",
		},
		{
			name: "compare report missing cases fails",
			setup: func(t *testing.T, dir string) []string {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "go.json"), []byte(`{}`), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "rust.json"), []byte(`{}`), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "go.equality.json"), []byte(`[]`), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "rust.equality.json"), []byte(`[]`), 0o600))
				return []string{"bench", "compare", "report", dir}
			},
			wantCode: runtime.ExitFailure,
			wantErr:  "go.json has no cases",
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
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			code, _, stderr := runCLI(t, tc.setup(t, dir)...)
			assert.Equal(t, tc.wantCode, code, stderr)
			if tc.wantErr != "" {
				assert.Contains(t, stderr, tc.wantErr)
			}
		})
	}
}

func TestCompareGenRefusesExistingIDs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	state := `{"ids":{"vk":"cid-old-1","s3":"cid-old-2"}}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "state.json"), []byte(state), 0o600))
	code, _, stderr := runCLI(t, "bench", "compare", "gen", dir)
	assert.Equal(t, runtime.ExitFailure, code)
	assert.Contains(t, stderr, "s3")
	assert.Contains(t, stderr, "vk")
	assert.Contains(t, stderr, "compare down")

	badDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(badDir, "state.json"), []byte(`{bad`), 0o600))
	code, _, stderr = runCLI(t, "bench", "compare", "gen", badDir)
	assert.Equal(t, runtime.ExitFailure, code)
	assert.Contains(t, stderr, "parse state.json")
}

func TestCompareRelayCleanupErrors(t *testing.T) {
	t.Parallel()
	baseBin := buildFakeToolBin(t)
	s3Port := newFakeHealthServer(t)

	t.Run("deferred rm failure is returned", func(t *testing.T) {
		t.Parallel()
		ft := newFakeTools(t, baseBin, fakeConfig{S3Port: s3Port, DockerFailRM: true})
		dir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "compare", "gen", dir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		code, _, stderr = runCLI(t, "bench", "compare", "up",
			"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", dir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		relayBin := filepath.Join(dir, "fake-bin")
		require.NoError(t, os.WriteFile(relayBin, []byte("x"), 0o700))
		apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer apiSrv.Close()
		code, _, stderr = runCLI(t, "bench", "compare", "relay",
			"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
			"--api-addr", strings.TrimPrefix(apiSrv.URL, "http://"),
			"--ready-timeout", "50ms", "--poll-interval", "0s",
			dir, "rust", relayBin)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "docker rm -f rust")
	})

	t.Run("docker run failure with printed id removes container", func(t *testing.T) {
		t.Parallel()
		logPath := filepath.Join(t.TempDir(), "docker.log")
		ft := newFakeTools(t, baseBin, fakeConfig{
			S3Port:                s3Port,
			DockerLog:             logPath,
			DockerFailRelay:       true,
			DockerFailRelayWithID: true,
		})
		dir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "compare", "gen", dir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		code, _, stderr = runCLI(t, "bench", "compare", "up",
			"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", dir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		relayBin := filepath.Join(dir, "fake-bin")
		require.NoError(t, os.WriteFile(relayBin, []byte("x"), 0o700))
		code, _, stderr = runCLI(t, "bench", "compare", "relay",
			"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
			dir, "rust", relayBin)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "start rust container")
		logBytes, err := os.ReadFile(logPath)
		require.NoError(t, err)
		assert.Contains(t, string(logBytes), "rm -f cid-orphan-999")
	})

	t.Run("docker run failure with printed id reports rm failure", func(t *testing.T) {
		t.Parallel()
		ft := newFakeTools(t, baseBin, fakeConfig{
			S3Port:                s3Port,
			DockerFailRelay:       true,
			DockerFailRelayWithID: true,
			DockerFailRM:          true,
		})
		dir := t.TempDir()
		code, _, stderr := runCLI(t, "bench", "compare", "gen", dir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		code, _, stderr = runCLI(t, "bench", "compare", "up",
			"--docker", ft.docker, "--aws", ft.aws, "--health-interval", "0s", dir)
		require.Equal(t, runtime.ExitOK, code, stderr)
		relayBin := filepath.Join(dir, "fake-bin")
		require.NoError(t, os.WriteFile(relayBin, []byte("x"), 0o700))
		code, _, stderr = runCLI(t, "bench", "compare", "relay",
			"--docker", ft.docker, "--aws", ft.aws, "--loadgen", ft.loadgen,
			dir, "rust", relayBin)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "start rust container")
		assert.Contains(t, stderr, "docker rm -f rust")
	})

	t.Run("go case missing rps returns error", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		goJSON := `{"kind":"go","cases":{"a_single_plain":{"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":5},"errors":{}}}}`
		rsJSON := `{"kind":"rust","cases":{"a_single_plain":{"rps":10,"p50_ms":1.0,"p99_ms":2.0,"codes":{"200":5},"errors":{}}}}`
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go.json"), []byte(goJSON), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "rust.json"), []byte(rsJSON), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "go.equality.json"), []byte(`[]`), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "rust.equality.json"), []byte(`[]`), 0o600))
		code, _, stderr := runCLI(t, "bench", "compare", "report", dir)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "go.json")
		assert.Contains(t, stderr, "rps")
	})
}
