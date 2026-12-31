package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	base := filepath.Base(os.Args[0])
	switch base {
	case "fake-docker":
		os.Exit(runFakeDocker(os.Args[1:]))
	case "fake-aws":
		os.Exit(runFakeAWS(os.Args[1:]))
	case "fake-loadgen":
		os.Exit(runFakeLoadgen(os.Args[1:]))
	case "fake-relay":
		os.Exit(runFakeRelay())
	default:
		_, _ = fmt.Fprintf(os.Stderr, "unknown tool %q\n", base)
		os.Exit(2)
	}
}

func runFakeDocker(args []string) int {
	if len(args) == 0 {
		return 1
	}
	switch args[0] {
	case "run":
		if os.Getenv("FAKE_DOCKER_FAIL_RUN") == "1" {
			_, _ = fmt.Fprintln(os.Stderr, "docker run failed")
			return 1
		}
		if os.Getenv("FAKE_DOCKER_FAIL_RELAY") == "1" &&
			strings.Contains(strings.Join(args, " "), "debian:stable-slim") {
			_, _ = fmt.Fprintln(os.Stderr, "docker relay failed")
			return 1
		}
		_, _ = fmt.Println("cid-test-123")
		return 0
	case "port":
		if os.Getenv("FAKE_DOCKER_FAIL_PORT") == "1" {
			_, _ = fmt.Fprintln(os.Stderr, "port failed")
			return 1
		}
		if os.Getenv("FAKE_DOCKER_FAIL_PORT") == "bad" {
			_, _ = fmt.Println("not-a-host-port")
			return 0
		}
		port := os.Getenv("FAKE_S3_PORT")
		if port == "" {
			port = "8000"
		}
		_, _ = fmt.Printf("127.0.0.1:%s\n", port)
		return 0
	case "exec":
		joined := strings.Join(args, " ")
		if os.Getenv("FAKE_DOCKER_FAIL_EXEC") == "1" {
			_, _ = fmt.Fprintln(os.Stderr, "exec failed")
			return 1
		}
		if os.Getenv("FAKE_DOCKER_FAIL_CLUSTER_EXEC") == "1" && strings.Contains(joined, "--cluster") {
			_, _ = fmt.Fprintln(os.Stderr, "cluster exec failed")
			return 1
		}
		switch {
		case strings.Contains(joined, "SCARD"):
			if os.Getenv("FAKE_DOCKER_FAIL_SCARD") == "1" {
				_, _ = fmt.Fprintln(os.Stderr, "scard failed")
				return 1
			}
			_, _ = fmt.Println("1000")
		case strings.Contains(joined, "CLUSTER INFO"):
			if os.Getenv("FAKE_CLUSTER_NOT_READY") == "1" {
				_, _ = fmt.Println("cluster_state:fail")
			} else {
				_, _ = fmt.Println("cluster_state:ok")
			}
		case strings.Contains(joined, "INFO stats"):
			_, _ = fmt.Print("total_reads_processed:10\ntotal_net_input_bytes:200\n")
		case strings.Contains(joined, "INFO commandstats"):
			_, _ = fmt.Print("cmdstat_smismember:calls=5,usec=10\ncmdstat_info:calls=2,usec=1\n")
		default:
			_, _ = io.Copy(io.Discard, os.Stdin)
		}
		return 0
	case "stats":
		unit := os.Getenv("FAKE_STATS_UNIT")
		if seqFile := os.Getenv("FAKE_STATS_SEQ_FILE"); seqFile != "" {
			modes := []string{"B", "KiB", "MiB", "GiB", "badjson", "badmem", "badunit", "fail"}
			if custom := os.Getenv("FAKE_STATS_MODES"); custom != "" {
				modes = strings.Split(custom, ",")
			}
			data, _ := os.ReadFile(seqFile)
			idx, _ := strconv.Atoi(strings.TrimSpace(string(data)))
			unit = modes[idx%len(modes)]
			_ = os.WriteFile(seqFile, []byte(strconv.Itoa(idx+1)), 0o600)
		}
		if unit == "" {
			unit = "MiB"
		}
		switch unit {
		case "fail":
			_, _ = fmt.Fprintln(os.Stderr, "stats failed")
			return 1
		case "badjson":
			_, _ = fmt.Println("{bad")
		case "badmem":
			_, _ = fmt.Println(`{"MemUsage":"nope / 250MiB","CPUPerc":"1%"}`)
		case "badunit":
			_, _ = fmt.Println(`{"MemUsage":"10TiB / 250MiB","CPUPerc":"1%"}`)
		default:
			_, _ = fmt.Printf(`{"MemUsage":"24.5%s / 250MiB","CPUPerc":"1.25%%"}`+"\n", unit)
		}
		return 0
	case "logs":
		if os.Getenv("FAKE_LONG_LOGS") == "1" {
			_, _ = fmt.Println(strings.Repeat("x", 4200))
			_, _ = fmt.Fprintln(os.Stderr, strings.Repeat("y", 4200))
			return 0
		}
		_, _ = fmt.Println("relay stdout line")
		_, _ = fmt.Fprintln(os.Stderr, "relay stderr line")
		return 0
	case "inspect":
		_, _ = fmt.Println("false")
		return 0
	default:
		return 0
	}
}

func runFakeAWS(args []string) int {
	joined := strings.Join(args, " ")
	if os.Getenv("FAKE_AWS_FAIL") == "1" {
		_, _ = fmt.Fprintln(os.Stderr, "aws failed")
		return 1
	}
	if os.Getenv("FAKE_AWS_FAIL_SYNC") == "1" && strings.Contains(joined, " sync ") {
		_, _ = fmt.Fprintln(os.Stderr, "aws sync failed")
		return 1
	}
	if flagFile := os.Getenv("FAKE_S3_CHANGED_FILE"); flagFile != "" {
		if strings.Contains(joined, " s3 cp ") && strings.Contains(joined, "flags/f005.yaml") {
			_ = os.WriteFile(flagFile, []byte("changed"), 0o600)
		}
	}
	return 0
}

func runFakeLoadgen(args []string) int {
	if len(args) < 5 {
		return 2
	}
	if os.Getenv("FAKE_LOADGEN_FAIL") == "1" {
		_, _ = fmt.Fprintln(os.Stderr, "loadgen failed")
		return 1
	}
	if os.Getenv("FAKE_LOADGEN_BAD_JSON") == "1" {
		_, _ = fmt.Println("{bad")
		return 0
	}
	targetURL := args[0]
	count := 1000
	if len(args) >= 6 {
		if n, err := strconv.Atoi(args[5]); err == nil {
			count = n
		}
	}
	status := "200"
	if badStatus := os.Getenv("FAKE_LOADGEN_BAD_STATUS"); badStatus != "" {
		status = badStatus
	} else {
		switch {
		case strings.HasSuffix(targetURL, "/nope"):
			status = "404"
		case strings.HasSuffix(targetURL, "/flag-00") && os.Getenv("FAKE_TRAIN_CHECK_WRONG") == "1":
			planData, err := os.ReadFile(args[1])
			if err == nil && strings.Contains(string(planData), `"no-such-key"`) {
				status = "401"
			}
		case strings.HasSuffix(targetURL, "/evaluate/flags"):
			planData, err := os.ReadFile(args[1])
			if err == nil && strings.Contains(string(planData), `"etag"`) {
				status = "304"
			}
		}
	}
	out := map[string]any{
		"requests": count,
		"rps":      1234.5,
		"p50_ms":   0.75,
		"p99_ms":   2.50,
		"codes":    map[string]int{status: count},
	}
	data, _ := json.Marshal(out)
	_, _ = fmt.Println(string(data))
	return 0
}

func runFakeRelay() int {
	cfgPath := os.Getenv("SEMAPHORE_CONFIG")
	if cfgPath == "" {
		_, _ = fmt.Fprintln(os.Stderr, "missing SEMAPHORE_CONFIG")
		return 2
	}
	runDir := filepath.Dir(filepath.Dir(cfgPath))
	metaBytes, err := os.ReadFile(filepath.Join(runDir, "fake-relay.json"))
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "missing fake-relay.json:", err)
		return 2
	}
	var meta struct {
		Addr       string `json:"addr"`
		ProcRoot   string `json:"proc_root"`
		ExitCode   int    `json:"exit_code"`
		Early      bool   `json:"early"`
		StatText   string `json:"stat_text"`
		StatusText string `json:"status_text"`
		LogLines   int    `json:"log_lines"`
		FlagErr    bool   `json:"flag_err"`
	}
	if err = json.Unmarshal(metaBytes, &meta); err != nil {
		return 2
	}
	for i := range meta.LogLines {
		_, _ = fmt.Fprintf(os.Stderr, "relay log line %d\n", i)
	}
	if meta.Early {
		_, _ = fmt.Fprintln(os.Stderr, "early relay exit marker")
		return 3
	}
	if meta.ProcRoot != "" {
		pidDir := filepath.Join(meta.ProcRoot, strconv.Itoa(os.Getpid()))
		_ = os.MkdirAll(pidDir, 0o755)
		statLine := meta.StatText
		if statLine == "" {
			statLine = fmt.Sprintf("%d (fake relay) R 1 1 1 0 -1 0 0 0 0 0 100 50 0 0 20 0 1 0 0 0 0\n", os.Getpid())
		}
		statusText := meta.StatusText
		if statusText == "" {
			statusText = "VmRSS:\t2048 kB\nVmHWM:\t4096 kB\n"
		}
		_ = os.WriteFile(filepath.Join(pidDir, "stat"), []byte(statLine), 0o600)
		_ = os.WriteFile(filepath.Join(pidDir, "status"), []byte(statusText), 0o600)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/ofrep/v1/evaluate/flags", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"etag-1"`)
		if meta.FlagErr {
			_, _ = w.Write([]byte(`{"flags":[{"key":"p0-flag","errorCode":"GENERAL"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"flags":[{"key":"p0-flag","value":true}]}`))
	})
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", meta.Addr)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "listen:", err)
		return 2
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sigCh
		_ = srv.Close()
	}()
	_ = srv.Serve(ln)
	return meta.ExitCode
}
