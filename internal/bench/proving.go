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
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/blackbirdworks/toolkit/internal/proc"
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
	cmd     *proc.Cmd
	log     *os.File
	done    chan struct{}
	waitErr error
}

func startNativeRelay(ctx context.Context, runDir, binary, config string, opts Options) (*nativeRelay, error) {
	logFile, err := os.Create(filepath.Join(runDir, "relay.log"))
	if err != nil {
		return nil, fmt.Errorf("create relay.log: %w", err)
	}
	cmd := proc.Command(ctx, binary)
	cmd.Reap = true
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
	st, err := loadState(runDir)
	if err != nil {
		return err
	}
	tmpl, err := os.ReadFile(filepath.Join(runDir, "bootstrap.tmpl.yaml"))
	if err != nil {
		return err
	}
	absCred, err := filepath.Abs(filepath.Join(runDir, "cred"))
	if err != nil {
		return err
	}
	addrsJSON, err := json.Marshal(valkeyAddrs)
	if err != nil {
		return err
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
	before, err := readCPUSeconds(opts.ProcRoot, pid, opts.ClkTck)
	if err != nil {
		return nil, err
	}
	res, err := run()
	if err != nil {
		return nil, err
	}
	after, err := readCPUSeconds(opts.ProcRoot, pid, opts.ClkTck)
	if err != nil {
		return nil, err
	}
	vmRSS, vmHWM, err := readRSSMiB(opts.ProcRoot, pid)
	if err != nil {
		return nil, err
	}
	used := after - before
	reqs, _ := asFloat(res["requests"])
	res["cpu_s"] = round2Float(used)
	if reqs > 0 {
		res["cpu_us_per_request"] = round2Float(used / reqs * 1e6)
	}
	res["VmRSS"] = vmRSS
	res["VmHWM"] = vmHWM
	return res, nil
}

func round2Float(f float64) float64 {
	v, err := strconv.ParseFloat(strconv.FormatFloat(f, 'f', 2, 64), 64)
	if err != nil {
		return f
	}
	return v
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
) (retErr error) {
	absBefore, err := filepath.Abs(before)
	if err != nil {
		return err
	}
	absAfter, err := filepath.Abs(after)
	if err != nil {
		return err
	}
	if err = runCompareGen(rt, runDir, opts); err != nil {
		return err
	}
	defer func() {
		if downErr := runCompareDown(rt, runDir, opts); downErr != nil {
			retErr = errors.Join(retErr, downErr)
		}
	}()
	if err = runCompareUp(rt, runDir, opts); err != nil {
		return err
	}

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

func uploadAndConfigure(rt *runtime.Runtime, runDir string, opts Options, addrs []string) error {
	if err := uploadProvingData(rt, runDir, opts); err != nil {
		return err
	}
	return configureProving(runDir, addrs)
}

func runProvingRequest(
	rt *runtime.Runtime,
	runDir, before, after, casesFilter string,
	out io.Writer,
	opts Options,
) error {
	keys, err := readKeys(runDir)
	if err != nil {
		return err
	}
	segs := make([][2]string, defaultSets)
	for i := range defaultSets {
		n := setName(i)
		segs[i] = [2]string{
			filepath.Join(runDir, "data/segs", "g"+n+".yaml"),
			segmentFile([]string{"seg-" + n}),
		}
	}
	if err = writeFiles(segs); err != nil {
		return err
	}
	if err = uploadAndConfigure(rt, runDir, opts, []string{fmt.Sprintf("127.0.0.1:%d", opts.ValkeyPort)}); err != nil {
		return err
	}
	baseBoot, err := os.ReadFile(filepath.Join(runDir, "cfg/bootstrap.yaml"))
	if err != nil {
		return err
	}
	var enriched strings.Builder
	enriched.Write(baseBoot)
	enriched.WriteString("evaluation:\n  contextEnrichment:\n")
	for i := range 8 {
		fmt.Fprintf(&enriched, "    enriched%d: value-%d\n", i, i)
	}
	if err = writeFileString(filepath.Join(runDir, "cfg/enriched.yaml"), enriched.String()); err != nil {
		return err
	}
	plain, err := readJSONLLines(filepath.Join(runDir, "body-plain.jsonl"))
	if err != nil {
		return err
	}
	seg, err := readJSONLLines(filepath.Join(runDir, "body-segment.jsonl"))
	if err != nil {
		return err
	}
	badKey, err := newUUIDv4()
	if err != nil {
		return err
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
		planPath, pErr := writePlan(rt.Ctx, runDir, "req", spec.keys, spec.name, spec.rows, opts, false, 0)
		if pErr != nil {
			return pErr
		}
		plans[spec.name] = planPath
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
	for _, grp := range groups {
		chosen := filterCases(grp.cases, wanted)
		if len(chosen) == 0 {
			continue
		}
		if err := runProvingRounds(rt, runDir, before, after, grp.config, opts,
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
	return ServeDelayedProxy(ctx, ln, fmt.Sprintf("127.0.0.1:%d", opts.ValkeyPort), opts.Delay)
}

// ServeDelayedProxy accepts connections on ln and forwards client-to-upstream traffic
// delayed by delay until ctx is cancelled.
func ServeDelayedProxy(ctx context.Context, ln net.Listener, upstreamAddr string, delay time.Duration) error {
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
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for item := range queue {
			if wait := time.Until(item.due); wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-timer.C:
				case <-stop:
					timer.Stop()
					return
				}
			}
			if _, err := dst.Write(item.data); err != nil {
				close(stop)
				_ = src.Close()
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
			select {
			case queue <- delayedChunk{due: time.Now().Add(delay), data: chunk}:
			case <-stop:
				close(queue)
				<-done
				_ = dst.Close()
				return
			}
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
	for i := range count {
		ctxPayload := map[string]any{"context": map[string]any{"targetingKey": fmt.Sprintf("%s-%d", tag, i)}}
		payload, err := json.Marshal(ctxPayload)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		t0 := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		data, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, readErr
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
		return round2Float(times[idx])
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
		"mean_ms":             round2Float(sum / float64(count)),
		"status_flags_errors": tuples,
	}, nil
}

func runProvingPublic(
	rt *runtime.Runtime,
	runDir, before, after string,
	out io.Writer,
	opts Options,
) error {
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
		if err := writeFiles([][2]string{
			{filepath.Join(runDir, "data/sets", p+".yaml"), setText},
			{filepath.Join(runDir, "data/flags", p+".yaml"), flagText},
			{filepath.Join(runDir, "data/segs", p+".yaml"), segmentFile([]string{segName})},
		}); err != nil {
			return err
		}
	}
	if err := uploadAndConfigure(rt, runDir, opts, []string{fmt.Sprintf("127.0.0.1:%d", opts.ProxyPort)}); err != nil {
		return err
	}
	st, err := loadState(runDir)
	if err != nil {
		return err
	}
	proxyCtx, cancelProxy := context.WithCancel(rt.Ctx)
	defer cancelProxy()
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", opts.ProxyPort))
	if err != nil {
		return fmt.Errorf("listen proxy on %d: %w", opts.ProxyPort, err)
	}
	go func() {
		_ = ServeDelayedProxy(proxyCtx, ln, fmt.Sprintf("127.0.0.1:%d", opts.ValkeyPort), opts.Delay)
	}()

	vkID := st.getID("vk")
	return runProvingRounds(rt, runDir, before, after, "cfg/bootstrap.yaml", opts,
		func(relay *nativeRelay, round int, label string) error {
			if _, bErr := sendBulks(rt.Ctx, opts.APIAddr, 50, fmt.Sprintf("warm-%d-%s", round, label)); bErr != nil {
				return bErr
			}
			callsBefore, _, cErr := valkeyCalls(rt.Ctx, opts, vkID)
			if cErr != nil {
				return cErr
			}
			cpuBefore, cErr := readCPUSeconds(opts.ProcRoot, relay.pid(), opts.ClkTck)
			if cErr != nil {
				return cErr
			}
			res, sErr := sendBulks(rt.Ctx, opts.APIAddr, 1000, fmt.Sprintf("id-%d-%s", round, label))
			if sErr != nil {
				return sErr
			}
			cpuAfter, cErr := readCPUSeconds(opts.ProcRoot, relay.pid(), opts.ClkTck)
			if cErr != nil {
				return cErr
			}
			callsAfter, _, cErr := valkeyCalls(rt.Ctx, opts, vkID)
			if cErr != nil {
				return cErr
			}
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

func clusterCounters(ctx context.Context, opts Options, ids []string, ports []int) ([]map[string]int64, error) {
	totals := make([]map[string]int64, len(ids))
	for i := range ids {
		statsOut, err := clusterNode(ctx, opts, ids[i], ports[i], "INFO", "stats")
		if err != nil {
			return nil, fmt.Errorf("cluster node %d stats: %w", i, err)
		}
		cmdOut, err := clusterNode(ctx, opts, ids[i], ports[i], "INFO", "commandstats")
		if err != nil {
			return nil, fmt.Errorf("cluster node %d commandstats: %w", i, err)
		}
		totals[i] = parseNodeCounters(statsOut + cmdOut)
	}
	return totals, nil
}

func waitClusterPing(ctx context.Context, opts Options, ids []string, ports []int) error {
	for range 100 {
		allOK := true
		for i := range ids {
			pong, err := clusterNode(ctx, opts, ids[i], ports[i], "PING")
			if err != nil || !strings.Contains(strings.ToUpper(pong), "PONG") {
				allOK = false
				break
			}
		}
		if allOK {
			return nil
		}
		if err := sleepCtx(ctx, opts.PollInterval); err != nil {
			return err
		}
	}
	return errors.New("cluster nodes did not answer PING")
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
	if err = waitClusterPing(rt.Ctx, opts, ids, ports); err != nil {
		return err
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
		if err = sleepCtx(rt.Ctx, opts.PollInterval); err != nil {
			return err
		}
	}
	if !ready {
		return errors.New("cluster not ready")
	}
	names := make([]string, defaultClSegs)
	for i := range defaultClSegs {
		names[i] = fmt.Sprintf("seg-c%02d", i)
		if _, cErr := clusterNode(rt.Ctx, opts, ids[0], ports[0],
			"-c", "SADD", fmt.Sprintf("semaphore:segment:{%s}", names[i]), "member"); cErr != nil {
			return cErr
		}
	}
	keys, err := readKeys(runDir)
	if err != nil {
		return err
	}
	if err = requireMinKeys(keys, 1, "runProvingCluster"); err != nil {
		return err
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
	if err = writeFiles([][2]string{
		{filepath.Join(runDir, "data/sets/c.yaml"), setYAML},
		{filepath.Join(runDir, "data/flags/c.yaml"), flags.String()},
		{filepath.Join(runDir, "data/segs/c.yaml"), segmentFile(names)},
	}); err != nil {
		return err
	}
	if err = uploadAndConfigure(rt, runDir, opts, addresses); err != nil {
		return err
	}
	mkPlan := func(tag string, count int) (string, error) {
		rows := make([]map[string]any, count)
		for i := range count {
			rows[i] = map[string]any{"context": map[string]any{"targetingKey": fmt.Sprintf("%s-%d", tag, i)}}
		}
		return writePlan(rt.Ctx, runDir, "cl", []string{key}, tag, rows, opts, false, 0)
	}
	const count, warm = 60000, 5000
	measuredPlan, err := mkPlan("id", count)
	if err != nil {
		return err
	}
	warmPlan, err := mkPlan("warm", warm)
	if err != nil {
		return err
	}
	targetURL := "http://" + opts.APIAddr + "/ofrep/v1/evaluate/flags"
	return runProvingRounds(rt, runDir, before, after, "cfg/bootstrap.yaml", opts,
		func(relay *nativeRelay, round int, label string) error {
			if _, lErr := runLoadCount(rt.Ctx, opts, targetURL, warmPlan, warm); lErr != nil {
				return lErr
			}
			beforeCtr, cErr := clusterCounters(rt.Ctx, opts, ids, ports)
			if cErr != nil {
				return cErr
			}
			res, mErr := measureCPUAndRSS(opts, relay.pid(), func() (map[string]any, error) {
				return runLoadCount(rt.Ctx, opts, targetURL, measuredPlan, count)
			})
			if mErr != nil {
				return mErr
			}
			afterCtr, cErr := clusterCounters(rt.Ctx, opts, ids, ports)
			if cErr != nil {
				return cErr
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
