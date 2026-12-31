package drivercheck

import (
	"bytes"
	"context"
	"embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math/bits"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed fixtures/*.json
var fixtureFS embed.FS

const (
	flagKey       = "selfcheck-flag"
	websocketGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
)

type relayFixtures struct {
	health            []byte
	unauthorized      []byte
	notFound          []byte
	collector         []byte
	ofrepFlag         string
	ofrepFlagNotFound string
	ofrepBulk         string
	goffAllFlags      string
	goffEval          string
	goffConfig        string
	goffChange        string
	wsUpdate          string
}

func loadFixtures() (relayFixtures, error) {
	var fx relayFixtures
	byteFiles := []struct {
		name string
		dst  *[]byte
	}{
		{"health.json", &fx.health},
		{"unauthorized.json", &fx.unauthorized},
		{"not_found.json", &fx.notFound},
		{"collector.json", &fx.collector},
	}
	strFiles := []struct {
		name string
		dst  *string
	}{
		{"ofrep_flag.json", &fx.ofrepFlag},
		{"ofrep_flag_not_found.json", &fx.ofrepFlagNotFound},
		{"ofrep_bulk.json", &fx.ofrepBulk},
		{"goff_allflags.json", &fx.goffAllFlags},
		{"goff_eval.json", &fx.goffEval},
		{"goff_config.json", &fx.goffConfig},
		{"goff_change.json", &fx.goffChange},
		{"ws_update.json", &fx.wsUpdate},
	}
	for _, f := range byteFiles {
		b, err := fixtureFS.ReadFile("fixtures/" + f.name)
		if err != nil {
			return fx, fmt.Errorf("read fixture %s: %w", f.name, err)
		}
		*f.dst = bytes.TrimSpace(b)
	}
	for _, f := range strFiles {
		b, err := fixtureFS.ReadFile("fixtures/" + f.name)
		if err != nil {
			return fx, fmt.Errorf("read fixture %s: %w", f.name, err)
		}
		*f.dst = string(bytes.TrimSpace(b))
	}
	return fx, nil
}

func renderFixture(tmpl string, value bool, rev int64) []byte {
	variant := "off"
	valStr := "false"
	if value {
		variant = "on"
		valStr = "true"
	}
	r := strings.NewReplacer(
		"{{FLAG}}", flagKey,
		"{{VALUE}}", valStr,
		"{{VARIANT}}", variant,
		"{{REV}}", strconv.FormatInt(rev, 10),
	)
	return []byte(r.Replace(tmpl))
}

type kindState struct {
	mu       sync.Mutex
	cond     *sync.Cond
	value    bool
	revision int64
	contexts [][]byte
	events   []map[string]any
}

func newKindState() *kindState {
	ks := &kindState{value: true, revision: 1}
	ks.cond = sync.NewCond(&ks.mu)
	return ks
}

func (s *kindState) reset() {
	s.mu.Lock()
	s.value = true
	s.revision++
	s.mu.Unlock()
}

func (s *kindState) flip() {
	s.mu.Lock()
	s.value = !s.value
	s.revision++
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *kindState) snapshot() (bool, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value, s.revision
}

func (s *kindState) contextCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.contexts)
}

func (s *kindState) contextsSince(mark int) [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if mark >= len(s.contexts) {
		return nil
	}
	out := make([][]byte, len(s.contexts)-mark)
	copy(out, s.contexts[mark:])
	return out
}

func (s *kindState) recordContext(raw []byte) {
	ctx := extractContextJSON(raw)
	if len(ctx) == 0 {
		return
	}
	s.mu.Lock()
	s.contexts = append(s.contexts, ctx)
	s.mu.Unlock()
}

func (s *kindState) recordEvents(raw []byte) {
	var body struct {
		Events []map[string]any `json:"events"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		return
	}
	s.mu.Lock()
	s.events = append(s.events, body.Events...)
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *kindState) waitEvent(ctx context.Context, key string, timeout time.Duration) (map[string]any, bool) {
	deadline := time.Now().Add(timeout)
	done := make(chan struct{})
	timer := time.AfterFunc(timeout, func() {
		s.mu.Lock()
		close(done)
		s.cond.Broadcast()
		s.mu.Unlock()
	})
	defer timer.Stop()

	stopCtx := context.AfterFunc(ctx, func() {
		s.mu.Lock()
		s.cond.Broadcast()
		s.mu.Unlock()
	})
	defer stopCtx()

	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		for _, e := range s.events {
			if name, ok := e["key"].(string); ok && name == key {
				return e, true
			}
		}
		if ctx.Err() != nil {
			return nil, false
		}
		select {
		case <-done:
			return nil, false
		default:
		}
		if time.Now().After(deadline) {
			return nil, false
		}
		s.cond.Wait()
	}
}

func extractContextJSON(raw []byte) []byte {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]json.RawMessage
	if err := dec.Decode(&body); err != nil {
		return nil
	}
	var ctxRaw json.RawMessage
	for _, field := range []string{"context", "evaluationContext", "user"} {
		if v, ok := body[field]; ok && len(v) > 0 && string(bytes.TrimSpace(v)) != "null" {
			ctxRaw = v
			break
		}
	}
	if len(ctxRaw) == 0 {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(ctxRaw, &obj); err != nil {
		return nil
	}
	if customRaw, hasCustom := obj["custom"]; hasCustom {
		merged := make(map[string]json.RawMessage)
		if len(customRaw) > 0 && string(bytes.TrimSpace(customRaw)) != "null" {
			_ = json.Unmarshal(customRaw, &merged)
		}
		if keyRaw, hasKey := obj["key"]; hasKey {
			merged["targetingKey"] = keyRaw
		}
		b, err := json.Marshal(merged)
		if err != nil {
			return nil
		}
		return b
	}
	return ctxRaw
}

type fakeRelay struct {
	fx      relayFixtures
	server  *httptest.Server
	mu      sync.Mutex
	states  map[string]*kindState
	wsMu    sync.Mutex
	wsConns map[net.Conn]struct{}
}

func newFakeRelay() (*fakeRelay, error) {
	fx, err := loadFixtures()
	if err != nil {
		return nil, err
	}
	fr := &fakeRelay{
		fx:      fx,
		states:  make(map[string]*kindState),
		wsConns: make(map[net.Conn]struct{}),
	}
	fr.server = httptest.NewServer(http.HandlerFunc(fr.serveHTTP))
	return fr, nil
}

func (fr *fakeRelay) close() {
	fr.wsMu.Lock()
	for c := range fr.wsConns {
		_ = c.Close()
	}
	fr.wsConns = nil
	fr.wsMu.Unlock()
	fr.server.Close()
}

func (fr *fakeRelay) url() string {
	return fr.server.URL
}

func (fr *fakeRelay) registerKey(key string) *kindState {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if ks, ok := fr.states[key]; ok {
		return ks
	}
	ks := newKindState()
	fr.states[key] = ks
	return ks
}

func (fr *fakeRelay) stateForKey(key string) (*kindState, bool) {
	fr.mu.Lock()
	defer fr.mu.Unlock()
	ks, ok := fr.states[key]
	return ks, ok
}

func (fr *fakeRelay) authState(r *http.Request) (*kindState, bool) {
	if k := r.Header.Get("X-API-Key"); k != "" {
		if ks, ok := fr.stateForKey(k); ok {
			return ks, true
		}
	}
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		if ks, ok := fr.stateForKey(strings.TrimPrefix(auth, "Bearer ")); ok {
			return ks, true
		}
	}
	return nil, false
}

func (fr *fakeRelay) writeJSON(w http.ResponseWriter, status int, data []byte, etag string) {
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	if status != http.StatusNotModified {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	}
	w.WriteHeader(status)
	if status != http.StatusNotModified {
		_, _ = w.Write(data)
	}
}

func (fr *fakeRelay) serveHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == "/stream/v1/ws/flag/change" {
		fr.serveWS(w, r)
		return
	}
	if path == "/health" || path == "/v1/health/info" || path == "/info" {
		fr.writeJSON(w, http.StatusOK, fr.fx.health, "")
		return
	}
	ks, ok := fr.authState(r)
	if !ok {
		fr.writeJSON(w, http.StatusUnauthorized, fr.fx.unauthorized, "")
		return
	}
	var raw []byte
	if r.Body != nil {
		raw, _ = io.ReadAll(r.Body)
		_ = r.Body.Close()
	}
	if r.Header.Get("Content-Encoding") != "" {
		raw = nil
	}
	if path == "/v1/data/collector" {
		ks.recordEvents(raw)
		fr.writeJSON(w, http.StatusOK, fr.fx.collector, "")
		return
	}
	ks.recordContext(raw)
	val, rev := ks.snapshot()
	etag := `"` + strconv.FormatInt(rev, 10) + `"`
	unchanged := r.Header.Get("If-None-Match") == etag

	switch {
	case path == "/ofrep/v1/evaluate/flags":
		if unchanged {
			fr.writeJSON(w, http.StatusNotModified, nil, etag)
			return
		}
		fr.writeJSON(w, http.StatusOK, renderFixture(fr.fx.ofrepBulk, val, rev), etag)
	case strings.HasPrefix(path, "/ofrep/v1/evaluate/flags/"):
		requested := strings.TrimPrefix(path, "/ofrep/v1/evaluate/flags/")
		if requested != flagKey {
			q, _ := json.Marshal(requested)
			body := []byte(strings.ReplaceAll(fr.fx.ofrepFlagNotFound, "{{FLAG}}", string(q[1:len(q)-1])))
			fr.writeJSON(w, http.StatusNotFound, body, "")
			return
		}
		fr.writeJSON(w, http.StatusOK, renderFixture(fr.fx.ofrepFlag, val, rev), "")
	case path == "/v1/allflags":
		fr.writeJSON(w, http.StatusOK, renderFixture(fr.fx.goffAllFlags, val, rev), "")
	case path == "/v1/feature/"+flagKey+"/eval":
		fr.writeJSON(w, http.StatusOK, renderFixture(fr.fx.goffEval, val, rev), "")
	case path == "/v1/flag/configuration":
		if unchanged {
			fr.writeJSON(w, http.StatusNotModified, nil, etag)
			return
		}
		fr.writeJSON(w, http.StatusOK, renderFixture(fr.fx.goffConfig, val, rev), etag)
	case path == "/v1/flag/change":
		if unchanged {
			fr.writeJSON(w, http.StatusNotModified, nil, etag)
			return
		}
		fr.writeJSON(w, http.StatusOK, renderFixture(fr.fx.goffChange, val, rev), etag)
	default:
		fr.writeJSON(w, http.StatusNotFound, fr.fx.notFound, "")
	}
}

func (fr *fakeRelay) serveWS(w http.ResponseWriter, r *http.Request) {
	apiKey := r.URL.Query().Get("apiKey")
	ks, ok := fr.stateForKey(apiKey)
	if !ok {
		fr.writeJSON(w, http.StatusUnauthorized, fr.fx.unauthorized, "")
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
		!strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") ||
		r.Header.Get("Sec-WebSocket-Version") != "13" ||
		strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key")) == "" {
		http.Error(w, "invalid websocket handshake", http.StatusBadRequest)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	conn, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	fr.wsMu.Lock()
	if fr.wsConns == nil {
		fr.wsMu.Unlock()
		_ = conn.Close()
		return
	}
	fr.wsConns[conn] = struct{}{}
	fr.wsMu.Unlock()
	defer func() {
		fr.wsMu.Lock()
		delete(fr.wsConns, conn)
		fr.wsMu.Unlock()
		_ = conn.Close()
	}()

	// Snapshot before sending 101 so a flip racing the handshake is not lost.
	_, sent := ks.snapshot()

	accept := wsAcceptKey(r.Header.Get("Sec-WebSocket-Key"))
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := buf.WriteString(resp); err != nil {
		return
	}
	if err := buf.Flush(); err != nil {
		return
	}

	var writeMu sync.Mutex
	writeFrame := func(opcode byte, payload []byte) error {
		var frame []byte
		if len(payload) <= 125 {
			frame = make([]byte, 0, 2+len(payload))
			frame = append(frame, 0x80|opcode, byte(len(payload)&0x7f))
		} else {
			frame = make([]byte, 0, 4+len(payload))
			frame = append(frame, 0x80|opcode, 126, byte((len(payload)>>8)&0xff), byte(len(payload)&0xff))
		}
		frame = append(frame, payload...)
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
		_, wErr := conn.Write(frame)
		return wErr
	}

	clientClosed := make(chan struct{})
	go func() {
		defer close(clientClosed)
		for {
			opcode, payload, rErr := readWSFrame(buf)
			if rErr != nil {
				return
			}
			switch opcode {
			case 0x8:
				return
			case 0x9:
				if wErr := writeFrame(0xA, payload); wErr != nil {
					return
				}
			}
		}
	}()

	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-clientClosed:
			_ = writeFrame(0x8, nil)
			return
		case <-ticker.C:
			val, rev := ks.snapshot()
			if rev == sent {
				continue
			}
			sent = rev
			msg := renderFixture(fr.fx.wsUpdate, val, rev)
			if len(msg) > 125 {
				continue
			}
			if err := writeFrame(0x1, msg); err != nil {
				return
			}
		}
	}
}

func readWSFrame(r io.Reader) (byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	opcode := hdr[0] & 0x0f
	masked := hdr[1]&0x80 != 0
	length := uint64(hdr[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if length > 64*1024 {
		return 0, nil, fmt.Errorf("websocket frame too large: %d", length)
	}
	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(r, maskKey[:]); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= maskKey[i%4]
		}
	}
	return opcode, payload, nil
}

// wsAcceptKey computes the RFC 6455 Sec-WebSocket-Accept value using RFC 3174 SHA-1.
func wsAcceptKey(clientKey string) string {
	sum := sha1Digest([]byte(clientKey + websocketGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// sha1Digest implements RFC 3174 SHA-1 for the RFC 6455 WebSocket handshake only.
func sha1Digest(data []byte) [20]byte {
	msgLen := len(data)
	paddedLen := ((msgLen + 9 + 63) / 64) * 64
	buf := make([]byte, paddedLen)
	copy(buf, data)
	buf[msgLen] = 0x80
	binary.BigEndian.PutUint64(buf[paddedLen-8:], uint64(msgLen)*8)

	h0, h1, h2, h3, h4 := uint32(0x67452301), uint32(0xefcdab89),
		uint32(0x98badcfe), uint32(0x10325476), uint32(0xc3d2e1f0)
	var w [80]uint32
	for off := 0; off < paddedLen; off += 64 {
		for i := range 16 {
			w[i] = binary.BigEndian.Uint32(buf[off+i*4:])
		}
		for i := 16; i < 80; i++ {
			w[i] = bits.RotateLeft32(w[i-3]^w[i-8]^w[i-14]^w[i-16], 1)
		}
		a, b, c, d, e := h0, h1, h2, h3, h4
		for i := range 80 {
			var f, k uint32
			switch {
			case i < 20:
				f = (b & c) | ((^b) & d)
				k = 0x5a827999
			case i < 40:
				f = b ^ c ^ d
				k = 0x6ed9eba1
			case i < 60:
				f = (b & c) | (b & d) | (c & d)
				k = 0x8f1bbcdc
			default:
				f = b ^ c ^ d
				k = 0xca62c1d6
			}
			tmp := bits.RotateLeft32(a, 5) + f + e + k + w[i]
			e, d, c, b, a = d, c, bits.RotateLeft32(b, 30), a, tmp
		}
		h0 += a
		h1 += b
		h2 += c
		h3 += d
		h4 += e
	}
	var out [20]byte
	binary.BigEndian.PutUint32(out[0:4], h0)
	binary.BigEndian.PutUint32(out[4:8], h1)
	binary.BigEndian.PutUint32(out[8:12], h2)
	binary.BigEndian.PutUint32(out[12:16], h3)
	binary.BigEndian.PutUint32(out[16:20], h4)
	return out
}

func freeLocalPort() (int, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	_ = ln.Close()
	if !ok {
		return 0, fmt.Errorf("unexpected listener address %T", ln.Addr())
	}
	return addr.Port, nil
}
