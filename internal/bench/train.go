package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/blackbirdworks/toolkit/internal/runtime"
)

type trainRow struct {
	label    string
	path     string
	which    string
	rows     string
	withETag bool
	count    int
	status   int
}

func trainMix() []trainRow {
	const one = "/flags/"
	const bulk = "/flags"
	return []trainRow{
		{"single plain", one + "flag-00", "keyed", "plain", false, 20000, 200},
		{"single targeting", one + "flag-16", "keyed", "plain", false, 20000, 200},
		{"single percentage", one + "flag-18", "keyed", "plain", false, 10000, 200},
		{"single Valkey segment", one + "flag-19", "keyed", "segment", false, 20000, 200},
		{"bulk with a Valkey segment", bulk, "keyed", "segment", false, 5000, 200},
		{"bulk If-None-Match hit", bulk, "keyed", "segment", true, 5000, 304},
		{"public single", one + "public-00", "none", "plain", false, 5000, 200},
		{"public bulk, no segments", bulk, "none", "plain", false, 2000, 200},
		{"wrong key", one + "flag-00", "wrong", "plain", false, 1000, 401},
		{"unknown flag", one + "nope", "keyed", "plain", false, 1000, 404},
	}
}

func addPublicSet(runDir string) error {
	var flags strings.Builder
	for i := range defaultPubFlgs {
		fmt.Fprintf(
			&flags,
			"public-%02d:\n  variations: {enabled: true, disabled: false}\n"+
				"  defaultRule: {name: default, variation: enabled}\n",
			i,
		)
	}
	return writeFiles([][2]string{
		{filepath.Join(runDir, "data/sets", "public.yaml"), "public: true\nflags:\n  - key: flags/public.yaml\n"},
		{filepath.Join(runDir, "data/flags", "public.yaml"), flags.String()},
	})
}

func writeTrainPlan(
	ctx context.Context,
	runDir string,
	keys []string,
	which string,
	rows []map[string]any,
	withETag bool,
	opts Options,
) (string, error) {
	path := filepath.Join(runDir, "plan.jsonl")
	wrongKey := strings.Join([]string{"no", "such", "key"}, "-")
	limit := len(rows)
	if withETag {
		limit = 200
	}
	items := make([]any, 0, limit)
	var g errGuard
	for i := range limit {
		var key string
		switch which {
		case "keyed":
			key = keys[i%len(keys)]
		case "none":
			key = ""
		default:
			key = wrongKey
		}
		bodyObj := rows[i%len(rows)]
		bodyBytes := guardVal(&g, func() ([]byte, error) { return json.Marshal(bodyObj) })
		item := map[string]any{"key": key, "body": string(bodyBytes)}
		if withETag {
			resp := guardVal(&g, func() (httpResponse, error) {
				return httpDoJSON(ctx, opts.APIAddr, http.MethodPost, "/ofrep/v1/evaluate/flags", key, bodyObj, nil)
			})
			item["etag"] = resp.headers["etag"]
		}
		items = append(items, item)
	}
	g.run(func() error { return writeJSONL(path, items) })
	if g.err != nil {
		return "", g.err
	}
	return path, nil
}

func tailLog(stderr io.Writer, path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > 50 {
		lines = lines[len(lines)-50:]
	}
	_, _ = fmt.Fprint(stderr, "--- last lines of relay.log ---\n")
	if len(lines) > 0 {
		_, _ = fmt.Fprintln(stderr, strings.Join(lines, "\n"))
	}
}

func driveTrain(rt *runtime.Runtime, runDir, loadgen string, opts Options) error {
	var g errGuard
	keys := guardVal(&g, func() ([]string, error) { return readKeys(runDir) })
	contexts := make(map[string][]map[string]any, 2)
	for _, kind := range []string{"plain", "segment"} {
		contexts[kind] = guardVal(&g, func() ([]map[string]any, error) {
			return readJSONLLines(filepath.Join(runDir, "body-"+kind+".jsonl"))
		})
	}
	if g.err != nil {
		return g.err
	}
	for _, row := range trainMix() {
		plan := guardVal(&g, func() (string, error) {
			return writeTrainPlan(rt.Ctx, runDir, keys, row.which, contexts[row.rows], row.withETag, opts)
		})
		targetURL := fmt.Sprintf("http://%s/ofrep/v1/evaluate%s", opts.APIAddr, row.path)
		out := guardVal(&g, func() (string, error) {
			so, se, lErr := runCapture(rt.Ctx, loadgen,
				[]string{targetURL, plan, strconv.Itoa(opts.Conc), "0", "300", strconv.Itoa(row.count)}, nil, nil)
			if lErr != nil {
				return "", fmt.Errorf("%s: loadgen failed: %w: %s", row.label, lErr, strings.TrimSpace(se))
			}
			return so, nil
		})
		if g.err != nil {
			return g.err
		}
		var decoded struct {
			Codes map[string]int `json:"codes"`
			RPS   float64        `json:"rps"`
			P50   float64        `json:"p50_ms"`
			P99   float64        `json:"p99_ms"`
		}
		if err := json.Unmarshal([]byte(out), &decoded); err != nil {
			return fmt.Errorf("%s: parse loadgen output: %w", row.label, err)
		}
		wantKey := strconv.Itoa(row.status)
		if len(decoded.Codes) != 1 || decoded.Codes[wantKey] != row.count {
			return fmt.Errorf("%s: want %d answers %d, got %s",
				row.label, row.count, row.status, formatIntMap(decoded.Codes))
		}
		if _, err := fmt.Fprintf(rt.Stdout, "%s: %d x %d, %.0f req/s, p50 %.2f ms, p99 %.2f ms\n",
			row.label, row.count, row.status, math.RoundToEven(decoded.RPS), decoded.P50, decoded.P99); err != nil {
			return err
		}
	}
	return nil
}

func formatIntMap(m map[string]int) string {
	obj := &orderedObj{vals: make(map[string]any, len(m))}
	for k, v := range m {
		obj.keys = append(obj.keys, k)
		obj.vals[k] = v
	}
	return pyRepr(obj)
}

func runTrain(rt *runtime.Runtime, runDir, binary, loadgen string, opts Options) error {
	var g errGuard
	g.run(func() error { return runCompareGen(rt, runDir, opts) })
	g.run(func() error { return addPublicSet(runDir) })
	g.run(func() error { return runCompareUp(rt, runDir, opts) })
	if g.err != nil {
		return g.err
	}
	defer func() {
		_ = runCompareDown(rt, runDir, opts)
	}()

	cfgDir := guardVal(&g, func() (string, error) { return filepath.Abs(filepath.Join(runDir, "cfg")) })
	g.run(func() error { return copyFile(filepath.Join(runDir, "cred"), filepath.Join(cfgDir, "cred"), 0o600) })
	st := guardVal(&g, func() (runState, error) { return loadState(runDir) })
	tmpl := guardVal(&g, func() ([]byte, error) { return os.ReadFile(filepath.Join(runDir, "bootstrap.tmpl.yaml")) })
	boot := strings.ReplaceAll(string(tmpl), "ENDPOINT", st.Endpoint)
	boot = strings.ReplaceAll(boot, "/cfg/", cfgDir+"/")
	g.run(func() error { return writeFileString(filepath.Join(cfgDir, "bootstrap.yaml"), boot) })
	absBin := guardVal(&g, func() (string, error) { return filepath.Abs(binary) })
	logPath := filepath.Join(runDir, "relay.log")
	logFile := guardVal(&g, func() (*os.File, error) { return os.Create(logPath) })
	if g.err != nil {
		return g.err
	}
	cmd := exec.CommandContext(rt.Ctx, absBin)
	cmd.Env = envList("SEMAPHORE_CONFIG=" + filepath.Join(cfgDir, "bootstrap.yaml"))
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return fmt.Errorf("start relay: %w", err)
	}
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	trained := false
	defer func() {
		_ = logFile.Close()
		if !trained {
			tailLog(rt.Stderr, logPath)
		}
	}()
	alive := func() bool {
		select {
		case <-done:
			return false
		default:
			return true
		}
	}
	stopRelay := func() {
		if alive() {
			_ = cmd.Process.Kill()
			<-done
		}
	}
	if _, ok := waitReady(rt.Ctx, opts.APIAddr, opts, time.Now(), alive); !ok {
		stopRelay()
		return fmt.Errorf("the relay did not get ready")
	}
	if err := driveTrain(rt, runDir, loadgen, opts); err != nil {
		stopRelay()
		return err
	}
	_ = sendTerm(cmd.Process)
	select {
	case <-done:
		if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				return fmt.Errorf("the relay ended with %d", exitErr.ExitCode())
			}
			return fmt.Errorf("the relay failed: %w", waitErr)
		}
		trained = true
		return nil
	case <-time.After(90 * time.Second):
		stopRelay()
		return fmt.Errorf("the relay did not exit within 90s after SIGTERM")
	}
}
