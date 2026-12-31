package bench

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/blackbirdworks/toolkit/internal/proc"
)

type runState struct {
	IDs      *map[string]string `json:"ids,omitempty"`
	Endpoint string             `json:"endpoint,omitempty"`
}

func (s *runState) idMap() map[string]string {
	if s.IDs == nil {
		m := make(map[string]string)
		s.IDs = &m
	}
	return *s.IDs
}

func (s *runState) getID(key string) string {
	if s.IDs == nil {
		return ""
	}
	return (*s.IDs)[key]
}

func (s *runState) setID(key, val string) {
	s.idMap()[key] = val
}

func (s *runState) resetIDs() {
	m := make(map[string]string)
	s.IDs = &m
}

func loadState(runDir string) (runState, error) {
	data, err := os.ReadFile(filepath.Join(runDir, "state.json"))
	if err != nil {
		return runState{}, fmt.Errorf("read state.json: %w", err)
	}
	var st runState
	if err := json.Unmarshal(data, &st); err != nil {
		return runState{}, fmt.Errorf("parse state.json: %w", err)
	}
	return st, nil
}

func saveState(runDir string, st runState) (retErr error) {
	data, err := json.MarshalIndent(st, "", " ")
	if err != nil {
		return fmt.Errorf("marshal state.json: %w", err)
	}
	tmp, err := os.CreateTemp(runDir, ".state.json.*")
	if err != nil {
		return fmt.Errorf("create temp state.json: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() {
		if retErr != nil {
			_ = os.Remove(tmpPath)
		}
	}()
	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if err = errors.Join(writeErr, closeErr); err != nil {
		return fmt.Errorf("write temp state.json: %w", err)
	}
	if err = os.Rename(tmpPath, filepath.Join(runDir, "state.json")); err != nil {
		return fmt.Errorf("rename state.json: %w", err)
	}
	return nil
}

func setName(i int) string {
	return fmt.Sprintf("%03d", i)
}

func randBytes16() ([16]byte, error) {
	var b [16]byte
	_, err := rand.Read(b[:])
	return b, err
}

func newUUIDv4() (string, error) {
	b, err := randBytes16()
	if err != nil {
		return "", fmt.Errorf("generate uuid: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func newHex32() (string, error) {
	b, err := randBytes16()
	if err != nil {
		return "", fmt.Errorf("generate credential: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func writeJSONL(path string, items []any) error {
	var b strings.Builder
	for _, item := range items {
		line, err := json.Marshal(item)
		if err != nil {
			return err
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return writeFileString(path, b.String())
}

func checkURLScheme(target string) error {
	u, err := url.Parse(target)
	if err != nil {
		return fmt.Errorf("parse URL %q: %w", target, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("refused URL scheme %q in %q: only http and https are allowed", u.Scheme, target)
	}
	return nil
}

func httpGetStatus(ctx context.Context, target string, timeout time.Duration) (int, error) {
	if err := checkURLScheme(target); err != nil {
		return 0, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
	if err != nil {
		return 0, fmt.Errorf("build request: %w", err)
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

type httpResponse struct {
	status  int
	headers map[string]string
	body    []byte
}

func httpDoJSON(
	ctx context.Context,
	apiAddr, method, path, key string,
	body any,
	headers map[string]string,
) (httpResponse, error) {
	target := "http://" + apiAddr + path
	if err := checkURLScheme(target); err != nil {
		return httpResponse{}, err
	}
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return httpResponse{}, fmt.Errorf("marshal request body: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, method, target, reader)
	if err != nil {
		return httpResponse{}, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("X-API-Key", key)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return httpResponse{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return httpResponse{}, fmt.Errorf("read response body: %w", err)
	}
	lower := make(map[string]string, len(resp.Header))
	for k, vals := range resp.Header {
		if len(vals) > 0 {
			lower[strings.ToLower(k)] = vals[0]
		}
	}
	return httpResponse{status: resp.StatusCode, headers: lower, body: raw}, nil
}

func runTeardownCapture(ctx context.Context, name string, args []string) (string, error) {
	cmd := proc.Command(ctx, name, args...)
	cmd.StopTimeout = 2 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stderr.String(), err
}

func runCapture(
	ctx context.Context,
	name string,
	args []string,
	env []string,
	stdin io.Reader,
) (string, string, error) {
	cmd := proc.Command(ctx, name, args...)
	if env != nil {
		cmd.Env = env
	}
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func awsEnv(cred string) []string {
	return envList(
		"AWS_ACCESS_KEY_ID="+cred,
		"AWS_SECRET_ACCESS_KEY="+cred,
		"AWS_DEFAULT_REGION=us-east-1",
	)
}

func readCred(runDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(runDir, "cred"))
	if err != nil {
		return "", fmt.Errorf("read cred: %w", err)
	}
	return string(data), nil
}

func readKeys(runDir string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(runDir, "keys.txt"))
	if err != nil {
		return nil, fmt.Errorf("read keys.txt: %w", err)
	}
	return strings.Fields(string(data)), nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	}
}

func waitReady(ctx context.Context, apiAddr string, opts Options, t0 time.Time, alive func() bool) (float64, bool) {
	deadline := t0.Add(opts.ReadyTimeout)
	for time.Now().Before(deadline) {
		if alive != nil && !alive() {
			return 0, false
		}
		status, err := httpGetStatus(ctx, "http://"+apiAddr+"/readyz", time.Second)
		if err == nil && status == http.StatusOK {
			return time.Since(t0).Seconds(), true
		}
		if sleepCtx(ctx, opts.PollInterval) != nil {
			return 0, false
		}
	}
	return 0, false
}

// orderedObj preserves JSON object member order so reports match Python output.
type orderedObj struct {
	keys []string
	vals map[string]any
}

// pyFloat marshals integral floating-point values with a trailing ".0", matching Python json.dumps.
type pyFloat float64

func formatPyFloat(f float64) string {
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if s == "-0" {
		s = "0"
	}
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

func (f pyFloat) MarshalJSON() ([]byte, error) {
	return []byte(formatPyFloat(float64(f))), nil
}

type orderedEntry struct {
	key string
	val any
}

// orderedMap marshals JSON object entries in insertion order.
type orderedMap struct {
	entries []orderedEntry
}

func (m orderedMap) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, e := range m.entries {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, err := json.Marshal(e.key)
		if err != nil {
			return nil, err
		}
		vb, err := json.Marshal(e.val)
		if err != nil {
			return nil, err
		}
		b.Write(kb)
		b.WriteByte(':')
		b.Write(vb)
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}

func readOrderedValue(dec *json.Decoder, tok json.Token) (any, error) {
	delim, isDelim := tok.(json.Delim)
	if !isDelim {
		return tok, nil
	}
	switch delim {
	case '{':
		obj := &orderedObj{vals: make(map[string]any)}
		for dec.More() {
			kTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, ok := kTok.(string)
			if !ok {
				return nil, fmt.Errorf("expected string key, got %T", kTok)
			}
			vTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			val, err := readOrderedValue(dec, vTok)
			if err != nil {
				return nil, err
			}
			if _, exists := obj.vals[key]; !exists {
				obj.keys = append(obj.keys, key)
			}
			obj.vals[key] = val
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return obj, nil
	case '[':
		arr := make([]any, 0)
		for dec.More() {
			itemTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			val, err := readOrderedValue(dec, itemTok)
			if err != nil {
				return nil, err
			}
			arr = append(arr, val)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return arr, nil
	default:
		return nil, fmt.Errorf("unexpected JSON delimiter %q", delim)
	}
}

func parseOrderedJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	val, err := readOrderedValue(dec, tok)
	if err != nil {
		return nil, err
	}
	if extra, err := dec.Token(); err != io.EOF {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("unexpected trailing JSON token %v", extra)
	}
	return val, nil
}

func parseOrderedObj(data []byte) (*orderedObj, error) {
	val, err := parseOrderedJSON(data)
	if err != nil {
		return nil, err
	}
	obj, ok := val.(*orderedObj)
	if !ok {
		return nil, fmt.Errorf("expected JSON object")
	}
	return obj, nil
}

func (o *orderedObj) get(key string) any {
	return o.vals[key]
}

func (o *orderedObj) getString(key string) string {
	s, _ := o.vals[key].(string)
	return s
}

func (o *orderedObj) getFloat(key string) float64 {
	f, _ := asFloat(o.vals[key])
	return f
}

func (o *orderedObj) getObj(key string) *orderedObj {
	sub, _ := o.vals[key].(*orderedObj)
	return sub
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	default:
		return 0, false
	}
}

func pyNumberStr(n json.Number) string {
	s := n.String()
	if !strings.ContainsAny(s, ".eE") {
		return s
	}
	f, err := n.Float64()
	if err != nil {
		return s
	}
	return formatPyFloat(f)
}

func pyQuoteString(s string) string {
	useDouble := strings.Contains(s, "'") && !strings.Contains(s, `"`)
	quote := "'"
	if useDouble {
		quote = `"`
	}
	var b strings.Builder
	b.WriteString(quote)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\'':
			if !useDouble {
				b.WriteString(`\'`)
			} else {
				b.WriteRune(r)
			}
		case '"':
			if useDouble {
				b.WriteString(`\"`)
			} else {
				b.WriteRune(r)
			}
		default:
			b.WriteRune(r)
		}
	}
	b.WriteString(quote)
	return b.String()
}

func pyRepr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return pyQuoteString(x)
	case json.Number:
		return pyNumberStr(x)
	case float64:
		return formatPyFloat(x)
	case int:
		return strconv.Itoa(x)
	case *orderedObj:
		if x == nil {
			return "None"
		}
		var b strings.Builder
		b.WriteByte('{')
		for i, k := range x.keys {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(pyQuoteString(k))
			b.WriteString(": ")
			b.WriteString(pyRepr(x.vals[k]))
		}
		b.WriteByte('}')
		return b.String()
	case []any:
		var b strings.Builder
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(pyRepr(item))
		}
		b.WriteByte(']')
		return b.String()
	default:
		return fmt.Sprint(x)
	}
}

func pyStr(v any) string {
	if v == nil {
		return "None"
	}
	if s, ok := v.(string); ok {
		return s
	}
	return pyRepr(v)
}

// pyRound2 formats f rounded to two decimal places like Python's round(f, 2),
// avoiding intermediate multiplication by 100 that shifts binary float boundaries.
func pyRound2(f float64) string {
	s := strconv.FormatFloat(f, 'f', 2, 64)
	if s == "-0.00" {
		s = "0.00"
	}
	s = strings.TrimRight(s, "0")
	if strings.HasSuffix(s, ".") {
		s += "0"
	}
	return s
}

// pyAndRound2 matches Python's `val and round(val, 2)` expression.
func pyAndRound2(v any) string {
	n, ok := v.(json.Number)
	if !ok {
		return pyStr(v)
	}
	raw := n.String()
	f, err := n.Float64()
	if err != nil {
		return raw
	}
	if !strings.ContainsAny(raw, ".eE") {
		if f == 0 {
			return "0"
		}
		return raw
	}
	if f == 0 {
		return "0.0"
	}
	return pyRound2(f)
}

func pyJSONEqual(a, b string) bool {
	va, errA := parseOrderedJSON([]byte(a))
	if errA != nil {
		return a == b
	}
	vb, errB := parseOrderedJSON([]byte(b))
	if errB != nil {
		return a == b
	}
	return jsonValuesEqual(va, vb)
}

func jsonNumbersEqual(a, b json.Number) bool {
	ra, okA := new(big.Rat).SetString(a.String())
	rb, okB := new(big.Rat).SetString(b.String())
	if !okA || !okB {
		return a.String() == b.String()
	}
	return ra.Cmp(rb) == 0
}

func jsonValuesEqual(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case json.Number:
		y, ok := b.(json.Number)
		return ok && jsonNumbersEqual(x, y)
	case string:
		y, ok := b.(string)
		return ok && x == y
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !jsonValuesEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	case *orderedObj:
		y, ok := b.(*orderedObj)
		if !ok || x == nil || y == nil || len(x.vals) != len(y.vals) {
			return ok && x == y
		}
		for k, v := range x.vals {
			yv, exists := y.vals[k]
			if !exists || !jsonValuesEqual(v, yv) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func tailBytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return s[len(s)-maxBytes:]
}
