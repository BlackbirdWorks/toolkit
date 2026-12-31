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

type fakeConfig struct {
	DockerLog            string   `json:"docker_log"`
	DockerFailRun        bool     `json:"docker_fail_run"`
	DockerFailRelay       bool     `json:"docker_fail_relay"`
	DockerFailRelayWithID bool     `json:"docker_fail_relay_with_id"`
	DockerFailPort       string   `json:"docker_fail_port"`
	DockerFailExec       bool     `json:"docker_fail_exec"`
	DockerFailCluster    bool     `json:"docker_fail_cluster"`
	DockerFailSCARD      bool     `json:"docker_fail_scard"`
	DockerFailRM         bool     `json:"docker_fail_rm"`
	DockerFailInspect    bool     `json:"docker_fail_inspect"`
	DockerFailPingCount  int      `json:"docker_fail_ping_count"`
	PingSeqFile          string   `json:"ping_seq_file"`
	DockerFailCmdStats   int      `json:"docker_fail_cmd_stats_call"`
	CmdStatsSeqFile      string   `json:"cmd_stats_seq_file"`
	ClusterNotReady      bool     `json:"cluster_not_ready"`
	ClusterFailInfo      bool     `json:"cluster_fail_info"`
	S3Port               string   `json:"s3_port"`
	StatsUnit            string   `json:"stats_unit"`
	StatsSeqFile         string   `json:"stats_seq_file"`
	StatsModes           []string `json:"stats_modes"`
	StatsRaw             string   `json:"stats_raw"`
	StatsZeroCPU         bool     `json:"stats_zero_cpu"`
	IncCmdStats          bool     `json:"inc_cmd_stats"`
	LongLogs             bool     `json:"long_logs"`
	AWSFail              bool     `json:"aws_fail"`
	AWSFailSync          bool     `json:"aws_fail_sync"`
	AWSFailCpChanged     bool     `json:"aws_fail_cp_changed"`
	AWSFailCpRestore     bool     `json:"aws_fail_cp_restore"`
	S3ChangedFile        string   `json:"s3_changed_file"`
	AWSLog               string   `json:"aws_log"`
	LoadgenFail          bool     `json:"loadgen_fail"`
	LoadgenFailWarmup    bool     `json:"loadgen_fail_warmup"`
	LoadgenBadJSON       bool     `json:"loadgen_bad_json"`
	LoadgenBadStatus     string   `json:"loadgen_bad_status"`
	TrainCheckWrong      bool     `json:"train_check_wrong"`
}

func loadConfig() fakeConfig {
	var cfg fakeConfig
	path := filepath.Join(filepath.Dir(os.Args[0]), "faketool.json")
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &cfg)
	}
	return cfg
}

func appendLine(path, line string) {
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = fmt.Fprintln(f, line)
}

func nextSeq(path string) int {
	if path == "" {
		return 0
	}
	data, _ := os.ReadFile(path)
	idx, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	_ = os.WriteFile(path, []byte(strconv.Itoa(idx+1)), 0o600)
	return idx
}

func main() {
	base := filepath.Base(os.Args[0])
	cfg := loadConfig()
	switch base {
	case "fake-docker":
		os.Exit(runFakeDocker(cfg, os.Args[1:]))
	case "fake-aws":
		os.Exit(runFakeAWS(cfg, os.Args[1:]))
	case "fake-loadgen":
		os.Exit(runFakeLoadgen(cfg, os.Args[1:]))
	case "fake-relay":
		os.Exit(runFakeRelay())
	default:
		_, _ = fmt.Fprintf(os.Stderr, "unknown tool %q\n", base)
		os.Exit(2)
	}
}

func runFakeDocker(cfg fakeConfig, args []string) int {
	if len(args) == 0 {
		return 1
	}
	appendLine(cfg.DockerLog, strings.Join(args, " "))
	switch args[0] {
	case "run":
		if cfg.DockerFailRun {
			_, _ = fmt.Fprintln(os.Stderr, "docker run failed")
			return 1
		}
		if cfg.DockerFailRelay && strings.Contains(strings.Join(args, " "), "debian:stable-slim") {
			if cfg.DockerFailRelayWithID {
				_, _ = fmt.Println("cid-orphan-999")
			}
			_, _ = fmt.Fprintln(os.Stderr, "docker relay failed")
			return 1
		}
		_, _ = fmt.Println("cid-test-123")
		return 0
	case "rm":
		if cfg.DockerFailRM {
			_, _ = fmt.Fprintln(os.Stderr, "rm failed")
			return 1
		}
		return 0
	case "port":
		if cfg.DockerFailPort == "1" {
			_, _ = fmt.Fprintln(os.Stderr, "port failed")
			return 1
		}
		if cfg.DockerFailPort == "bad" {
			_, _ = fmt.Println("not-a-host-port")
			return 0
		}
		port := cfg.S3Port
		if port == "" {
			port = "8000"
		}
		_, _ = fmt.Printf("127.0.0.1:%s\n", port)
		return 0
	case "exec":
		joined := strings.Join(args, " ")
		if cfg.DockerFailExec {
			_, _ = fmt.Fprintln(os.Stderr, "exec failed")
			return 1
		}
		if cfg.DockerFailCluster && strings.Contains(joined, "--cluster") {
			_, _ = fmt.Fprintln(os.Stderr, "cluster exec failed")
			return 1
		}
		switch {
		case strings.Contains(joined, " PING"):
			if cfg.DockerFailPingCount > 0 && nextSeq(cfg.PingSeqFile) < cfg.DockerFailPingCount {
				_, _ = fmt.Fprintln(os.Stderr, "connection refused")
				return 1
			}
			_, _ = fmt.Println("PONG")
		case strings.Contains(joined, "SCARD"):
			if cfg.DockerFailSCARD {
				_, _ = fmt.Fprintln(os.Stderr, "scard failed")
				return 1
			}
			_, _ = fmt.Println("1000")
		case strings.Contains(joined, "CLUSTER INFO"):
			if cfg.ClusterNotReady {
				_, _ = fmt.Println("cluster_state:fail")
			} else {
				_, _ = fmt.Println("cluster_state:ok")
			}
		case strings.Contains(joined, "INFO stats"):
			if cfg.ClusterFailInfo {
				_, _ = fmt.Fprintln(os.Stderr, "info stats failed")
				return 1
			}
			_, _ = fmt.Print("total_reads_processed:10\ntotal_net_input_bytes:200\n")
		case strings.Contains(joined, "INFO commandstats"):
			if cfg.DockerFailCmdStats > 0 && nextSeq(cfg.CmdStatsSeqFile)+1 == cfg.DockerFailCmdStats {
				_, _ = fmt.Fprintln(os.Stderr, "commandstats failed")
				return 1
			}
			if cfg.IncCmdStats {
				n := nextSeq(cfg.CmdStatsSeqFile)
				_, _ = fmt.Printf("cmdstat_smismember:calls=%d,usec=10\ncmdstat_sismember:calls=%d,usec=5\n", 10+n, 20+n*2)
			} else {
				_, _ = fmt.Print("cmdstat_smismember:calls=5,usec=10\ncmdstat_info:calls=2,usec=1\n")
			}
		default:
			_, _ = io.Copy(io.Discard, os.Stdin)
		}
		return 0
	case "stats":
		if cfg.StatsRaw != "" {
			_, _ = fmt.Println(cfg.StatsRaw)
			return 0
		}
		unit := cfg.StatsUnit
		if cfg.StatsSeqFile != "" {
			modes := cfg.StatsModes
			if len(modes) == 0 {
				modes = []string{"B", "KiB", "MiB", "GiB", "badjson", "badmem", "badunit", "fail"}
			}
			idx := nextSeq(cfg.StatsSeqFile)
			unit = modes[idx%len(modes)]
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
			cpu := "1.25"
			if cfg.StatsZeroCPU {
				cpu = "0"
			}
			_, _ = fmt.Printf(`{"MemUsage":"24.5%s / 250MiB","CPUPerc":"%s%%"}`+"\n", unit, cpu)
		}
		return 0
	case "logs":
		if cfg.LongLogs {
			_, _ = fmt.Println(strings.Repeat("x", 4200))
			_, _ = fmt.Fprintln(os.Stderr, strings.Repeat("y", 4200))
			return 0
		}
		_, _ = fmt.Println("relay stdout line")
		_, _ = fmt.Fprintln(os.Stderr, "relay stderr line")
		return 0
	case "inspect":
		if cfg.DockerFailInspect {
			_, _ = fmt.Fprintln(os.Stderr, "inspect failed")
			return 1
		}
		_, _ = fmt.Println("false")
		return 0
	default:
		return 0
	}
}

func runFakeAWS(cfg fakeConfig, args []string) int {
	joined := strings.Join(args, " ")
	appendLine(cfg.AWSLog, joined)
	if cfg.AWSFail {
		_, _ = fmt.Fprintln(os.Stderr, "aws failed")
		return 1
	}
	if cfg.AWSFailSync && strings.Contains(joined, " sync ") {
		_, _ = fmt.Fprintln(os.Stderr, "aws sync failed")
		return 1
	}
	if strings.Contains(joined, " s3 cp ") {
		if cfg.AWSFailCpChanged && strings.Contains(joined, "changed.yaml") {
			_, _ = fmt.Fprintln(os.Stderr, "aws cp changed failed")
			return 1
		}
		if cfg.AWSFailCpRestore && strings.Contains(joined, "data/flags/f005.yaml") {
			_, _ = fmt.Fprintln(os.Stderr, "aws cp restore failed")
			return 1
		}
		if cfg.S3ChangedFile != "" && strings.Contains(joined, "flags/f005.yaml") {
			_ = os.WriteFile(cfg.S3ChangedFile, []byte("changed"), 0o600)
		}
	}
	return 0
}

func runFakeLoadgen(cfg fakeConfig, args []string) int {
	if len(args) < 5 {
		return 2
	}
	if cfg.LoadgenFail {
		_, _ = fmt.Fprintln(os.Stderr, "loadgen failed")
		return 1
	}
	if cfg.LoadgenFailWarmup && len(args) == 5 && args[4] != "0" {
		_, _ = fmt.Fprintln(os.Stderr, "warmup loadgen failed")
		return 1
	}
	if cfg.LoadgenBadJSON {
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
	if cfg.LoadgenBadStatus != "" {
		status = cfg.LoadgenBadStatus
	} else {
		switch {
		case strings.HasSuffix(targetURL, "/nope"):
			status = "404"
		case strings.HasSuffix(targetURL, "/flag-00") && cfg.TrainCheckWrong:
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
