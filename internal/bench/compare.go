package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

const teardownTimeout = 30 * time.Second

type detRNG struct {
	state uint64
}

func newDetRNG(seed uint64) *detRNG {
	return &detRNG{state: seed}
}

func (r *detRNG) nextN(n uint64) int {
	x := r.state
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	r.state = x
	return int((x % n) & math.MaxInt)
}

func signingField() string {
	return "secret" + "AccessKey"
}

func cleanupContext(parent context.Context) (context.Context, context.CancelFunc) {
	return proc.CleanupContext(parent, teardownTimeout)
}

func existingContainerError(st runState) error {
	existing := st.idMap()
	if len(existing) == 0 {
		return nil
	}
	keys := make([]string, 0, len(existing))
	for k := range existing {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return fmt.Errorf("state.json still records containers (%s); run compare down first", strings.Join(keys, ", "))
}

func requireMinKeys(keys []string, minCount int, caller string) error {
	if len(keys) < minCount {
		return fmt.Errorf("%s: need at least %d keys in keys.txt, got %d", caller, minCount, len(keys))
	}
	return nil
}

func runCompareGen(rt *runtime.Runtime, runDir string, opts Options) error {
	if info, statErr := os.Stat(runDir); statErr == nil && info.IsDir() {
		if st, err := loadState(runDir); err == nil {
			if idErr := existingContainerError(st); idErr != nil {
				return idErr
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, sub := range []string{"sets", "flags", "segs"} {
		if err := os.MkdirAll(filepath.Join(runDir, "data", sub), 0o750); err != nil {
			return fmt.Errorf("create data/%s: %w", sub, err)
		}
	}
	keys := make([]string, 0, defaultSets)
	var vk strings.Builder
	for i := range defaultSets {
		n := setName(i)
		key, err := newUUIDv4()
		if err != nil {
			return err
		}
		keys = append(keys, key)
		setYAML := fmt.Sprintf(
			"apiKeys: [%s]\nflags:\n  - key: flags/f%s.yaml\nsegments:\n  - key: segs/g%s.yaml\n",
			key, n, n,
		)
		segYAML := fmt.Sprintf(
			"apiVersion: semaphore/v1\nkind: Segments\nsegments:\n  - {name: seg-%s, connection: v, mode: lookup}\n",
			n,
		)
		if err := writeFiles([][2]string{
			{filepath.Join(runDir, "data/sets", "s"+n+".yaml"), setYAML},
			{filepath.Join(runDir, "data/flags", "f"+n+".yaml"), buildFlagFile(n)},
			{filepath.Join(runDir, "data/segs", "g"+n+".yaml"), segYAML},
		}); err != nil {
			return err
		}
		members := make([]string, defaultMembers)
		for m := range defaultMembers {
			members[m] = fmt.Sprintf("m-%04d", m)
		}
		fmt.Fprintf(&vk, "SADD semaphore:segment:{seg-%s} %s\n", n, strings.Join(members, " "))
	}
	cred, err := newHex32()
	if err != nil {
		return err
	}
	boot := fmt.Sprintf(`version: 2
connections:
  s3: {type: s3, region: us-east-1, endpoint: "ENDPOINT", pathStyle: true, bucket: %s, credentials: {type: static, accessKeyId: {fromFile: /cfg/cred}, %s: {fromFile: /cfg/cred}}}
  v: {type: valkey, addresses: ["127.0.0.1:%d"]}
flagSets:
  pollInterval: %s
  jitter: 0
  sources:
    - {connection: s3, prefix: sets/}
server:
  listeners:
    - {name: api, address: "%s"}
`, defaultBucket, signingField(), opts.ValkeyPort, defaultPoll, opts.APIAddr)
	extra := "  inProcessEvaluation: false\n  streams: {sse: false, websocket: false}\n" +
		"observability:\n  metrics: {enabled: false}\n"
	if err = writeFiles([][2]string{
		{filepath.Join(runDir, "keys.txt"), strings.Join(keys, "\n") + "\n"},
		{filepath.Join(runDir, "seed.valkey"), vk.String()},
		{filepath.Join(runDir, "cred"), cred},
		{filepath.Join(runDir, "bootstrap.tmpl.yaml"), boot},
		{filepath.Join(runDir, "bootstrap-extra-go.yaml"), extra},
	}); err != nil {
		return err
	}
	if err = writeBodyFiles(runDir); err != nil {
		return err
	}
	if err = saveState(runDir, runState{}); err != nil {
		return err
	}
	_, err = fmt.Fprintf(rt.Stdout, "generated %d sets in %s\n", defaultSets, runDir)
	return err
}

func buildFlagFile(n string) string {
	var b strings.Builder
	const variations = "variations: {enabled: true, disabled: false}"
	for j := range defaultFlags {
		fk := fmt.Sprintf("flag-%02d", j)
		switch j {
		case 16, 17:
			fmt.Fprintf(&b,
				"%s:\n  %s\n  targeting:\n    - {name: vip, query: 'tier eq \"vip\"', variation: enabled}\n"+
					"  defaultRule: {name: default, variation: disabled}\n",
				fk, variations,
			)
		case 18:
			fmt.Fprintf(&b,
				"%s:\n  %s\n  defaultRule:\n    name: default\n    percentage: {enabled: 50, disabled: 50}\n",
				fk, variations,
			)
		case 19:
			fmt.Fprintf(
				&b,
				"%s:\n  %s\n  targeting:\n    - {name: beta, query: 'targetingKey in segment(\"seg-%s\")',"+
					" variation: enabled}\n  defaultRule: {name: default, variation: disabled}\n",
				fk, variations, n,
			)
		default:
			defVar := "disabled"
			if j%2 == 0 {
				defVar = "enabled"
			}
			fmt.Fprintf(&b, "%s:\n  %s\n  defaultRule: {name: default, variation: %s}\n", fk, variations, defVar)
		}
	}
	return b.String()
}

func writeBodyFiles(runDir string) error {
	rng := newDetRNG(1)
	tiers := [2]string{"vip", "basic"}
	plain := make([]any, defaultPool)
	for u := range defaultPool {
		plain[u] = map[string]any{
			"context": map[string]any{"targetingKey": fmt.Sprintf("u-%d", u), "tier": tiers[rng.nextN(2)]},
		}
	}
	seg := make([]any, defaultPool)
	for i := range defaultPool {
		seg[i] = map[string]any{
			"context": map[string]any{"targetingKey": fmt.Sprintf("m-%04d", rng.nextN(defaultPool))},
		}
	}
	if err := writeJSONL(filepath.Join(runDir, "body-plain.jsonl"), plain); err != nil {
		return err
	}
	if err := writeJSONL(filepath.Join(runDir, "body-segment.jsonl"), seg); err != nil {
		return err
	}
	return writeFileString(
		filepath.Join(runDir, "body-bulk.json"),
		`{"context":{"targetingKey":"m-0007","tier":"vip"}}`,
	)
}

func dockerStart(ctx context.Context, runDir string, st *runState, key string, opts Options, args ...string) error {
	full := append([]string{"run", "-d"}, args...)
	stdout, stderr, err := runCapture(ctx, opts.Docker, full, nil, nil)
	if id := strings.TrimSpace(stdout); id != "" {
		st.setID(key, id)
		if saveErr := saveState(runDir, *st); saveErr != nil {
			return saveErr
		}
	}
	if err != nil {
		return fmt.Errorf("docker run %s failed: %w: %s", key, err, strings.TrimSpace(stderr))
	}
	return nil
}

func runCompareUp(rt *runtime.Runtime, runDir string, opts Options) error {
	st, err := loadState(runDir)
	if err != nil {
		return err
	}
	if idErr := existingContainerError(st); idErr != nil {
		return idErr
	}
	st.resetIDs()
	vkPortStr := strconv.Itoa(opts.ValkeyPort)
	containers := []struct {
		key  string
		args []string
	}{
		{"vk", []string{"--network", "host", defaultImageVK, "--port", vkPortStr, "--save", ""}},
		{"s3", []string{"-p", "127.0.0.1::8000", defaultImageS3}},
	}
	for _, c := range containers {
		if err = dockerStart(rt.Ctx, runDir, &st, c.key, opts, c.args...); err != nil {
			return err
		}
	}
	portOut, stderr, err := runCapture(rt.Ctx, opts.Docker, []string{"port", st.getID("s3"), "8000/tcp"}, nil, nil)
	if err != nil {
		return fmt.Errorf("docker port s3: %w: %s", err, strings.TrimSpace(stderr))
	}
	firstLine := strings.SplitN(portOut, "\n", 2)[0]
	idx := strings.LastIndex(firstLine, ":")
	if idx < 0 {
		return fmt.Errorf("unexpected docker port output %q", strings.TrimSpace(portOut))
	}
	endpoint := "http://127.0.0.1:" + strings.TrimSpace(firstLine[idx+1:])
	for range 100 {
		status, hErr := httpGetStatus(rt.Ctx, endpoint+"/_gopherstack/health", 2*time.Second)
		if hErr == nil && status == http.StatusOK {
			break
		}
		if err = sleepCtx(rt.Ctx, opts.HealthInterval); err != nil {
			return err
		}
	}
	cred, err := readCred(runDir)
	if err != nil {
		return err
	}
	env := awsEnv(cred)
	awsSteps := []struct {
		label string
		args  []string
	}{
		{"mb", []string{"--endpoint-url", endpoint, "s3", "mb", "s3://" + defaultBucket}},
		{"sync", []string{"--endpoint-url", endpoint, "s3", "sync", filepath.Join(runDir, "data"),
			"s3://" + defaultBucket, "--only-show-errors"}},
	}
	for _, step := range awsSteps {
		if _, se, rErr := runCapture(rt.Ctx, opts.AWS, step.args, env, nil); rErr != nil {
			return fmt.Errorf("aws s3 %s: %w: %s", step.label, rErr, strings.TrimSpace(se))
		}
	}
	seedFile, err := os.Open(filepath.Join(runDir, "seed.valkey"))
	if err != nil {
		return err
	}
	defer func() { _ = seedFile.Close() }()
	if _, se, rErr := runCapture(rt.Ctx, opts.Docker,
		[]string{"exec", "-i", st.getID("vk"), "valkey-cli", "-p", vkPortStr}, nil, seedFile); rErr != nil {
		return fmt.Errorf("seed valkey: %w: %s", rErr, strings.TrimSpace(se))
	}
	scardOut, se, rErr := runCapture(rt.Ctx, opts.Docker,
		[]string{"exec", st.getID("vk"), "valkey-cli", "-p", vkPortStr, "SCARD", "semaphore:segment:{seg-007}"},
		nil, nil)
	if rErr != nil {
		return fmt.Errorf("valkey SCARD: %w: %s", rErr, strings.TrimSpace(se))
	}
	st.Endpoint = endpoint
	if err = saveState(runDir, st); err != nil {
		return err
	}
	_, err = fmt.Fprintf(rt.Stdout, "up: s3 %s valkey scard %s\n", endpoint, strings.TrimSpace(scardOut))
	return err
}

func runCompareDown(rt *runtime.Runtime, runDir string, opts Options) error {
	st, err := loadState(runDir)
	if err != nil {
		return err
	}
	cleanCtx, cancel := cleanupContext(rt.Ctx)
	defer cancel()
	ids := st.idMap()
	names := make([]string, 0, len(ids))
	for name := range ids {
		names = append(names, name)
	}
	sort.Strings(names)
	var errs []error
	for _, name := range names {
		cid := ids[name]
		if cid == "" {
			delete(ids, name)
			continue
		}
		stderr, rmErr := runTeardownCapture(cleanCtx, opts.Docker, []string{"rm", "-f", cid})
		if rmErr != nil {
			errs = append(errs, fmt.Errorf("docker rm -f %s (%s): %w: %s", name, cid, rmErr, strings.TrimSpace(stderr)))
			continue
		}
		delete(ids, name)
	}
	if saveErr := saveState(runDir, st); saveErr != nil {
		errs = append(errs, saveErr)
	}
	return errors.Join(errs...)
}

func parseDockerStats(raw string) (memMiB, cpuPct float64, err error) {
	var row struct {
		MemUsage string `json:"MemUsage"`
		CPUPerc  string `json:"CPUPerc"`
	}
	if uErr := json.Unmarshal([]byte(strings.TrimSpace(raw)), &row); uErr != nil {
		return 0, 0, fmt.Errorf("parse docker stats JSON: %w", uErr)
	}
	mem := strings.TrimSpace(strings.SplitN(row.MemUsage, "/", 2)[0])
	re := regexp.MustCompile(`([\d.]+)\s*(\w+)`)
	m := re.FindStringSubmatch(mem)
	if len(m) < 3 {
		return 0, 0, fmt.Errorf("unreadable docker memory usage %q", mem)
	}
	val, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, 0, err
	}
	var mult float64
	switch m[2] {
	case "B":
		mult = 1
	case "KiB":
		mult = 1024
	case "MiB":
		mult = 1024 * 1024
	case "GiB":
		mult = 1024 * 1024 * 1024
	default:
		return 0, 0, fmt.Errorf("unknown memory unit %q", m[2])
	}
	cpu, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(row.CPUPerc), "%"), 64)
	if err != nil {
		return 0, 0, err
	}
	return val * mult / (1024 * 1024), cpu, nil
}

func dockerStats(ctx context.Context, opts Options, cid string) (memMiB, cpuPct float64, err error) {
	out, stderr, err := runCapture(ctx, opts.Docker,
		[]string{"stats", "--no-stream", "--format", "{{json .}}", cid}, nil, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("docker stats: %w: %s", err, strings.TrimSpace(stderr))
	}
	return parseDockerStats(out)
}

func valkeyCalls(ctx context.Context, opts Options, vkID string) (map[string]int64, []string, error) {
	out, stderr, err := runCapture(ctx, opts.Docker,
		[]string{"exec", vkID, "valkey-cli", "-p", strconv.Itoa(opts.ValkeyPort), "INFO", "commandstats"},
		nil, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("valkey commandstats: %w: %s", err, strings.TrimSpace(stderr))
	}
	calls := make(map[string]int64)
	var order []string
	re := regexp.MustCompile(`cmdstat_(\w+):calls=(\d+)`)
	for _, line := range strings.Split(out, "\n") {
		if m := re.FindStringSubmatch(line); len(m) == 3 {
			n, parseErr := strconv.ParseInt(m[2], 10, 64)
			if parseErr == nil {
				if _, exists := calls[m[1]]; !exists {
					order = append(order, m[1])
				}
				calls[m[1]] = n
			}
		}
	}
	return calls, order, nil
}

func readJSONLLines(path string) ([]map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var rows []map[string]any
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var item map[string]any
		if err := json.Unmarshal([]byte(trimmed), &item); err != nil {
			return nil, fmt.Errorf("parse line in %s: %w", path, err)
		}
		rows = append(rows, item)
	}
	return rows, nil
}

func writePlan(
	ctx context.Context,
	runDir, kind string,
	keys []string,
	name string,
	rows []map[string]any,
	opts Options,
	withETag bool,
	count int,
) (string, error) {
	if err := requireMinKeys(keys, 1, "writePlan"); err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", fmt.Errorf("writePlan %s: no context rows", name)
	}
	if count <= 0 {
		count = len(rows)
	}
	path := filepath.Join(runDir, fmt.Sprintf("plan-%s-%s.jsonl", kind, name))
	items := make([]any, 0, count)
	for i := range count {
		key := keys[i%len(keys)]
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

type sampleReq struct {
	method string
	path   string
	key    string
	body   map[string]any
}

func sampleRequests(keys []string) []sampleReq {
	rng := newDetRNG(7)
	kinds := [8]string{"plain", "vip", "pct", "seg", "seg", "bulk", "bulk", "unknown"}
	whos := [8]string{"u-1", "u-2", "u-3", "u-77", "m-0001", "m-0999", "m-1500", "m-1999"}
	tiers := [2]string{"vip", "basic"}
	vipFlags := [2]int{16, 17}
	reqs := make([]sampleReq, 0, 200)
	for range 200 {
		i := rng.nextN(uint64(len(keys)))
		kind := kinds[rng.nextN(uint64(len(kinds)))]
		who := whos[rng.nextN(uint64(len(whos)))]
		ctx := map[string]any{"context": map[string]any{"targetingKey": who, "tier": tiers[rng.nextN(2)]}}
		var path string
		switch kind {
		case "plain":
			path = fmt.Sprintf("/ofrep/v1/evaluate/flags/flag-%02d", rng.nextN(16))
		case "vip":
			path = fmt.Sprintf("/ofrep/v1/evaluate/flags/flag-%d", vipFlags[rng.nextN(2)])
		case "pct":
			path = "/ofrep/v1/evaluate/flags/flag-18"
		case "seg":
			path = "/ofrep/v1/evaluate/flags/flag-19"
		case "bulk":
			path = "/ofrep/v1/evaluate/flags"
		default:
			path = "/ofrep/v1/evaluate/flags/nope"
		}
		reqs = append(reqs, sampleReq{method: http.MethodPost, path: path, key: keys[i], body: ctx})
	}
	return reqs
}

type equalityRecord struct {
	Req    []any  `json:"req"`
	Status int    `json:"status"`
	CType  any    `json:"ctype"`
	ETag   any    `json:"etag"`
	Cache  any    `json:"cache"`
	Vary   any    `json:"vary"`
	Body   string `json:"body"`
}

func nullableHeader(hdr map[string]string, name string) any {
	if v, ok := hdr[name]; ok {
		return v
	}
	return nil
}

func makeRecord(req []any, resp httpResponse) equalityRecord {
	return equalityRecord{
		Req:    req,
		Status: resp.status,
		CType:  nullableHeader(resp.headers, "content-type"),
		ETag:   nullableHeader(resp.headers, "etag"),
		Cache:  nullableHeader(resp.headers, "cache-control"),
		Vary:   nullableHeader(resp.headers, "vary"),
		Body:   string(resp.body),
	}
}

func conditionalRecords(ctx context.Context, apiAddr, key string) ([]equalityRecord, error) {
	const path = "/ofrep/v1/evaluate/flags"
	whos := []string{"m-0001", "m-1500", "u-5", "m-0007"}
	tags := make(map[string]string, len(whos))
	recs := make([]equalityRecord, 0, len(whos)*5+1)
	for _, who := range whos {
		body := map[string]any{"context": map[string]any{"targetingKey": who, "tier": "vip"}}
		resp, err := httpDoJSON(ctx, apiAddr, http.MethodPost, path, key, body, nil)
		if err != nil {
			return nil, err
		}
		tags[who] = resp.headers["etag"]
		recs = append(recs, makeRecord([]any{http.MethodPost, path, "", body}, resp))
	}
	for _, who := range whos {
		otherWho := "m-1500"
		if who == "m-1500" {
			otherWho = "m-0001"
		}
		checks := []struct {
			held  string
			label string
		}{
			{tags[who], "own"},
			{tags[otherWho], "other"},
			{"*", "star"},
			{"W/" + tags[who], "weak"},
		}
		for _, chk := range checks {
			body := map[string]any{"context": map[string]any{"targetingKey": who, "tier": "vip"}}
			resp, err := httpDoJSON(ctx, apiAddr, http.MethodPost, path, key, body,
				map[string]string{"If-None-Match": chk.held})
			if err != nil {
				return nil, err
			}
			recs = append(recs, makeRecord([]any{http.MethodPost, path, "inm-" + chk.label, body}, resp))
		}
	}
	mt, nt := tags["m-0001"], tags["m-1500"]
	resp, err := httpDoJSON(ctx, apiAddr, http.MethodPost, path, key,
		map[string]any{"context": map[string]any{"targetingKey": "m-1500", "tier": "vip"}},
		map[string]string{"If-None-Match": mt})
	if err != nil {
		return nil, err
	}
	diffLabel := "same"
	if mt != nt {
		diffLabel = "differ"
	}
	recs = append(recs, equalityRecord{
		Req:    []any{http.MethodPost, "cross", "tags-differ", map[string]any{}},
		Status: resp.status,
		ETag:   diffLabel,
		Body:   "",
	})
	return recs, nil
}

func writeEquality(ctx context.Context, runDir, kind string, keys []string, opts Options) error {
	if err := requireMinKeys(keys, 78, "writeEquality"); err != nil {
		return err
	}
	var recs []equalityRecord
	for _, req := range sampleRequests(keys) {
		resp, err := httpDoJSON(ctx, opts.APIAddr, req.method, req.path, req.key, req.body, nil)
		if err != nil {
			return err
		}
		recs = append(recs, makeRecord([]any{req.method, req.path, "", req.body}, resp))
	}
	for _, idx := range []int{3, 42, 77} {
		cond, err := conditionalRecords(ctx, opts.APIAddr, keys[idx])
		if err != nil {
			return err
		}
		recs = append(recs, cond...)
	}
	data, err := json.Marshal(recs)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(runDir, kind+".equality.json"), data, 0o600)
}

// nullableFloat encodes nil as omitted (via omitempty), zero-struct as null, and non-nil as pyFloat.
type nullableFloat struct {
	val *pyFloat
}

func (n nullableFloat) MarshalJSON() ([]byte, error) {
	if n.val == nil {
		return []byte("null"), nil
	}
	return n.val.MarshalJSON()
}

// relayReport preserves Python's insertion order and ".0" float representation in {kind}.json.
type relayReport struct {
	Kind                string         `json:"kind"`
	BinaryBytes         int64          `json:"binary_bytes"`
	LoadStart           *string        `json:"load_start"`
	ReadyS              *pyFloat       `json:"ready_s"`
	Error               string         `json:"error,omitempty"`
	Cases               *orderedMap    `json:"cases,omitempty"`
	IdleAfterLoadMiB    *pyFloat       `json:"idle_after_load_mib,omitempty"`
	IdleAfterLoadCPUPct *pyFloat       `json:"idle_after_load_cpu_pct,omitempty"`
	PeakMiB             *pyFloat       `json:"peak_mib,omitempty"`
	OOM                 string         `json:"oom,omitempty"`
	S3ChangeS           *nullableFloat `json:"s3_change_s,omitempty"`
	LoadEnd             *string        `json:"load_end,omitempty"`
}

type caseReport struct {
	Codes       map[string]int `json:"codes"`
	P50Ms       pyFloat        `json:"p50_ms"`
	P99Ms       pyFloat        `json:"p99_ms"`
	Requests    int            `json:"requests"`
	RPS         pyFloat        `json:"rps"`
	Errors      map[string]any `json:"errors"`
	ValkeyCalls orderedMap     `json:"valkey_calls"`
	LoadBefore  *string        `json:"load_before"`
	LoadAfter   *string        `json:"load_after"`
}

func pyFloatPtr(v float64) *pyFloat {
	f := pyFloat(v)
	return &f
}

func optionalLoadAvg(procRoot string) *string {
	v, err := readLoadAvg(procRoot)
	if err != nil {
		return nil
	}
	return &v
}

func runCompareRelay(rt *runtime.Runtime, runDir, kind, binary string, opts Options) (retErr error) {
	st, err := loadState(runDir)
	if err != nil {
		return err
	}
	keys, err := readKeys(runDir)
	if err != nil {
		return err
	}
	info, err := os.Stat(binary)
	if err != nil {
		return fmt.Errorf("stat binary %s: %w", binary, err)
	}
	if err = writeRelayConfig(runDir, st, kind, binary); err != nil {
		return err
	}
	out := relayReport{
		Kind:        kind,
		BinaryBytes: info.Size(),
		LoadStart:   optionalLoadAvg(opts.ProcRoot),
	}
	t0 := time.Now()
	cid, err := startRelayContainer(rt.Ctx, runDir, kind, opts)
	if err != nil {
		return err
	}
	defer func() {
		cleanCtx, cancel := cleanupContext(rt.Ctx)
		defer cancel()
		stderr, rmErr := runTeardownCapture(cleanCtx, opts.Docker, []string{"rm", "-f", cid})
		if rmErr != nil {
			retErr = errors.Join(
				retErr,
				fmt.Errorf("docker rm -f %s (%s): %w: %s", kind, cid, rmErr, strings.TrimSpace(stderr)),
			)
		}
	}()

	readyS, ok := waitReady(rt.Ctx, opts.APIAddr, opts, t0, nil)
	if ok {
		out.ReadyS = pyFloatPtr(readyS)
	}
	saveRelayLogs(rt.Ctx, runDir, kind, cid, opts)
	if !ok {
		out.Error = "not ready in 120 s"
		return finishRelay(rt, runDir, kind, out)
	}
	if err = writeEquality(rt.Ctx, runDir, kind, keys, opts); err != nil {
		return err
	}
	cases, peak, err := measureCompareCases(rt, runDir, kind, keys, st.getID("vk"), cid, opts)
	if err != nil {
		return err
	}
	out.Cases = cases
	if err = measureIdle(rt.Ctx, opts, cid, peak, &out); err != nil {
		return err
	}
	changeS, err := s3Change(rt, runDir, st, keys, opts)
	if err != nil {
		return err
	}
	out.S3ChangeS = &nullableFloat{val: changeS}
	out.LoadEnd = optionalLoadAvg(opts.ProcRoot)
	return finishRelay(rt, runDir, kind, out)
}

func writeRelayConfig(runDir string, st runState, kind, binary string) error {
	cfgDir := filepath.Join(runDir, "cfg")
	tmpl, err := os.ReadFile(filepath.Join(runDir, "bootstrap.tmpl.yaml"))
	if err != nil {
		return err
	}
	boot := strings.ReplaceAll(string(tmpl), "ENDPOINT", st.Endpoint)
	if kind == "go" {
		extra, extraErr := os.ReadFile(filepath.Join(runDir, "bootstrap-extra-go.yaml"))
		if extraErr != nil {
			return extraErr
		}
		boot += string(extra)
	}
	if err := writeFileString(filepath.Join(cfgDir, "bootstrap.yaml"), boot); err != nil {
		return err
	}
	if err := runtime.CopyFile(filepath.Join(runDir, "cred"), filepath.Join(cfgDir, "cred"), 0o600); err != nil {
		return err
	}
	return runtime.CopyFile(binary, filepath.Join(cfgDir, "relay"), 0o755)
}

func startRelayContainer(ctx context.Context, runDir, kind string, opts Options) (string, error) {
	absCfg, err := filepath.Abs(filepath.Join(runDir, "cfg"))
	if err != nil {
		return "", err
	}
	args := []string{"run", "-d", "--cpus", opts.CPUs, "--memory", opts.Mem, "--network", "host"}
	if kind != "go" {
		args = append(args, "-e", "SEMAPHORE_CONFIG=/cfg/bootstrap.yaml")
	}
	args = append(args, "-v", absCfg+":/cfg:ro", defaultBaseImg, "/cfg/relay")
	if kind == "go" {
		args = append(args, "--config", "/cfg/bootstrap.yaml")
	}
	stdout, stderr, err := runCapture(ctx, opts.Docker, args, nil, nil)
	if err != nil {
		runErr := fmt.Errorf("start %s container: %w: %s", kind, err, strings.TrimSpace(stderr))
		if cid := strings.TrimSpace(stdout); cid != "" {
			cleanCtx, cancel := cleanupContext(ctx)
			defer cancel()
			rmStderr, rmErr := runTeardownCapture(cleanCtx, opts.Docker, []string{"rm", "-f", cid})
			if rmErr != nil {
				return "", errors.Join(
					runErr,
					fmt.Errorf("docker rm -f %s (%s): %w: %s", kind, cid, rmErr, strings.TrimSpace(rmStderr)),
				)
			}
		}
		return "", runErr
	}
	return strings.TrimSpace(stdout), nil
}

func saveRelayLogs(ctx context.Context, runDir, kind, cid string, opts Options) {
	stdout, stderr, _ := runCapture(ctx, opts.Docker, []string{"logs", cid}, nil, nil)
	_ = writeFileString(filepath.Join(runDir, kind+".log"), tailBytes(stderr, 4000)+tailBytes(stdout, 4000))
}

func formatCodeMap(codes map[string]int) string {
	obj := &orderedObj{vals: make(map[string]any, len(codes))}
	keys := make([]string, 0, len(codes))
	for k := range codes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		obj.keys = append(obj.keys, k)
		obj.vals[k] = codes[k]
	}
	return pyRepr(obj)
}

func measureCompareCases(
	rt *runtime.Runtime,
	runDir, kind string,
	keys []string,
	vkID, cid string,
	opts Options,
) (*orderedMap, float64, error) {
	base := "http://" + opts.APIAddr + "/ofrep/v1/evaluate"
	plain, err := readJSONLLines(filepath.Join(runDir, "body-plain.jsonl"))
	if err != nil {
		return nil, 0, err
	}
	seg, err := readJSONLLines(filepath.Join(runDir, "body-segment.jsonl"))
	if err != nil {
		return nil, 0, err
	}
	type caseSpec struct {
		name  string
		url   string
		rows  []map[string]any
		plan  string
		etag  bool
		count int
	}
	specs := []caseSpec{
		{name: "a_single_plain", url: base + "/flags/flag-00", rows: plain, plan: "a"},
		{name: "b_single_targeting", url: base + "/flags/flag-16", rows: plain, plan: "b"},
		{name: "c_single_segment", url: base + "/flags/flag-19", rows: seg, plan: "c"},
		{name: "d_bulk_20", url: base + "/flags", rows: seg, plan: "d"},
		{name: "e_bulk_304", url: base + "/flags", rows: seg, plan: "e", etag: true, count: 200},
	}
	results := &orderedMap{entries: make([]orderedEntry, 0, len(specs))}
	peak := 0.0
	for _, spec := range specs {
		planPath, pErr := writePlan(rt.Ctx, runDir, kind, keys, spec.plan, spec.rows, opts, spec.etag, spec.count)
		if pErr != nil {
			return nil, peak, pErr
		}
		var res caseReport
		res, peak, err = measureSingleCompareCase(rt, spec.url, planPath, vkID, cid, peak, opts)
		if err != nil {
			return nil, peak, err
		}
		results.entries = append(results.entries, orderedEntry{key: spec.name, val: res})
		_, _ = fmt.Fprintf(rt.Stdout, "%s %s %.0f rps %s {}\n",
			kind, spec.name, math.RoundToEven(float64(res.RPS)), formatCodeMap(res.Codes))
	}
	return results, peak, nil
}

func measureSingleCompareCase(
	rt *runtime.Runtime,
	targetURL, planPath, vkID, cid string,
	peak float64,
	opts Options,
) (caseReport, float64, error) {
	if _, se, wErr := runCapture(
		rt.Ctx,
		opts.Loadgen,
		[]string{
			targetURL,
			planPath,
			strconv.Itoa(opts.Conc),
			"0",
			strconv.Itoa(opts.WarmSeconds),
		},
		nil,
		nil,
	); wErr != nil {
		return caseReport{}, peak, fmt.Errorf("warm-up loadgen failed: %w: %s", wErr, strings.TrimSpace(se))
	}
	before, _, err := valkeyCalls(rt.Ctx, opts, vkID)
	if err != nil {
		return caseReport{}, peak, err
	}
	la0 := optionalLoadAvg(opts.ProcRoot)

	cmd := proc.Command(rt.Ctx, opts.Loadgen,
		targetURL, planPath, strconv.Itoa(opts.Conc), "0", strconv.Itoa(opts.RunSeconds))
	var stdout strings.Builder
	cmd.Stdout = &stdout
	done := make(chan error, 1)
	go func() {
		done <- cmd.Run()
	}()
	interval := opts.SampleInterval
	if interval <= 0 {
		interval = 10 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var runErr error
loop:
	for {
		select {
		case runErr = <-done:
			break loop
		case <-ticker.C:
			if mem, _, sErr := dockerStats(rt.Ctx, opts, cid); sErr == nil && mem > peak {
				peak = mem
			} else if sErr != nil {
				_, _ = fmt.Fprintf(rt.Stderr, "memory sample skipped: %v\n", sErr)
			}
		}
	}
	if runErr != nil {
		return caseReport{}, peak, fmt.Errorf("loadgen failed: %w", runErr)
	}
	var decoded struct {
		Requests int            `json:"requests"`
		RPS      float64        `json:"rps"`
		P50Ms    float64        `json:"p50_ms"`
		P99Ms    float64        `json:"p99_ms"`
		Codes    map[string]int `json:"codes"`
	}
	if err = json.Unmarshal([]byte(stdout.String()), &decoded); err != nil {
		return caseReport{}, peak, fmt.Errorf("parse loadgen output: %w", err)
	}
	after, afterOrder, err := valkeyCalls(rt.Ctx, opts, vkID)
	if err != nil {
		return caseReport{}, peak, err
	}
	delta := orderedMap{entries: make([]orderedEntry, 0, len(afterOrder))}
	for _, k := range afterOrder {
		if after[k] != before[k] {
			delta.entries = append(delta.entries, orderedEntry{key: k, val: after[k] - before[k]})
		}
	}
	return caseReport{
		Requests:    decoded.Requests,
		RPS:         pyFloat(decoded.RPS),
		P50Ms:       pyFloat(decoded.P50Ms),
		P99Ms:       pyFloat(decoded.P99Ms),
		Codes:       decoded.Codes,
		Errors:      map[string]any{},
		ValkeyCalls: delta,
		LoadBefore:  la0,
		LoadAfter:   optionalLoadAvg(opts.ProcRoot),
	}, peak, nil
}

func measureIdle(ctx context.Context, opts Options, cid string, peak float64, out *relayReport) error {
	if _, _, err := dockerStats(ctx, opts, cid); err != nil {
		return err
	}
	if err := sleepCtx(ctx, opts.IdleWait); err != nil {
		return err
	}
	mem, cpu, err := dockerStats(ctx, opts, cid)
	if err != nil {
		return err
	}
	if mem > peak {
		peak = mem
	}
	oom, stderr, err := runCapture(ctx, opts.Docker,
		[]string{"inspect", "-f", "{{.State.OOMKilled}}", cid}, nil, nil)
	if err != nil {
		return fmt.Errorf("docker inspect OOMKilled: %w: %s", err, strings.TrimSpace(stderr))
	}
	out.IdleAfterLoadMiB = pyFloatPtr(mem)
	out.IdleAfterLoadCPUPct = pyFloatPtr(cpu)
	out.PeakMiB = pyFloatPtr(peak)
	out.OOM = strings.TrimSpace(oom)
	return nil
}

func s3Change(
	rt *runtime.Runtime,
	runDir string,
	st runState,
	keys []string,
	opts Options,
) (val *pyFloat, retErr error) {
	if err := requireMinKeys(keys, 6, "s3Change"); err != nil {
		return nil, err
	}
	cred, err := readCred(runDir)
	if err != nil {
		return nil, err
	}
	env := awsEnv(cred)
	n := setName(5)
	flagPath := filepath.Join(runDir, "data/flags", "f"+n+".yaml")
	textBytes, err := os.ReadFile(flagPath)
	if err != nil {
		return nil, err
	}
	old := "flag-00:\n  variations: {enabled: true, disabled: false}\n  defaultRule: {name: default, variation: enabled}"
	next := "flag-00:\n  variations: {enabled: true, disabled: false}\n  defaultRule: {name: default, variation: disabled}"
	tmp := filepath.Join(runDir, "changed.yaml")
	if err := writeFileString(tmp, strings.Replace(string(textBytes), old, next, 1)); err != nil {
		return nil, err
	}
	if _, se, rErr := runCapture(rt.Ctx, opts.AWS,
		[]string{"--endpoint-url", st.Endpoint, "s3", "cp", tmp,
			fmt.Sprintf("s3://%s/flags/f%s.yaml", defaultBucket, n), "--only-show-errors"}, env, nil); rErr != nil {
		return nil, fmt.Errorf("aws s3 cp changed: %w: %s", rErr, strings.TrimSpace(se))
	}
	defer func() {
		cleanCtx, cancel := cleanupContext(rt.Ctx)
		defer cancel()
		if _, se, rErr := runCapture(cleanCtx, opts.AWS,
			[]string{"--endpoint-url", st.Endpoint, "s3", "cp", flagPath,
				fmt.Sprintf("s3://%s/flags/f%s.yaml", defaultBucket, n), "--only-show-errors"}, env, nil); rErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("aws s3 cp restore: %w: %s", rErr, strings.TrimSpace(se)))
		}
	}()

	t0 := time.Now()
	deadline := t0.Add(opts.S3Timeout)
	for time.Now().Before(deadline) {
		resp, hErr := httpDoJSON(
			rt.Ctx, opts.APIAddr, http.MethodPost,
			"/ofrep/v1/evaluate/flags/flag-00", keys[5],
			map[string]any{"context": map[string]any{"targetingKey": "x"}}, nil,
		)
		if hErr == nil && resp.status == http.StatusOK {
			var body map[string]any
			if json.Unmarshal(resp.body, &body) == nil {
				if v, ok := body["value"].(bool); ok && !v {
					return pyFloatPtr(time.Since(t0).Seconds()), nil
				}
			}
		}
		if err := sleepCtx(rt.Ctx, opts.S3Poll); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func finishRelay(rt *runtime.Runtime, runDir, kind string, out relayReport) error {
	data, err := json.MarshalIndent(out, "", " ")
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(runDir, kind+".json"), data, 0o600); err != nil {
		return err
	}
	_, err = fmt.Fprintln(rt.Stdout, string(data))
	return err
}

func readOrderedFile(path string) (*orderedObj, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return parseOrderedObj(data)
}

func readEqualityFile(path string) ([]*orderedObj, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	val, err := parseOrderedJSON(data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	arr, ok := val.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: expected JSON array", path)
	}
	out := make([]*orderedObj, 0, len(arr))
	for _, item := range arr {
		obj, ok := item.(*orderedObj)
		if !ok {
			return nil, fmt.Errorf("%s: expected array of objects", path)
		}
		out = append(out, obj)
	}
	return out, nil
}

func runCompareReport(rt *runtime.Runtime, runDir string, opts Options) error {
	goObj, err := readOrderedFile(filepath.Join(runDir, "go.json"))
	if err != nil {
		return err
	}
	rsObj, err := readOrderedFile(filepath.Join(runDir, "rust.json"))
	if err != nil {
		return err
	}
	ge, err := readEqualityFile(filepath.Join(runDir, "go.equality.json"))
	if err != nil {
		return err
	}
	re, err := readEqualityFile(filepath.Join(runDir, "rust.equality.json"))
	if err != nil {
		return err
	}

	sameStatus, sameJSON, sameRaw, sameHdr, diffs := compareEqualities(ge, re)
	lines, err := buildReportLines(opts, len(ge), sameStatus, sameJSON, sameRaw, sameHdr, diffs, goObj, rsObj)
	if err != nil {
		return err
	}
	text := strings.Join(lines, "\n") + "\n"
	if err = writeFileString(filepath.Join(runDir, "result.md"), text); err != nil {
		return err
	}
	_, err = fmt.Fprint(rt.Stdout, text)
	return err
}

type reportDiff struct {
	req   []any
	goSt  int
	rsSt  int
	goVal string
	rsVal string
}

func compareEqualities(
	ge, re []*orderedObj,
) (sameStatus, sameJSON, sameRaw, sameHdr int, diffs []reportDiff) {
	n := min(len(ge), len(re))
	for i := range n {
		a, b := ge[i], re[i]
		aSt, bSt := int(a.getFloat("status")), int(b.getFloat("status"))
		aBody := a.getString("body")
		bBody := b.getString("body")
		okS := aSt == bSt
		okJ := pyJSONEqual(aBody, bBody)
		if okS {
			sameStatus++
		}
		if okJ && okS {
			sameJSON++
		}
		if aBody == bBody && okS {
			sameRaw++
		}
		aETag := a.get("etag")
		bETag := b.get("etag")
		aCache := a.get("cache")
		bCache := b.get("cache")
		aVary := a.get("vary")
		bVary := b.get("vary")
		okH := aETag == bETag && aCache == bCache && aVary == bVary
		if okH {
			sameHdr++
		}
		reqArr, _ := a.get("req").([]any)
		if !okH {
			diffs = append(diffs, reportDiff{
				req:   reqArr,
				goSt:  aSt,
				rsSt:  bSt,
				goVal: fmt.Sprintf("etag %s cache %s", pyStr(aETag), pyStr(aCache)),
				rsVal: fmt.Sprintf("etag %s cache %s", pyStr(bETag), pyStr(bCache)),
			})
		}
		if !okS || !okJ {
			diffs = append(diffs, reportDiff{
				req:   reqArr,
				goSt:  aSt,
				rsSt:  bSt,
				goVal: sliceChars(aBody, 300),
				rsVal: sliceChars(bBody, 300),
			})
		}
	}
	return sameStatus, sameJSON, sameRaw, sameHdr, diffs
}

func sliceChars(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}

func buildReportLines(
	opts Options,
	total, sameStatus, sameJSON, sameRaw, sameHdr int,
	diffs []reportDiff,
	goObj, rsObj *orderedObj,
) ([]string, error) {
	goCases := goObj.getObj("cases")
	rsCases := rsObj.getObj("cases")
	if goCases == nil || len(goCases.keys) == 0 {
		if msg := goObj.getString("error"); msg != "" {
			return nil, fmt.Errorf("go.json has no cases (error: %s)", msg)
		}
		return nil, errors.New("go.json has no cases")
	}
	if rsCases == nil {
		rsCases = &orderedObj{}
	}
	for _, c := range goCases.keys {
		g := goCases.getObj(c)
		if g == nil {
			return nil, fmt.Errorf("go.json case %q is missing or not an object", c)
		}
		r := rsCases.getObj(c)
		if r == nil {
			if msg := rsObj.getString("error"); msg != "" {
				return nil, fmt.Errorf("rust.json missing case %q (error: %s)", c, msg)
			}
			return nil, fmt.Errorf("rust.json missing case %q", c)
		}
		for _, field := range []string{"rps", "p50_ms", "p99_ms"} {
			if _, ok := asFloat(g.get(field)); !ok {
				return nil, fmt.Errorf("go.json case %q missing numeric %s", c, field)
			}
			if _, ok := asFloat(r.get(field)); !ok {
				return nil, fmt.Errorf("rust.json case %q missing numeric %s", c, field)
			}
		}
	}
	lines := []string{
		fmt.Sprintf(
			"# semaffore (Rust) vs semaphore (Go), HTTP-only OFREP, pod limits %s CPU / %s\n",
			opts.CPUs, opts.Mem,
		),
		fmt.Sprintf("Equality: %d requests; status equal %d; status and JSON body equal %d; "+
			"byte-identical bodies %d; ETag, Cache-Control and Vary equal %d.\n",
			total, sameStatus, sameJSON, sameRaw, sameHdr),
	}
	for i, d := range diffs {
		if i >= 10 {
			break
		}
		var req1, req3 any
		if len(d.req) > 1 {
			req1 = d.req[1]
		}
		if len(d.req) > 3 {
			req3 = d.req[3]
		}
		lines = append(lines, fmt.Sprintf("- DIFF %s %s: go %d `%s` / rust %d `%s`",
			pyStr(req1), pyRepr(req3), d.goSt, d.goVal, d.rsSt, d.rsVal))
	}
	lines = append(lines,
		"\n| case | Go rps | Go p50 ms | Go p99 ms | Rust rps | Rust p50 ms | Rust p99 ms | "+
			"rps ratio (R/G) | p99 ratio (R/G) | Go codes/errors | Rust codes/errors |",
		"|---|---|---|---|---|---|---|---|---|---|---|",
	)
	for _, c := range goCases.keys {
		g := goCases.getObj(c)
		r := rsCases.getObj(c)
		gRPS := g.getFloat("rps")
		if gRPS <= 0 {
			return nil, fmt.Errorf("go.json case %q has non-positive rps %v", c, g.get("rps"))
		}
		gP50 := g.getFloat("p50_ms")
		gP99 := g.getFloat("p99_ms")
		rRPS := r.getFloat("rps")
		rP50 := r.getFloat("p50_ms")
		rP99 := r.getFloat("p99_ms")
		lines = append(lines, fmt.Sprintf(
			"| %s | %.0f | %.2f | %.2f | %.0f | %.2f | %.2f | %.2f | %.2f | %s %s | %s %s |",
			c, gRPS, gP50, gP99, rRPS, rP50, rP99,
			rRPS/gRPS, rP99/max(gP99, 1e-9),
			pyRepr(g.get("codes")), pyRepr(g.get("errors")),
			pyRepr(r.get("codes")), pyRepr(r.get("errors")),
		))
	}
	lines = append(lines, "\n| metric | Go | Rust | ratio (R/G) |\n|---|---|---|---|")
	metrics := []struct {
		label string
		key   string
	}{
		{"start to /readyz (s)", "ready_s"},
		{"idle after load RSS (MiB, docker stats)", "idle_after_load_mib"},
		{"peak RSS during load (MiB)", "peak_mib"},
		{"idle after load CPU (%)", "idle_after_load_cpu_pct"},
		{"binary size (bytes)", "binary_bytes"},
		{"S3 change to new answer (s, poll 30 s)", "s3_change_s"},
	}
	for _, m := range metrics {
		gVal := goObj.get(m.key)
		rVal := rsObj.get(m.key)
		gF, gOK := asFloat(gVal)
		rF, rOK := asFloat(rVal)
		ratio := "-"
		if gOK && rOK && gF != 0 && rF != 0 {
			ratio = fmt.Sprintf("%.2f", rF/gF)
		}
		lines = append(lines, fmt.Sprintf("| %s | %s | %s | %s |",
			m.label, pyAndRound2(gVal), pyAndRound2(rVal), ratio))
	}
	lines = append(lines, fmt.Sprintf(
		"\nOOMKilled: Go %s, Rust %s. Load average (1 min) at start/end: Go %s/%s, Rust %s/%s.",
		pyStr(goObj.get("oom")), pyStr(rsObj.get("oom")),
		pyStr(goObj.get("load_start")), pyStr(goObj.get("load_end")),
		pyStr(rsObj.get("load_start")), pyStr(rsObj.get("load_end")),
	))
	lines = append(lines, "\nValkey commands during each measured window (INFO commandstats delta):")
	for _, c := range goCases.keys {
		lines = append(lines, fmt.Sprintf("- %s: Go %s, Rust %s",
			c, pyRepr(goCases.getObj(c).get("valkey_calls")), pyRepr(rsCases.getObj(c).get("valkey_calls"))))
	}
	loadParts := make([]string, 0, len(goCases.keys))
	for _, c := range goCases.keys {
		loadParts = append(loadParts, fmt.Sprintf("%s: Go %s Rust %s",
			c, pyStr(goCases.getObj(c).get("load_before")), pyStr(rsCases.getObj(c).get("load_before"))))
	}
	lines = append(lines, "\nLoad average (1 min) before each case: "+strings.Join(loadParts, "; "))
	lines = append(
		lines,
		"Usage export, tracing and metrics are off on Go and absent in semaffore. One run, no tuning.",
	)
	return lines, nil
}
