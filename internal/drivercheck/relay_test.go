package drivercheck

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWSAcceptKeyRFC6455(t *testing.T) {
	t.Parallel()
	// Sample values are built at run time.
	sampleNonce := base64.StdEncoding.EncodeToString([]byte("the sample nonce"))
	wantAccept := base64.StdEncoding.EncodeToString([]byte{
		0xb3, 0x7a, 0x4f, 0x2c, 0xc0, 0x62, 0x4f, 0x16, 0x90, 0xf6,
		0x46, 0x06, 0xcf, 0x38, 0x59, 0x45, 0xb2, 0xbe, 0xc4, 0xea,
	})
	assert.Equal(t, wantAccept, wsAcceptKey(sampleNonce))
}

func TestFakeRelayRoutesAndWebSocket(t *testing.T) {
	t.Parallel()
	fr, err := newFakeRelay()
	require.NoError(t, err)
	defer fr.close()

	key := sampleKey("relay-unit")
	ks := fr.registerKey(key)
	client := &http.Client{Timeout: 5 * time.Second}

	// Health endpoint requires no auth.
	resp, err := client.Get(fr.url() + "/health")
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// Missing auth returns 401.
	resp, err = client.Get(fr.url() + "/ofrep/v1/evaluate/flags")
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	doAuth := func(method, path, body, ifNoneMatch string) (int, string, string) {
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, rErr := http.NewRequest(method, fr.url()+path, rdr)
		require.NoError(t, rErr)
		req.Header.Set("Authorization", "Bearer "+key)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		r, dErr := client.Do(req)
		require.NoError(t, dErr)
		defer func() { _ = r.Body.Close() }()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b), r.Header.Get("ETag")
	}

	st, _, etag := doAuth(http.MethodPost, "/ofrep/v1/evaluate/flags",
		`{"user":{"key":"u1","custom":{"tier":"vip"}}}`, "")
	assert.Equal(t, http.StatusOK, st)
	st, _, _ = doAuth(http.MethodGet, "/ofrep/v1/evaluate/flags", "", etag)
	assert.Equal(t, http.StatusNotModified, st)

	st, _, _ = doAuth(http.MethodGet, "/ofrep/v1/evaluate/flags/missing", "", "")
	assert.Equal(t, http.StatusNotFound, st)
	st, body, _ := doAuth(http.MethodGet, "/v1/allflags", "", "")
	assert.Equal(t, http.StatusOK, st)
	assert.Contains(t, body, flagKey)
	st, body, _ = doAuth(http.MethodGet, "/v1/feature/"+flagKey+"/eval", "", "")
	assert.Equal(t, http.StatusOK, st)
	assert.Contains(t, body, `"variationType"`)
	st, _, etag = doAuth(http.MethodGet, "/v1/flag/configuration", "", "")
	assert.Equal(t, http.StatusOK, st)
	st, _, _ = doAuth(http.MethodGet, "/v1/flag/configuration", "", etag)
	assert.Equal(t, http.StatusNotModified, st)
	st, _, etag = doAuth(http.MethodGet, "/v1/flag/change", "", "")
	assert.Equal(t, http.StatusOK, st)
	st, _, _ = doAuth(http.MethodGet, "/v1/flag/change", "", etag)
	assert.Equal(t, http.StatusNotModified, st)
	st, _, _ = doAuth(http.MethodGet, "/unknown/route", "", "")
	assert.Equal(t, http.StatusNotFound, st)

	// Verify custom+key context extraction.
	ctxs := ks.contextsSince(0)
	require.NotEmpty(t, ctxs)
	var got map[string]any
	require.NoError(t, json.Unmarshal(ctxs[0], &got))
	assert.Equal(t, "u1", got["targetingKey"])
	assert.Equal(t, "vip", got["tier"])

	// Verify WebSocket upgrade and flag-flip update frame.
	wsAddr := strings.TrimPrefix(fr.url(), "http://")
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "tcp", wsAddr)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	sampleNonce := base64.StdEncoding.EncodeToString([]byte("the sample nonce"))
	req := "GET /stream/v1/ws/flag/change?apiKey=" + key + " HTTP/1.1\r\n" +
		"Host: " + wsAddr + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Version: 13\r\n" +
		"Sec-WebSocket-Key: " + sampleNonce + "\r\n\r\n"
	_, err = conn.Write([]byte(req))
	require.NoError(t, err)
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	require.NoError(t, err)
	assert.Contains(t, statusLine, "101 Switching Protocols")
	for {
		line, lErr := br.ReadString('\n')
		require.NoError(t, lErr)
		if line == "\r\n" {
			break
		}
	}
	// Send a masked empty Ping frame and verify Pong arrives before flag-flip update.
	_, err = conn.Write([]byte{0x89, 0x80, 0x00, 0x00, 0x00, 0x00})
	require.NoError(t, err)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
	var pongHdr [2]byte
	_, err = io.ReadFull(br, pongHdr[:])
	require.NoError(t, err)
	assert.Equal(t, byte(0x8A), pongHdr[0])
	assert.Equal(t, byte(0x00), pongHdr[1])

	ks.flip()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
	var hdr [2]byte
	_, err = io.ReadFull(br, hdr[:])
	require.NoError(t, err)
	assert.Equal(t, byte(0x81), hdr[0])
	payload := make([]byte, int(hdr[1]))
	_, err = io.ReadFull(br, payload)
	require.NoError(t, err)
	assert.Contains(t, string(payload), flagKey)
}

func TestFakeRelayEdgeCases(t *testing.T) {
	t.Parallel()
	fr, err := newFakeRelay()
	require.NoError(t, err)
	defer fr.close()

	key := sampleKey("edge")
	ks := fr.registerKey(key)

	// waitEvent returns false on timeout without sleeping.
	ev, ok := ks.waitEvent(t.Context(), "never-arrives", 15*time.Millisecond)
	assert.False(t, ok)
	assert.Nil(t, ev)

	// waitEvent exits promptly on context cancellation.
	cCtx, cancel := context.WithCancel(t.Context())
	cancel()
	ev, ok = ks.waitEvent(cCtx, "never-arrives", 5*time.Second)
	assert.False(t, ok)
	assert.Nil(t, ev)

	// contextsSince with past-end mark returns nil.
	assert.Nil(t, ks.contextsSince(999))

	// recordEvents ignores malformed JSON and stores valid events.
	ks.recordEvents([]byte("{not json"))
	ks.recordEvents([]byte(`{"events":[{"kind":"tracking","key":"ev1"}]}`))
	ev, ok = ks.waitEvent(t.Context(), "ev1", 500*time.Millisecond)
	require.True(t, ok)
	assert.Equal(t, "tracking", ev["kind"])

	// WebSocket with unknown apiKey returns 401.
	client := &http.Client{Timeout: 2 * time.Second}
	req, rErr := http.NewRequest(http.MethodGet, fr.url()+"/stream/v1/ws/flag/change?apiKey=wrong", nil)
	require.NoError(t, rErr)
	resp, dErr := client.Do(req)
	require.NoError(t, dErr)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	// WebSocket missing upgrade headers returns 400.
	badWSReq, rErr := http.NewRequest(http.MethodGet, fr.url()+"/stream/v1/ws/flag/change?apiKey="+key, nil)
	require.NoError(t, rErr)
	badWSResp, dErr := client.Do(badWSReq)
	require.NoError(t, dErr)
	_ = badWSResp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, badWSResp.StatusCode)

	// Malformed JSON and missing context extraction branches return nil.
	assert.Nil(t, extractContextJSON([]byte("{bad")))
	assert.Nil(t, extractContextJSON([]byte(`{"other":1}`)))
	assert.JSONEq(t, `{"targetingKey":"x"}`, string(extractContextJSON([]byte(`{"context":{"targetingKey":"x"}}`))))
}
