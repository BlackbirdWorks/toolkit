package bench

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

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

func saveState(runDir string, st runState) error {
	data, err := json.MarshalIndent(st, "", " ")
	if err != nil {
		return fmt.Errorf("marshal state.json: %w", err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "state.json"), data, 0o600); err != nil {
		return fmt.Errorf("write state.json: %w", err)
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
		if opts.PollInterval > 0 {
			timer := time.NewTimer(opts.PollInterval)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return 0, false
			}
		} else if ctx.Err() != nil {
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

func nodeToOrdered(n *yaml.Node) any {
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil
		}
		return nodeToOrdered(n.Content[0])
	case yaml.MappingNode:
		obj := &orderedObj{vals: make(map[string]any, len(n.Content)/2)}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i].Value
			obj.keys = append(obj.keys, k)
			obj.vals[k] = nodeToOrdered(n.Content[i+1])
		}
		return obj
	case yaml.SequenceNode:
		arr := make([]any, len(n.Content))
		for i, c := range n.Content {
			arr[i] = nodeToOrdered(c)
		}
		return arr
	default:
		switch n.Tag {
		case "!!null":
			return nil
		case "!!bool":
			return n.Value == "true"
		case "!!int", "!!float":
			return json.Number(n.Value)
		default:
			return n.Value
		}
	}
}

func parseOrderedJSON(data []byte) (any, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	return nodeToOrdered(&doc), nil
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
	return pyFloatStr(f)
}

func pyFloatStr(f float64) string {
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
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
		return pyFloatStr(x)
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
	return pyFloatStr(math.RoundToEven(f*100) / 100)
}

func pyJSONEqual(a, b string) bool {
	var va, vb any
	if errA := json.Unmarshal([]byte(a), &va); errA != nil {
		return a == b
	}
	if errB := json.Unmarshal([]byte(b), &vb); errB != nil {
		return a == b
	}
	return jsonValuesEqual(va, vb)
}

func jsonValuesEqual(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case float64:
		y, ok := b.(float64)
		return ok && x == y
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
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			yv, exists := y[k]
			if !exists || !jsonValuesEqual(v, yv) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

type errGuard struct {
	err error
}

func (g *errGuard) run(fn func() error) {
	if g.err != nil {
		return
	}
	g.err = fn()
}

func guardVal[T any](g *errGuard, fn func() (T, error)) T {
	var zero T
	if g.err != nil {
		return zero
	}
	v, err := fn()
	if err != nil {
		g.err = err
		return zero
	}
	return v
}

func runSeq(steps ...func() error) error {
	for _, fn := range steps {
		if err := fn(); err != nil {
			return err
		}
	}
	return nil
}

func tailBytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return s[len(s)-maxBytes:]
}
