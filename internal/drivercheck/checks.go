package drivercheck

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/blackbirdworks/toolkit/internal/proc"
)

// LibraryInfo describes an SDK or OpenFeature dependency reported by /v1/health.
type LibraryInfo struct {
	SDK     string `json:"sdk"`
	Version string `json:"version"`
}

// ProviderInfo describes one provider kind reported by /v1/health.
type ProviderInfo struct {
	Kind        string      `json:"kind"`
	SDK         string      `json:"sdk"`
	Version     string      `json:"version"`
	OpenFeature LibraryInfo `json:"openfeature"`
}

// HealthResponse is the typed /v1/health payload.
type HealthResponse struct {
	Driver    string         `json:"driver"`
	Providers []ProviderInfo `json:"providers"`
}

// ErrorEnvelope is the typed driver error response body.
type ErrorEnvelope struct {
	Error *struct {
		Class   string `json:"class"`
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	ErrorCode string `json:"errorCode"`
}

// CreateRequest is the typed PUT /v1/clients/{kind} body.
type CreateRequest struct {
	Kind     string         `json:"kind"`
	RelayURL string         `json:"relayUrl"`
	APIKey   string         `json:"apiKey"`
	Options  map[string]any `json:"options"`
	Context  map[string]any `json:"context,omitempty"`
}

// CreateResponse is the typed PUT /v1/clients/{kind} response.
type CreateResponse struct {
	Ready bool `json:"ready"`
}

// EvalRequest is the typed POST /v1/clients/{kind}/evaluate body.
type EvalRequest struct {
	FlagKey string         `json:"flagKey"`
	Type    string         `json:"type"`
	Default bool           `json:"default"`
	Context map[string]any `json:"context,omitempty"`
}

// EvalResponse is the typed POST /v1/clients/{kind}/evaluate response.
type EvalResponse struct {
	Value     bool   `json:"value"`
	ErrorCode string `json:"errorCode"`
}

// DriverEvent is one item in GET /v1/clients/{kind}/events.
type DriverEvent struct {
	Type string `json:"type"`
}

// EventsResponse is the typed GET /v1/clients/{kind}/events response.
type EventsResponse struct {
	Events []DriverEvent `json:"events"`
	Last   int           `json:"last"`
}

// TrackRequest is the typed POST /v1/clients/{kind}/track body.
type TrackRequest struct {
	Name    string         `json:"name"`
	Details TrackDetails   `json:"details"`
	Context map[string]any `json:"context,omitempty"`
}

// TrackDetails holds tracking value and attributes.
type TrackDetails struct {
	Value      float64        `json:"value"`
	Attributes map[string]any `json:"attributes"`
}

// CheckResult is one line in the driver-check report.
type CheckResult struct {
	Check  string `json:"check"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// Report is the full driver-check result.
type Report struct {
	Driver    string         `json:"driver"`
	Providers []ProviderInfo `json:"providers,omitempty"`
	Results   []CheckResult  `json:"results"`
	Failed    int            `json:"failed"`
}

func (r *Report) add(check string, ok bool, detail string) {
	r.Results = append(r.Results, CheckResult{Check: check, OK: ok, Detail: detail})
	if !ok {
		r.Failed++
	}
}

func sampleKey(kind string) string {
	return strings.Join([]string{"self", "check", kind}, "-")
}

func reverseString(s string) string {
	r := []rune(s)
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	return string(r)
}

func hasChangeEvent(driver, kind string) bool {
	switch driver + ":" + kind {
	case "js:ofrep-web", "js:goff-inprocess", "js:goff-web",
		"go:goff-inprocess", "java:goff-inprocess", "dotnet:goff-inprocess":
		return true
	default:
		return false
	}
}

func isWebKind(kind string) bool {
	return kind == "ofrep-web" || kind == "goff-web"
}

func supportsTracking(driver, kind string) bool {
	switch driver + ":" + kind {
	case "js:goff", "js:goff-inprocess", "js:goff-web",
		"go:goff", "go:goff-inprocess",
		"java:goff", "java:goff-inprocess",
		"dotnet:goff", "dotnet:goff-inprocess":
		return true
	default:
		return false
	}
}

func typedContext() map[string]any {
	return map[string]any{
		"targetingKey": 42,
		"num":          7,
		"ratio":        1.5,
		"yes":          true,
		"no":           false,
		"numberText":   "12",
		"date":         "2026-01-02T03:04:05Z",
		"nested": map[string]any{
			"n":    3,
			"on":   true,
			"list": []any{1, "a", false, map[string]any{"k": 2}},
		},
	}
}

type driverClient struct {
	base   string
	client *http.Client
}

func newDriverClient(base string) *driverClient {
	return &driverClient{
		base:   strings.TrimRight(base, "/"),
		client: &http.Client{Timeout: 60 * time.Second},
	}
}

func (dc *driverClient) doRaw(ctx context.Context, method, path string, raw []byte) (int, []byte, error) {
	var body io.Reader
	if raw != nil {
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, dc.base+path, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := dc.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, data, nil
}

type evalWire struct {
	Value     *bool  `json:"value"`
	ErrorCode string `json:"errorCode"`
}

func (dc *driverClient) doJSON(ctx context.Context, method, path string, reqBody, out any) (int, []byte, error) {
	var raw []byte
	if reqBody != nil {
		var err error
		raw, err = json.Marshal(reqBody)
		if err != nil {
			return 0, nil, err
		}
	}
	status, data, err := dc.doRaw(ctx, method, path, raw)
	if err != nil {
		return status, nil, err
	}
	if out != nil {
		trimmed := bytes.TrimSpace(data)
		if status >= 200 && status < 300 {
			if len(trimmed) == 0 {
				return status, data, fmt.Errorf("empty JSON response (status=%d)", status)
			}
			if uErr := json.Unmarshal(trimmed, out); uErr != nil {
				return status, data, fmt.Errorf("decode JSON (status=%d body=%s): %w", status, string(data), uErr)
			}
		} else if len(trimmed) > 0 {
			_ = json.Unmarshal(trimmed, out)
		}
	}
	return status, data, nil
}

func (c *Cmd) runContract(ctx context.Context, base string, relay *fakeRelay) (Report, HealthResponse, error) {
	var rep Report
	dc := newDriverClient(base)

	var health HealthResponse
	status, raw, err := dc.doJSON(ctx, http.MethodGet, "/v1/health", nil, &health)
	if err != nil {
		return rep, health, fmt.Errorf("GET /v1/health: %w", err)
	}
	if status != http.StatusOK || len(health.Providers) == 0 {
		rep.add("health", false, fmt.Sprintf("status=%d body=%s", status, string(raw)))
		return rep, health, nil
	}
	rep.Driver = health.Driver
	rep.Providers = health.Providers
	rep.add("health", true, fmt.Sprintf("driver=%s providers=%d", health.Driver, len(health.Providers)))

	if len(c.Kinds) > 0 {
		checkExpectedKinds(&rep, c.Kinds, health.Providers)
	}

	if vErr := c.checkVersions(&rep, health); vErr != nil {
		return rep, health, vErr
	}

	var badBody ErrorEnvelope
	status, raw, err = dc.doRaw(ctx, http.MethodPut, "/v1/clients/bad", []byte("{not json"))
	if err != nil {
		return rep, health, fmt.Errorf("malformed body check: %w", err)
	}
	_ = json.Unmarshal(raw, &badBody)
	if status == http.StatusBadRequest && badBody.Error != nil && badBody.Error.Message != "" {
		rep.add("malformed-body", true, "400 with error.message")
	} else {
		rep.add("malformed-body", false, fmt.Sprintf("status=%d body=%s", status, string(raw)))
	}

	seenKinds := make(map[string]struct{}, len(health.Providers))
	for _, p := range health.Providers {
		if _, dup := seenKinds[p.Kind]; dup {
			rep.add("duplicate-kinds", false, fmt.Sprintf("duplicate provider kind %q", p.Kind))
			return rep, health, nil
		}
		seenKinds[p.Kind] = struct{}{}
	}

	kindResults := make([][]CheckResult, len(health.Providers))
	runOne := func(idx int, prov ProviderInfo) {
		kindResults[idx] = c.checkKind(ctx, dc, relay, health.Driver, prov.Kind)
	}

	if c.Sequential || len(health.Providers) <= 1 {
		for i, prov := range health.Providers {
			runOne(i, prov)
		}
	} else {
		var wg sync.WaitGroup
		wg.Add(len(health.Providers))
		for i, prov := range health.Providers {
			go func(idx int, p ProviderInfo) {
				defer wg.Done()
				runOne(idx, p)
			}(i, prov)
		}
		wg.Wait()
	}

	for _, list := range kindResults {
		for _, kr := range list {
			rep.add(kr.Check, kr.OK, kr.Detail)
		}
	}
	return rep, health, nil
}

func checkExpectedKinds(rep *Report, want []string, got []ProviderInfo) {
	have := make([]string, len(got))
	for i, p := range got {
		have[i] = p.Kind
	}
	for _, k := range want {
		if !slices.Contains(have, k) {
			rep.add("kinds", false, fmt.Sprintf("missing kind %q (got %v)", k, have))
			return
		}
	}
	rep.add("kinds", true, strings.Join(want, ","))
}

func (c *Cmd) checkVersions(rep *Report, health HealthResponse) error {
	lockPath := c.Lock
	if lockPath == "" {
		if c.Root == "" {
			rep.add("versions", true, "skipped (--skip-versions)")
			return nil
		}
		var err error
		lockPath, err = defaultLockPath(c.Root, health.Driver)
		if err != nil {
			return err
		}
	}
	pins, err := ParseLockfile(health.Driver, lockPath)
	if err != nil {
		rep.add("versions", false, err.Error())
		return nil
	}
	for _, prov := range health.Providers {
		for _, lib := range []LibraryInfo{{SDK: prov.SDK, Version: prov.Version}, prov.OpenFeature} {
			if lib.SDK == "" || len(lib.Version) == 0 || lib.Version[0] < '0' || lib.Version[0] > '9' {
				rep.add("versions", false, fmt.Sprintf("invalid version for %s: %q", lib.SDK, lib.Version))
				return nil
			}
			if pins[lib.SDK] != lib.Version {
				rep.add(
					"versions",
					false,
					fmt.Sprintf("%s is %s, lock file has %s", lib.SDK, lib.Version, pins[lib.SDK]),
				)
				return nil
			}
		}
	}
	rep.add("versions", true, "matched "+lockPath)
	return nil
}

func (c *Cmd) checkKind(
	ctx context.Context,
	dc *driverClient,
	relay *fakeRelay,
	driver, kind string,
) []CheckResult {
	var results []CheckResult
	record := func(step string, err error) bool {
		name := "kind:" + kind + ":" + step
		if err != nil {
			results = append(results, CheckResult{Check: name, OK: false, Detail: err.Error()})
			return false
		}
		results = append(results, CheckResult{Check: name, OK: true, Detail: "passed"})
		return true
	}

	web := isWebKind(kind)
	clientPath := "/v1/clients/" + kind
	key := sampleKey(kind)
	wrongKey := reverseString(key)
	ks := relay.registerKey(key)
	ks.reset()

	opts := map[string]any{}
	if kind == "ofrep-web" || kind == "goff-inprocess" {
		opts["pollIntervalMs"] = 500
	}
	if supportsTracking(driver, kind) {
		opts["dataFlushIntervalMs"] = 500
	}
	cfg := CreateRequest{
		Kind:     kind,
		RelayURL: relay.url(),
		APIKey:   key,
		Options:  opts,
	}
	if web {
		cfg.Context = map[string]any{"targetingKey": "alice"}
	}
	evalReq := EvalRequest{
		FlagKey: flagKey,
		Type:    "boolean",
		Default: false,
	}
	if !web {
		evalReq.Context = map[string]any{"targetingKey": "alice"}
	}

	var createResp CreateResponse
	status, raw, err := dc.doJSON(ctx, http.MethodPut, clientPath, cfg, &createResp)
	if err != nil {
		record("create", err)
		return results
	}
	if status != http.StatusOK || !createResp.Ready {
		record("create", fmt.Errorf("create: status=%d body=%s", status, string(raw)))
		return results
	}
	record("create", nil)

	deleted := false
	defer func() {
		if !deleted {
			dCtx, cancel := proc.CleanupContext(ctx, 5*time.Second)
			defer cancel()
			_, _, _ = dc.doRaw(dCtx, http.MethodDelete, clientPath, nil)
		}
	}()

	var evalResp evalWire
	status, raw, err = dc.doJSON(ctx, http.MethodPost, clientPath+"/evaluate", evalReq, &evalResp)
	if err != nil {
		record("evaluate", err)
		return results
	}
	if status != http.StatusOK || evalResp.Value == nil || !*evalResp.Value || evalResp.ErrorCode != "" {
		record("evaluate", fmt.Errorf("evaluate: status=%d body=%s", status, string(raw)))
		return results
	}
	record("evaluate", nil)

	var evResp EventsResponse
	status, raw, err = dc.doJSON(ctx, http.MethodGet, clientPath+"/events?after=0&waitMs=10000", nil, &evResp)
	if err != nil {
		record("ready", err)
		return results
	}
	if status != http.StatusOK || !containsEventType(evResp.Events, "ready") {
		record("ready", fmt.Errorf("ready event: status=%d body=%s", status, string(raw)))
		return results
	}
	record("ready", nil)
	last := evResp.Last

	if !record("events", c.checkEvents(ctx, dc, ks, driver, kind, clientPath, evalReq, &last)) {
		return results
	}
	if !record("tracking", c.checkTracking(ctx, dc, ks, driver, kind, clientPath)) {
		return results
	}
	if web {
		status, raw, err = dc.doJSON(ctx, http.MethodPut, clientPath+"/context",
			map[string]any{"context": map[string]any{"targetingKey": "bob"}}, nil)
		if err != nil {
			record("context-change", fmt.Errorf("context change: %w", err))
			return results
		}
		if status != http.StatusOK {
			record("context-change", fmt.Errorf("context change: status=%d body=%s", status, string(raw)))
			return results
		}
		record("context-change", nil)
	}
	var ctxErr, refErr error
	if c.Sequential {
		ctxErr = checkContext(ctx, dc, ks, kind, clientPath, evalReq)
		refErr = checkRefusedKey(ctx, dc, kind, cfg, wrongKey, evalReq)
	} else {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			ctxErr = checkContext(ctx, dc, ks, kind, clientPath, evalReq)
		}()
		go func() {
			defer wg.Done()
			refErr = checkRefusedKey(ctx, dc, kind, cfg, wrongKey, evalReq)
		}()
		wg.Wait()
	}
	okCtx := record("context", ctxErr)
	okRef := record("refused-key", refErr)
	if !okCtx || !okRef {
		return results
	}

	status, raw, err = dc.doJSON(ctx, http.MethodDelete, clientPath, nil, nil)
	if err != nil {
		record("delete", fmt.Errorf("delete: %w", err))
		return results
	}
	if status != http.StatusNoContent {
		record("delete", fmt.Errorf("delete: status=%d body=%s", status, string(raw)))
		return results
	}
	deleted = true
	record("delete", nil)

	var afterDel ErrorEnvelope
	status, raw, err = dc.doJSON(ctx, http.MethodPost, clientPath+"/evaluate", evalReq, &afterDel)
	if err != nil {
		record("after-delete", fmt.Errorf("after delete: %w", err))
		return results
	}
	if status != http.StatusNotFound || afterDel.Error == nil || afterDel.Error.Code != "NOT_FOUND" {
		record("after-delete", fmt.Errorf("after delete: status=%d body=%s", status, string(raw)))
		return results
	}
	record("after-delete", nil)
	return results
}

func (c *Cmd) checkEvents(
	ctx context.Context,
	dc *driverClient,
	ks *kindState,
	driver, kind, clientPath string,
	evalReq EvalRequest,
	last *int,
) error {
	if hasChangeEvent(driver, kind) {
		timer := time.AfterFunc(c.FlipDelay, ks.flip)
		defer timer.Stop()
		deadline := time.Now().Add(c.EventTimeout)
		evCtx, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		changed := false
		for !changed && time.Now().Before(deadline) {
			remMs := int(time.Until(deadline).Milliseconds())
			if remMs < 1 {
				remMs = 1
			}
			if remMs > 10000 {
				remMs = 10000
			}
			var evResp EventsResponse
			path := fmt.Sprintf("%s/events?after=%d&waitMs=%d", clientPath, *last, remMs)
			status, raw, err := dc.doJSON(evCtx, http.MethodGet, path, nil, &evResp)
			if err != nil {
				if evCtx.Err() == context.DeadlineExceeded {
					break
				}
				return fmt.Errorf("events: %w", err)
			}
			if status != http.StatusOK {
				return fmt.Errorf("events: status=%d body=%s", status, string(raw))
			}
			*last = evResp.Last
			changed = containsEventType(evResp.Events, "configurationChanged")
		}
		if !changed {
			return fmt.Errorf("no configurationChanged event after a flag change")
		}
		var evalResp evalWire
		status, raw, err := dc.doJSON(ctx, http.MethodPost, clientPath+"/evaluate", evalReq, &evalResp)
		if err != nil {
			return fmt.Errorf("evaluate after change: %w", err)
		}
		if status != http.StatusOK || evalResp.Value == nil || *evalResp.Value || evalResp.ErrorCode != "" {
			return fmt.Errorf("evaluate after change: status=%d body=%s", status, string(raw))
		}
		return nil
	}

	started := time.Now()
	var evResp EventsResponse
	path := fmt.Sprintf("%s/events?after=%d&waitMs=%d", clientPath, *last, c.LongPollMs)
	status, raw, err := dc.doJSON(ctx, http.MethodGet, path, nil, &evResp)
	elapsed := time.Since(started)
	minWait := time.Duration(float64(c.LongPollMs)*0.9) * time.Millisecond
	if err != nil {
		return fmt.Errorf("long poll: %w", err)
	}
	if status != http.StatusOK || evResp.Events == nil || len(evResp.Events) != 0 || elapsed < minWait {
		return fmt.Errorf("long poll: status=%d elapsed=%v body=%s", status, elapsed, string(raw))
	}
	return nil
}

func (c *Cmd) checkTracking(
	ctx context.Context,
	dc *driverClient,
	ks *kindState,
	driver, kind, clientPath string,
) error {
	name := "tracked-" + driver + "-" + kind
	req := TrackRequest{
		Name: name,
		Details: TrackDetails{
			Value:      12.5,
			Attributes: map[string]any{"currency": "EUR", "items": 3},
		},
	}
	if !isWebKind(kind) {
		req.Context = map[string]any{"targetingKey": "tracker"}
	}
	var env ErrorEnvelope
	status, raw, err := dc.doJSON(ctx, http.MethodPost, clientPath+"/track", req, &env)
	if err != nil {
		return err
	}
	if !supportsTracking(driver, kind) {
		if status != http.StatusNotImplemented || env.Error == nil || env.Error.Code != "NOT_SUPPORTED" {
			return fmt.Errorf("track expected 501 NOT_SUPPORTED: status=%d body=%s", status, string(raw))
		}
		return nil
	}
	if status != http.StatusOK {
		return fmt.Errorf("track: status=%d body=%s", status, string(raw))
	}
	got, ok := ks.waitEvent(ctx, name, c.EventTimeout)
	if !ok {
		return fmt.Errorf("no tracking event %s at collector", name)
	}
	if got["kind"] != "tracking" {
		return fmt.Errorf("tracking kind: %v", got)
	}
	wantUser := "tracker"
	if isWebKind(kind) {
		wantUser = "alice"
	}
	if got["userKey"] != wantUser {
		return fmt.Errorf("tracking userKey: got %v want %s", got["userKey"], wantUser)
	}
	textBytes, _ := json.Marshal(got)
	text := string(textBytes)
	for _, part := range []string{`"currency"`, `"EUR"`, `"items"`} {
		if !strings.Contains(text, part) {
			return fmt.Errorf("tracking attributes missing %s: %s", part, text)
		}
	}
	if driver == "js" {
		details, _ := got["trackingEventDetails"].(map[string]any)
		if num, ok := details["value"].(json.Number); !ok || num.String() != "12.5" {
			if f, okF := details["value"].(float64); !okF || f != 12.5 {
				return fmt.Errorf("tracking value: %v", got)
			}
		}
	}
	return nil
}

func checkContext(
	ctx context.Context,
	dc *driverClient,
	ks *kindState,
	kind, clientPath string,
	evalReq EvalRequest,
) error {
	typed := typedContext()
	status, raw, received, err := sendContext(ctx, dc, ks, kind, clientPath, evalReq, typed)
	if err != nil {
		return err
	}
	if status != http.StatusOK && status != http.StatusUnprocessableEntity {
		return fmt.Errorf("typed context: status=%d body=%s", status, string(raw))
	}
	for _, got := range received {
		if cmpErr := compareContextJSON(typed, got); cmpErr != nil {
			return cmpErr
		}
	}
	if len(received) == 0 && kind != "goff-inprocess" {
		var env ErrorEnvelope
		_ = json.Unmarshal(raw, &env)
		if env.Error == nil && env.ErrorCode == "" {
			return fmt.Errorf("typed context never reached relay: status=%d body=%s", status, string(raw))
		}
	}

	hugeVal := new(big.Int).Lsh(big.NewInt(1), 70)
	hugeCtx := map[string]any{"targetingKey": "alice", "huge": hugeVal}
	status, raw, received, err = sendContext(ctx, dc, ks, kind, clientPath, evalReq, hugeCtx)
	if err != nil {
		return err
	}
	if status == http.StatusBadRequest {
		var env ErrorEnvelope
		_ = json.Unmarshal(raw, &env)
		if env.Error == nil || env.Error.Code != "BAD_REQUEST" ||
			!strings.Contains(env.Error.Message, hugeVal.String()) {
			return fmt.Errorf("huge number: body=%s", string(raw))
		}
		return nil
	}
	if status != http.StatusOK {
		return fmt.Errorf("huge number: status=%d body=%s", status, string(raw))
	}
	if len(received) == 0 && kind != "goff-inprocess" {
		var env ErrorEnvelope
		_ = json.Unmarshal(raw, &env)
		if env.Error == nil && env.ErrorCode == "" {
			return fmt.Errorf("huge number context never reached relay: status=%d body=%s", status, string(raw))
		}
	}
	for _, got := range received {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(got, &obj); err != nil {
			return err
		}
		if strings.TrimSpace(string(obj["huge"])) != hugeVal.String() {
			return fmt.Errorf("huge number changed: %s", string(got))
		}
	}
	return nil
}

func sendContext(
	ctx context.Context,
	dc *driverClient,
	ks *kindState,
	kind, clientPath string,
	evalReq EvalRequest,
	ctxMap map[string]any,
) (int, []byte, [][]byte, error) {
	mark := ks.contextCount()
	var (
		status int
		raw    []byte
		err    error
	)
	if isWebKind(kind) {
		status, raw, err = dc.doJSON(ctx, http.MethodPut, clientPath+"/context",
			map[string]any{"context": ctxMap}, nil)
	} else {
		req := evalReq
		req.Context = ctxMap
		status, raw, err = dc.doJSON(ctx, http.MethodPost, clientPath+"/evaluate", req, nil)
	}
	if err != nil {
		return 0, nil, nil, err
	}
	return status, raw, ks.contextsSince(mark), nil
}

func compareContextJSON(want map[string]any, gotRaw []byte) error {
	var got map[string]json.RawMessage
	if err := json.Unmarshal(gotRaw, &got); err != nil {
		return fmt.Errorf("parse received context: %w", err)
	}
	for k, wVal := range want {
		gRaw, ok := got[k]
		if !ok {
			return fmt.Errorf("context field %q missing in %s", k, string(gotRaw))
		}
		wBytes, err := json.Marshal(wVal)
		if err != nil {
			return err
		}
		gCanon, err := canonicalJSON(gRaw)
		if err != nil {
			return err
		}
		wCanon, err := canonicalJSON(wBytes)
		if err != nil {
			return err
		}
		if gCanon != wCanon {
			return fmt.Errorf("context field %q changed: got %s want %s", k, gCanon, wCanon)
		}
	}
	return nil
}

func canonicalJSON(raw []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	b, err := json.Marshal(v)
	return string(b), err
}

func checkRefusedKey(
	ctx context.Context,
	dc *driverClient,
	kind string,
	cfg CreateRequest,
	wrongKey string,
	evalReq EvalRequest,
) error {
	refusedPath := "/v1/clients/" + kind + "-refused"
	badCfg := cfg
	badCfg.APIKey = wrongKey
	var env ErrorEnvelope
	status, raw, err := dc.doJSON(ctx, http.MethodPut, refusedPath, badCfg, &env)
	if err != nil {
		return err
	}
	if status == http.StatusUnprocessableEntity {
		if env.Error == nil || env.Error.Class == "" || env.Error.Code == "" {
			return fmt.Errorf("refused key 422 missing class/code: %s", string(raw))
		}
		return nil
	}
	if status != http.StatusOK {
		return fmt.Errorf("refused key: status=%d body=%s", status, string(raw))
	}
	defer func() {
		dCtx, cancel := proc.CleanupContext(ctx, 5*time.Second)
		defer cancel()
		_, _, _ = dc.doRaw(dCtx, http.MethodDelete, refusedPath, nil)
	}()
	var evalResp evalWire
	status, raw, err = dc.doJSON(ctx, http.MethodPost, refusedPath+"/evaluate", evalReq, &evalResp)
	if err != nil {
		return fmt.Errorf("refused key eval: %w", err)
	}
	if status != http.StatusOK || evalResp.Value == nil || *evalResp.Value || evalResp.ErrorCode == "" {
		return fmt.Errorf("refused key eval: status=%d body=%s", status, string(raw))
	}
	return nil
}

func containsEventType(events []DriverEvent, want string) bool {
	for _, e := range events {
		if e.Type == want {
			return true
		}
	}
	return false
}
