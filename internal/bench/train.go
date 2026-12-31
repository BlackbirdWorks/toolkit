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
	goruntime "runtime"
	"strconv"
	"strings"
	"time"

	"github.com/blackbirdworks/toolkit/internal/proc"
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
	if which == "keyed" {
		if err := requireMinKeys(keys, 1, "writeTrainPlan"); err != nil {
			return "", err
		}
	}
	if len(rows) == 0 {
		return "", errors.New("writeTrainPlan: no context rows")
	}
	path := filepath.Join(runDir, "plan.jsonl")
	wrongKey := strings.Join([]string{"no", "such", "key"}, "-")
	limit := len(rows)
	if withETag {
		limit = 200
	}
	items := make([]any, 0, limit)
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
		bodyBytes, err := json.Marshal(bodyObj)
		if err != nil {
			return "", err
		}
		item := map[string]any{"key": key, "body": string(bodyBytes)}
		if withETag {
			resp, hErr := httpDoJSON(ctx, opts.APIAddr, http.MethodPost, "/ofrep/v1/evaluate/flags", key, bodyObj, nil)
			if hErr != nil {
				return "", hErr
			}
			item["etag"] = resp.headers["etag"]
		}
		items = append(items, item)
	}
	if err := writeJSONL(path, items); err != nil {
		return "", err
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
	keys, err := readKeys(runDir)
	if err != nil {
		return err
	}
	contexts := make(map[string][]map[string]any, 2)
	for _, kind := range []string{"plain", "segment"} {
		rows, rErr := readJSONLLines(filepath.Join(runDir, "body-"+kind+".jsonl"))
		if rErr != nil {
			return rErr
		}
		contexts[kind] = rows
	}
	for _, row := range trainMix() {
		plan, pErr := writeTrainPlan(rt.Ctx, runDir, keys, row.which, contexts[row.rows], row.withETag, opts)
		if pErr != nil {
			return pErr
		}
		targetURL := fmt.Sprintf("http://%s/ofrep/v1/evaluate%s", opts.APIAddr, row.path)
		out, se, lErr := runCapture(rt.Ctx, loadgen,
			[]string{targetURL, plan, strconv.Itoa(opts.Conc), "0", "300", strconv.Itoa(row.count)}, nil, nil)
		if lErr != nil {
			return fmt.Errorf("%s: loadgen failed: %w: %s", row.label, lErr, strings.TrimSpace(se))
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
				row.label, row.count, row.status, formatCodeMap(decoded.Codes))
		}
		if _, err := fmt.Fprintf(rt.Stdout, "%s: %d x %d, %.0f req/s, p50 %.2f ms, p99 %.2f ms\n",
			row.label, row.count, row.status, math.RoundToEven(decoded.RPS), decoded.P50, decoded.P99); err != nil {
			return err
		}
	}
	return nil
}

func runTrain(rt *runtime.Runtime, runDir, binary, loadgen string, opts Options) (retErr error) {
	if goruntime.GOOS == "windows" {
		return errors.New("bench train requires Unix SIGTERM for graceful relay shutdown and profile flushing")
	}
	if err := runCompareGen(rt, runDir, opts); err != nil {
		return err
	}
	if err := addPublicSet(runDir); err != nil {
		return err
	}
	defer func() {
		if downErr := runCompareDown(rt, runDir, opts); downErr != nil {
			retErr = errors.Join(retErr, downErr)
		}
	}()
	if err := runCompareUp(rt, runDir, opts); err != nil {
		return err
	}

	cfgDir, err := filepath.Abs(filepath.Join(runDir, "cfg"))
	if err != nil {
		return err
	}
	if err = runtime.CopyFile(filepath.Join(runDir, "cred"), filepath.Join(cfgDir, "cred"), 0o600); err != nil {
		return err
	}
	st, err := loadState(runDir)
	if err != nil {
		return err
	}
	tmpl, err := os.ReadFile(filepath.Join(runDir, "bootstrap.tmpl.yaml"))
	if err != nil {
		return err
	}
	boot := strings.ReplaceAll(string(tmpl), "ENDPOINT", st.Endpoint)
	boot = strings.ReplaceAll(boot, "/cfg/", cfgDir+"/")
	if err = writeFileString(filepath.Join(cfgDir, "bootstrap.yaml"), boot); err != nil {
		return err
	}
	absBin, err := filepath.Abs(binary)
	if err != nil {
		return err
	}
	logPath := filepath.Join(runDir, "relay.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		return err
	}
	cmd := proc.Command(rt.Ctx, absBin)
	cmd.Reap = true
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
