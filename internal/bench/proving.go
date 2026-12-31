package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/blackbirdworks/toolkit/internal/runtime"
)

const lruConfig = "lru: {ttl: 30s, negativeTtl: 5s, maxEntries: 10000, shards: 16, hold: false}"

func segmentFile(names []string) string {
	var b strings.Builder
	b.WriteString("apiVersion: semaphore/v1\nkind: Segments\nsegments:\n")
	for _, n := range names {
		fmt.Fprintf(&b, "  - {name: %s, connection: v, mode: lookup, layout: set, %s}\n", n, lruConfig)
	}
	return b.String()
}

type nativeRelay struct {
	runDir  string
	binary  string
	config  string
	opts    Options
	cmd     *exec.Cmd
	log     *os.File
	done    chan struct{}
	waitErr error
}

func startNativeRelay(ctx context.Context, runDir, binary, config string, opts Options) (*nativeRelay, error) {
	logFile, err := os.Create(filepath.Join(runDir, "relay.log"))
	if err != nil {
		return nil, fmt.Errorf("create relay.log: %w", err)
	}
	cmd := exec.CommandContext(ctx, binary)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"SEMAPHORE_CONFIG=" + filepath.Join(runDir, config),
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("start relay %s: %w", binary, err)
	}
	nr := &nativeRelay{
		runDir: runDir,
		binary: binary,
		config: config,
		opts:   opts,
		cmd:    cmd,
		log:    logFile,
		done:   make(chan struct{}),
	}
	go func() {
		nr.waitErr = cmd.Wait()
		close(nr.done)
	}()
	alive := func() bool {
		select {
		case <-nr.done:
			return false
		default:
			return true
		}
	}
	if _, ok := waitReady(ctx, opts.APIAddr, opts, time.Now(), alive); !ok {
		_ = nr.close()
		return nil, errors.New("relay not ready")
	}
	return nr, nil
}

func (r *nativeRelay) pid() int {
	return r.cmd.Process.Pid
}

func (r *nativeRelay) close() error {
	_ = sendTerm(r.cmd.Process)
	select {
	case <-r.done:
	case <-time.After(30 * time.Second):
		_ = r.cmd.Process.Kill()
		<-r.done
	}
	return r.log.Close()
}

func configureProving(runDir string, valkeyAddrs []string) error {
	var g errGuard
	st := guardVal(&g, func() (runState, error) { return loadState(runDir) })
	tmpl := guardVal(&g, func() ([]byte, error) { return os.ReadFile(filepath.Join(runDir, "bootstrap.tmpl.yaml")) })
	absCred := guardVal(&g, func() (string, error) { return filepath.Abs(filepath.Join(runDir, "cred")) })
	addrsJSON := guardVal(&g, func() ([]byte, error) { return json.Marshal(valkeyAddrs) })
	if g.err != nil {
		return g.err
	}
	text := strings.ReplaceAll(string(tmpl), "ENDPOINT", st.Endpoint)
	text = strings.ReplaceAll(text, "/cfg/cred", absCred)
	re := regexp.MustCompile(`  v: \{type: valkey.*\}\n`)
	text = re.ReplaceAllString(text, fmt.Sprintf("  v: {type: valkey, addresses: %s}\n", string(addrsJSON)))
	return writeFileString(filepath.Join(runDir, "cfg/bootstrap.yaml"), text)
}

func uploadProvingData(rt *runtime.Runtime, runDir string, opts Options) error {
	st, err := loadState(runDir)
	if err != nil {
		return err
	}
	cred, err := readCred(runDir)
	if err != nil {
		return err
	}
	_, stderr, err := runCapture(rt.Ctx, opts.AWS,
		[]string{"--endpoint-url", st.Endpoint, "s3", "sync", filepath.Join(runDir, "data"),
			"s3://" + defaultBucket, "--delete", "--only-show-errors"}, awsEnv(cred), nil)
	if err != nil {
		return fmt.Errorf("aws s3 sync: %w: %s", err, strings.TrimSpace(stderr))
	}
	return nil
}

func runLoadCount(ctx context.Context, opts Options, targetURL, planPath string, requests int) (map[string]any, error) {
	out, stderr, err := runCapture(ctx, opts.Loadgen,
		[]string{targetURL, planPath, strconv.Itoa(opts.Conc), "0", "300", strconv.Itoa(requests)}, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("loadgen %s: %w: %s", targetURL, err, strings.TrimSpace(stderr))
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		return nil, fmt.Errorf("parse loadgen output: %w", err)
	}
	return res, nil
}

func measureCPUAndRSS(
	opts Options,
	pid int,
	run func() (map[string]any, error),
) (map[string]any, error) {
	var g errGuard
	before := guardVal(&g, func() (float64, error) { return readCPUSeconds(opts.ProcRoot, pid, opts.ClkTck) })
	res := guardVal(&g, run)
	after := guardVal(&g, func() (float64, error) { return readCPUSeconds(opts.ProcRoot, pid, opts.ClkTck) })
	var vmRSS, vmHWM float64
	g.run(func() error {
		var rErr error
		vmRSS, vmHWM, rErr = readRSSMiB(opts.ProcRoot, pid)
		return rErr
	})
	if g.err != nil {
		return nil, g.err
	}
	used := after - before
	reqs, _ := asFloat(res["requests"])
	res["cpu_s"] = math.RoundToEven(used*100) / 100
	if reqs > 0 {
		res["cpu_us_per_request"] = math.RoundToEven((used/reqs*1e6)*100) / 100
	}
	res["VmRSS"] = vmRSS
	res["VmHWM"] = vmHWM
	return res, nil
}

func runProvingRounds(
	rt *runtime.Runtime,
	runDir, before, after, config string,
	opts Options,
	measure func(relay *nativeRelay, round int, label string) error,
) error {
	for round := 1; round <= opts.Rounds; round++ {
		for _, pair := range []struct {
			label  string
			binary string
		}{{"before", before}, {"after", after}} {
			relay, err := startNativeRelay(rt.Ctx, runDir, pair.binary, config, opts)
			if err != nil {
				return err
			}
			mErr := measure(relay, round, pair.label)
			_ = relay.close()
			if mErr != nil {
				return mErr
			}
		}
	}
	return nil
}

func measureWithCPU(
	ctx context.Context,
	opts Options,
	pid int,
	targetURL, planPath, warmPlan string,
	warm, requests int,
) (map[string]any, error) {
	if _, err := runLoadCount(ctx, opts, targetURL, warmPlan, warm); err != nil {
		return nil, err
	}
	return measureCPUAndRSS(opts, pid, func() (map[string]any, error) {
		return runLoadCount(ctx, opts, targetURL, planPath, requests)
	})
}

func emitProvingRow(rt *runtime.Runtime, out io.Writer, opts Options, row map[string]any) error {
	if la, err := readLoadAvg(opts.ProcRoot); err == nil {
		row["load1"] = la
	}
	data, err := json.Marshal(row)
	if err != nil {
		return err
	}
	line := make([]byte, len(data)+1)
	copy(line, data)
	line[len(data)] = '\n'
	if _, err = out.Write(line); err != nil {
		return err
	}
	_, err = rt.Stdout.Write(line)
	return err
}

func runProving(
	rt *runtime.Runtime,
	mode, runDir, before, after string,
	opts Options,
	fn func(runDir, before, after string, out io.Writer) error,
) error {
	var g errGuard
	absBefore := guardVal(&g, func() (string, error) { return filepath.Abs(before) })
	absAfter := guardVal(&g, func() (string, error) { return filepath.Abs(after) })
	g.run(func() error { return runCompareGen(rt, runDir, opts) })
	g.run(func() error { return runCompareUp(rt, runDir, opts) })
	if g.err != nil {
		return g.err
	}
	defer func() {
		_ = runCompareDown(rt, runDir, opts)
	}()

	outFile, err := os.OpenFile(filepath.Join(runDir, mode+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open %s.jsonl: %w", mode, err)
	}
	defer func() { _ = outFile.Close() }()
	return fn(runDir, absBefore, absAfter, outFile)
}

type provingCase struct {
	name     string
	url      string
	planPath string
	count    int
}

func runProvingRequest(
	rt *runtime.Runtime,
	runDir, before, after, casesFilter string,
	out io.Writer,
	opts Options,
) error {
	var g errGuard
	keys := guardVal(&g, func() ([]string, error) { return readKeys(runDir) })
	segs := make([][2]string, defaultSets)
	for i := range defaultSets {
		n := setName(i)
		segs[i] = [2]string{
			filepath.Join(runDir, "data/segs", "g"+n+".yaml"),
			segmentFile([]string{"seg-" + n}),
		}
	}
	g.run(func() error { return writeFiles(segs) })
	g.run(func() error { return uploadProvingData(rt, runDir, opts) })
	g.run(func() error { return configureProving(runDir, []string{fmt.Sprintf("127.0.0.1:%d", opts.ValkeyPort)}) })
	baseBoot := guardVal(&g, func() ([]byte, error) { return os.ReadFile(filepath.Join(runDir, "cfg/bootstrap.yaml")) })
	var enriched strings.Builder
	enriched.Write(baseBoot)
	enriched.WriteString("evaluation:\n  contextEnrichment:\n")
	for i := range 8 {
		fmt.Fprintf(&enriched, "    enriched%d: value-%d\n", i, i)
	}
	g.run(func() error { return writeFileString(filepath.Join(runDir, "cfg/enriched.yaml"), enriched.String()) })
	plain := guardVal(
		&g,
		func() ([]map[string]any, error) { return readJSONLLines(filepath.Join(runDir, "body-plain.jsonl")) },
	)
	seg := guardVal(
		&g,
		func() ([]map[string]any, error) { return readJSONLLines(filepath.Join(runDir, "body-segment.jsonl")) },
	)
	badKey := guardVal(&g, newUUIDv4)
	if g.err != nil {
		return g.err
	}
	baseURL := "http://" + opts.APIAddr + "/ofrep/v1/evaluate/flags"
	planSpecs := []struct {
		name string
		rows []map[string]any
		keys []string
	}{
		{"plain", seg, keys},
		{"seg", seg, keys},
		{"tgt", plain, keys},
		{"pct", plain, keys},
		{"bad", plain, []string{badKey}},
		{"bulk", seg, keys},
		{"enriched", seg, keys},
	}
	plans := make(map[string]string, len(planSpecs))
	for _, spec := range planSpecs {
		plans[spec.name] = guardVal(&g, func() (string, error) {
			return writePlan(rt.Ctx, runDir, "req", spec.keys, spec.name, spec.rows, opts, false, 0)
		})
	}
	if g.err != nil {
		return g.err
	}
	groups := []struct {
		config string
		cases  []provingCase
	}{
		{
			config: "cfg/bootstrap.yaml",
			cases: []provingCase{
				{"single_plain", baseURL + "/flag-00", plans["plain"], 300000},
				{"single_segment_term", baseURL + "/flag-19", plans["seg"], 300000},
				{"single_targeting", baseURL + "/flag-16", plans["tgt"], 300000},
				{"single_percentage", baseURL + "/flag-18", plans["pct"], 300000},
				{"refused_401", baseURL + "/flag-00", plans["bad"], 300000},
				{"bulk_20", baseURL, plans["bulk"], 100000},
			},
		},
		{
			config: "cfg/enriched.yaml",
			cases:  []provingCase{{"single_enrichment", baseURL + "/flag-00", plans["enriched"], 300000}},
		},
	}
	wanted := parseCaseFilter(casesFilter)
	for _, g := range groups {
		chosen := filterCases(g.cases, wanted)
		if len(chosen) == 0 {
			continue
		}
		if err := runProvingRounds(rt, runDir, before, after, g.config, opts,
			func(relay *nativeRelay, round int, label string) error {
				for _, c := range chosen {
					res, mErr := measureWithCPU(
						rt.Ctx, opts, relay.pid(), c.url, c.planPath, c.planPath, 30000, c.count)
					if mErr != nil {
						return mErr
					}
					res["case"] = c.name
					res["round"] = round
					res["build"] = label
					if eErr := emitProvingRow(rt, out, opts, res); eErr != nil {
						return eErr
					}
				}
				return nil
			}); err != nil {
			return err
		}
	}
	return nil
}

func parseCaseFilter(raw string) map[string]struct{} {
	wanted := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			wanted[trimmed] = struct{}{}
		}
	}
	return wanted
}

func filterCases(cases []provingCase, wanted map[string]struct{}) []provingCase {
	if len(wanted) == 0 {
		return cases
	}
	out := make([]provingCase, 0, len(cases))
	for _, c := range cases {
		if _, ok := wanted[c.name]; ok {
			out = append(out, c)
		}
	}
	return out
}

func runDelayedProxy(ctx context.Context, opts Options) error {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", opts.ProxyPort))
	if err != nil {
		return fmt.Errorf("listen proxy on %d: %w", opts.ProxyPort, err)
	}
	return serveDelayedProxy(ctx, ln, fmt.Sprintf("127.0.0.1:%d", opts.ValkeyPort), opts.Delay)
}

func serveDelayedProxy(ctx context.Context, ln net.Listener, upstreamAddr string, delay time.Duration) error {
	defer func() { _ = ln.Close() }()
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		client, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go handleProxyConn(ctx, client, upstreamAddr, delay)
	}
}

func handleProxyConn(ctx context.Context, client net.Conn, upstreamAddr string, delay time.Duration) {
	defer func() { _ = client.Close() }()
	var dialer net.Dialer
	upstream, err := dialer.DialContext(ctx, "tcp", upstreamAddr)
	if err != nil {
		return
	}
	defer func() { _ = upstream.Close() }()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		delayedCopy(client, upstream, delay)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
	}()
	wg.Wait()
}

type delayedChunk struct {
	due  time.Time
	data []byte
}

func delayedCopy(src net.Conn, dst net.Conn, delay time.Duration) {
	queue := make(chan delayedChunk, 256)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for item := range queue {
			if wait := time.Until(item.due); wait > 0 {
				timer := time.NewTimer(wait)
				<-timer.C
			}
			if _, err := dst.Write(item.data); err != nil {
				return
			}
		}
	}()
	buf := make([]byte, 65536)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			queue <- delayedChunk{due: time.Now().Add(delay), data: chunk}
		}
		if err != nil {
			break
		}
	}
	close(queue)
	<-done
	_ = dst.Close()
}

func sendBulks(ctx context.Context, apiAddr string, count int, tag string) (map[string]any, error) {
	client := &http.Client{Timeout: 30 * time.Second}
	times := make([]float64, 0, count)
	seen := make(map[[3]int]struct{})
	target := "http://" + apiAddr + "/ofrep/v1/evaluate/flags"
	var g errGuard
	for i := range count {
		ctxPayload := map[string]any{"context": map[string]any{"targetingKey": fmt.Sprintf("%s-%d", tag, i)}}
		payload := guardVal(&g, func() ([]byte, error) { return json.Marshal(ctxPayload) })
		req := guardVal(&g, func() (*http.Request, error) {
			r, rErr := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
			if rErr != nil {
				return nil, rErr
			}
			r.Header.Set("Content-Type", "application/json")
			return r, nil
		})
		t0 := time.Now()
		resp := guardVal(&g, func() (*http.Response, error) { return client.Do(req) })
		data := guardVal(&g, func() ([]byte, error) {
			defer func() { _ = resp.Body.Close() }()
			return io.ReadAll(resp.Body)
		})
		if g.err != nil {
			return nil, g.err
		}
		times = append(times, time.Since(t0).Seconds()*1000)
		var decoded struct {
			Flags []map[string]any `json:"flags"`
		}
		_ = json.Unmarshal(data, &decoded)
		errCount := 0
		for _, f := range decoded.Flags {
			if _, hasErr := f["errorCode"]; hasErr {
				errCount++
			}
		}
		seen[[3]int{resp.StatusCode, len(decoded.Flags), errCount}] = struct{}{}
	}
	sort.Float64s(times)
	pick := func(q float64) float64 {
		idx := int(float64(len(times)-1) * q)
		return math.RoundToEven(times[idx]*100) / 100
	}
	sum := 0.0
	for _, t := range times {
		sum += t
	}
	tuples := make([][3]int, 0, len(seen))
	for k := range seen {
		tuples = append(tuples, k)
	}
	sort.Slice(tuples, func(i, j int) bool {
		if tuples[i][0] != tuples[j][0] {
			return tuples[i][0] < tuples[j][0]
		}
		if tuples[i][1] != tuples[j][1] {
			return tuples[i][1] < tuples[j][1]
		}
		return tuples[i][2] < tuples[j][2]
	})
	return map[string]any{
		"requests":            count,
		"p50_ms":              pick(0.5),
		"p99_ms":              pick(0.99),
		"mean_ms":             math.RoundToEven((sum/float64(count))*100) / 100,
		"status_flags_errors": tuples,
	}, nil
}

func runProvingPublic(
	rt *runtime.Runtime,
	runDir, before, after string,
	out io.Writer,
	opts Options,
) error {
	var g errGuard
	_ = os.RemoveAll(filepath.Join(runDir, "data"))
	for i := range defaultSetsPub {
		p := fmt.Sprintf("p%d", i)
		segName := fmt.Sprintf("seg-p%d", i)
		setText := fmt.Sprintf(
			"public: true\nflags:\n  - key: flags/%s.yaml\nsegments:\n  - key: segs/%s.yaml\n", p, p)
		flagText := fmt.Sprintf(
			"%s-flag:\n  variations: {enabled: true, disabled: false}\n  targeting:\n"+
				"    - {name: beta, query: 'targetingKey in segment(\"%s\")', variation: enabled}\n"+
				"  defaultRule: {name: default, variation: disabled}\n", p, segName)
		g.run(func() error {
			return writeFiles([][2]string{
				{filepath.Join(runDir, "data/sets", p+".yaml"), setText},
				{filepath.Join(runDir, "data/flags", p+".yaml"), flagText},
				{filepath.Join(runDir, "data/segs", p+".yaml"), segmentFile([]string{segName})},
			})
		})
	}
	g.run(func() error { return uploadProvingData(rt, runDir, opts) })
	g.run(func() error { return configureProving(runDir, []string{fmt.Sprintf("127.0.0.1:%d", opts.ProxyPort)}) })
	st := guardVal(&g, func() (runState, error) { return loadState(runDir) })
	if g.err != nil {
		return g.err
	}
	proxyCtx, cancelProxy := context.WithCancel(rt.Ctx)
	defer cancelProxy()
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", opts.ProxyPort))
	if err != nil {
		return fmt.Errorf("listen proxy on %d: %w", opts.ProxyPort, err)
	}
	go func() {
		_ = serveDelayedProxy(proxyCtx, ln, fmt.Sprintf("127.0.0.1:%d", opts.ValkeyPort), opts.Delay)
	}()

	vkID := st.getID("vk")
	return runProvingRounds(rt, runDir, before, after, "cfg/bootstrap.yaml", opts,
		func(relay *nativeRelay, round int, label string) error {
			var rg errGuard
			rg.run(func() error {
				_, bErr := sendBulks(rt.Ctx, opts.APIAddr, 50, fmt.Sprintf("warm-%d-%s", round, label))
				return bErr
			})
			callsBefore, _ := valkeyCalls(rt.Ctx, opts, vkID)
			cpuBefore := guardVal(&rg, func() (float64, error) {
				return readCPUSeconds(opts.ProcRoot, relay.pid(), opts.ClkTck)
			})
			res := guardVal(&rg, func() (map[string]any, error) {
				return sendBulks(rt.Ctx, opts.APIAddr, 1000, fmt.Sprintf("id-%d-%s", round, label))
			})
			cpuAfter := guardVal(&rg, func() (float64, error) {
				return readCPUSeconds(opts.ProcRoot, relay.pid(), opts.ClkTck)
			})
			if rg.err != nil {
				return rg.err
			}
			callsAfter, _ := valkeyCalls(rt.Ctx, opts, vkID)
			storeCalls := make(map[string]int64)
			for k, v := range callsAfter {
				if k != "info" && v != callsBefore[k] {
					storeCalls[k] = v - callsBefore[k]
				}
			}
			res["store_calls"] = storeCalls
			res["case"] = "bulk_8_public_sets"
			res["round"] = round
			res["build"] = label
			res["cpu_us_per_request"] = math.RoundToEven((cpuAfter - cpuBefore) / 1000 * 1e6)
			return emitProvingRow(rt, out, opts, res)
		})
}

func clusterNode(ctx context.Context, opts Options, cid string, port int, args ...string) (string, error) {
	full := append([]string{"exec", cid, "valkey-cli", "-p", strconv.Itoa(port)}, args...)
	out, stderr, err := runCapture(ctx, opts.Docker, full, nil, nil)
	if err != nil {
		return "", fmt.Errorf("valkey-cli %v: %w: %s", args, err, strings.TrimSpace(stderr))
	}
	return out, nil
}

func parseNodeCounters(text string) map[string]int64 {
	row := make(map[string]int64)
	for _, k := range []string{"total_reads_processed", "total_net_input_bytes"} {
		re := regexp.MustCompile(`(?m)^` + k + `:(\d+)`)
		if m := re.FindStringSubmatch(text); len(m) == 2 {
			n, _ := strconv.ParseInt(m[1], 10, 64)
			row[k] = n
		}
	}
	for _, cmd := range []string{"sismember", "smismember"} {
		re := regexp.MustCompile(`cmdstat_` + cmd + `:calls=(\d+)`)
		if m := re.FindStringSubmatch(text); len(m) == 2 {
			n, _ := strconv.ParseInt(m[1], 10, 64)
			row[cmd] = n
		}
	}
	return row
}

func clusterCounters(ctx context.Context, opts Options, ids []string, ports []int) []map[string]int64 {
	totals := make([]map[string]int64, len(ids))
	for i := range ids {
		statsOut, _ := clusterNode(ctx, opts, ids[i], ports[i], "INFO", "stats")
		cmdOut, _ := clusterNode(ctx, opts, ids[i], ports[i], "INFO", "commandstats")
		totals[i] = parseNodeCounters(statsOut + cmdOut)
	}
	return totals
}

func runProvingCluster(
	rt *runtime.Runtime,
	runDir, before, after string,
	out io.Writer,
	opts Options,
) error {
	ports, err := opts.parseClusterPorts()
	if err != nil {
		return err
	}
	st, err := loadState(runDir)
	if err != nil {
		return err
	}
	ids := make([]string, len(ports))
	addresses := make([]string, len(ports))
	for i, port := range ports {
		key := fmt.Sprintf("c%d", port)
		if err = dockerStart(rt.Ctx, runDir, &st, key, opts,
			"--network", "host", defaultImageVK, "--port", strconv.Itoa(port), "--save", "",
			"--cluster-enabled", "yes", "--cluster-config-file", "nodes.conf",
			"--cluster-announce-ip", "127.0.0.1", "--bind", "127.0.0.1"); err != nil {
			return err
		}
		ids[i] = st.getID(key)
		addresses[i] = fmt.Sprintf("127.0.0.1:%d", port)
	}
	createArgs := append([]string{"--cluster", "create"}, addresses...)
	createArgs = append(createArgs, "--cluster-replicas", "0", "--cluster-yes")
	if _, err = clusterNode(rt.Ctx, opts, ids[0], ports[0], createArgs...); err != nil {
		return err
	}
	ready := false
	for range 100 {
		allOK := true
		for i := range ids {
			info, _ := clusterNode(rt.Ctx, opts, ids[i], ports[i], "CLUSTER", "INFO")
			if !strings.Contains(info, "cluster_state:ok") {
				allOK = false
				break
			}
		}
		if allOK {
			ready = true
			break
		}
		if opts.PollInterval > 0 {
			timer := time.NewTimer(opts.PollInterval)
			select {
			case <-timer.C:
			case <-rt.Ctx.Done():
				timer.Stop()
				return rt.Ctx.Err()
			}
		}
	}
	if !ready {
		return errors.New("cluster not ready")
	}
	var g errGuard
	names := make([]string, defaultClSegs)
	for i := range defaultClSegs {
		names[i] = fmt.Sprintf("seg-c%02d", i)
		g.run(func() error {
			_, cErr := clusterNode(rt.Ctx, opts, ids[0], ports[0],
				"-c", "SADD", fmt.Sprintf("semaphore:segment:{%s}", names[i]), "member")
			return cErr
		})
	}
	keys := guardVal(&g, func() ([]string, error) { return readKeys(runDir) })
	if g.err != nil {
		return g.err
	}
	key := keys[0]
	_ = os.RemoveAll(filepath.Join(runDir, "data"))
	setYAML := fmt.Sprintf("apiKeys: [%s]\nflags:\n  - key: flags/c.yaml\nsegments:\n  - key: segs/c.yaml\n", key)
	var flags strings.Builder
	for _, n := range names {
		fmt.Fprintf(&flags,
			"flag-%s:\n  variations: {enabled: true, disabled: false}\n  targeting:\n"+
				"    - {name: beta, query: 'targetingKey in segment(\"%s\")', variation: enabled}\n"+
				"  defaultRule: {name: default, variation: disabled}\n", n, n)
	}
	g.run(func() error {
		return writeFiles([][2]string{
			{filepath.Join(runDir, "data/sets/c.yaml"), setYAML},
			{filepath.Join(runDir, "data/flags/c.yaml"), flags.String()},
			{filepath.Join(runDir, "data/segs/c.yaml"), segmentFile(names)},
		})
	})
	g.run(func() error { return uploadProvingData(rt, runDir, opts) })
	g.run(func() error { return configureProving(runDir, addresses) })
	mkPlan := func(tag string, count int) string {
		return guardVal(&g, func() (string, error) {
			rows := make([]map[string]any, count)
			for i := range count {
				rows[i] = map[string]any{"context": map[string]any{"targetingKey": fmt.Sprintf("%s-%d", tag, i)}}
			}
			return writePlan(rt.Ctx, runDir, "cl", []string{key}, tag, rows, opts, false, 0)
		})
	}
	const count, warm = 60000, 5000
	measuredPlan := mkPlan("id", count)
	warmPlan := mkPlan("warm", warm)
	if g.err != nil {
		return g.err
	}
	targetURL := "http://" + opts.APIAddr + "/ofrep/v1/evaluate/flags"
	return runProvingRounds(rt, runDir, before, after, "cfg/bootstrap.yaml", opts,
		func(relay *nativeRelay, round int, label string) error {
			if _, lErr := runLoadCount(rt.Ctx, opts, targetURL, warmPlan, warm); lErr != nil {
				return lErr
			}
			beforeCtr := clusterCounters(rt.Ctx, opts, ids, ports)
			var afterCtr []map[string]int64
			res, mErr := measureCPUAndRSS(opts, relay.pid(), func() (map[string]any, error) {
				r, lErr := runLoadCount(rt.Ctx, opts, targetURL, measuredPlan, count)
				afterCtr = clusterCounters(rt.Ctx, opts, ids, ports)
				return r, lErr
			})
			if mErr != nil {
				return mErr
			}
			nodes := make([]map[string]int64, len(afterCtr))
			for i := range afterCtr {
				d := make(map[string]int64)
				for k, v := range afterCtr[i] {
					d[k] = v - beforeCtr[i][k]
				}
				nodes[i] = d
			}
			res["nodes"] = nodes
			res["case"] = "bulk_16_misses_cluster"
			res["round"] = round
			res["build"] = label
			return emitProvingRow(rt, out, opts, res)
		})
}
