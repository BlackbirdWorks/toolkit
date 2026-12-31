package drivercheck_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/drivercheck"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestFakeRelayRoutesAndWebSocketBlackBox(t *testing.T) {
	t.Parallel()

	const flagKey = "selfcheck-flag"
	sampleNonce := base64.StdEncoding.EncodeToString([]byte("the sample nonce"))
	wantAccept := base64.StdEncoding.EncodeToString([]byte{
		0xb3, 0x7a, 0x4f, 0x2c, 0xc0, 0x62, 0x4f, 0x16, 0x90, 0xf6,
		0x46, 0x06, 0xcf, 0x38, 0x59, 0x45, 0xb2, 0xbe, 0xc4, 0xea,
	})

	var (
		mu         sync.Mutex
		relayURL   string
		relayKey   string
		evStep     int
		deleted    bool
		wsResultCh = make(chan error, 1)
		wsGotFlip  atomic.Bool
		wsAccept   atomic.Value
		wsPongOK   atomic.Bool
		routesOK   atomic.Bool
	)
	relayClient := &http.Client{Timeout: 5 * time.Second}

	doAuth := func(method, path, body, ifNoneMatch string) (int, string, string) {
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, relayURL+path, rdr)
		if err != nil {
			return 0, "", ""
		}
		req.Header.Set("Authorization", "Bearer "+relayKey)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		resp, err := relayClient.Do(req)
		if err != nil {
			return 0, "", ""
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header.Get("ETag")
	}

	probeRelay := func() {
		ok := true
		// Health endpoint requires no auth.
		if resp, err := relayClient.Get(relayURL + "/health"); err != nil {
			ok = false
		} else {
			_ = resp.Body.Close()
			ok = ok && assert.Equal(t, http.StatusOK, resp.StatusCode)
		}
		// Missing auth returns 401.
		if resp, err := relayClient.Get(relayURL + "/ofrep/v1/evaluate/flags"); err != nil {
			ok = false
		} else {
			_ = resp.Body.Close()
			ok = ok && assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		}
		// Malformed and missing-context payloads are ignored without breaking the relay.
		st, _, _ := doAuth(http.MethodPost, "/ofrep/v1/evaluate/flags", "{bad", "")
		ok = ok && assert.Equal(t, http.StatusOK, st)
		st, _, _ = doAuth(http.MethodPost, "/ofrep/v1/evaluate/flags", `{"other":1}`, "")
		ok = ok && assert.Equal(t, http.StatusOK, st)

		// Custom+key context extraction and ETag/304 behavior.
		st, _, etag := doAuth(http.MethodPost, "/ofrep/v1/evaluate/flags",
			`{"user":{"key":"u1","custom":{"tier":"vip"}}}`, "")
		ok = ok && assert.Equal(t, http.StatusOK, st)
		st, _, _ = doAuth(http.MethodGet, "/ofrep/v1/evaluate/flags", "", etag)
		ok = ok && assert.Equal(t, http.StatusNotModified, st)

		// Remaining HTTP routes and 404 handling.
		st, _, _ = doAuth(http.MethodGet, "/ofrep/v1/evaluate/flags/missing", "", "")
		ok = ok && assert.Equal(t, http.StatusNotFound, st)
		st, body, _ := doAuth(http.MethodGet, "/v1/allflags", "", "")
		ok = ok && assert.Equal(t, http.StatusOK, st) && assert.Contains(t, body, flagKey)
		st, body, _ = doAuth(http.MethodGet, "/v1/feature/"+flagKey+"/eval", "", "")
		ok = ok && assert.Equal(t, http.StatusOK, st) && assert.Contains(t, body, `"variationType"`)
		st, _, etag = doAuth(http.MethodGet, "/v1/flag/configuration", "", "")
		ok = ok && assert.Equal(t, http.StatusOK, st)
		st, _, _ = doAuth(http.MethodGet, "/v1/flag/configuration", "", etag)
		ok = ok && assert.Equal(t, http.StatusNotModified, st)
		st, _, etag = doAuth(http.MethodGet, "/v1/flag/change", "", "")
		ok = ok && assert.Equal(t, http.StatusOK, st)
		st, _, _ = doAuth(http.MethodGet, "/v1/flag/change", "", etag)
		ok = ok && assert.Equal(t, http.StatusNotModified, st)
		st, _, _ = doAuth(http.MethodGet, "/unknown/route", "", "")
		ok = ok && assert.Equal(t, http.StatusNotFound, st)

		// WebSocket with unknown apiKey returns 401; missing upgrade headers returns 400.
		if resp, err := relayClient.Get(relayURL + "/stream/v1/ws/flag/change?apiKey=wrong"); err != nil {
			ok = false
		} else {
			_ = resp.Body.Close()
			ok = ok && assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		}
		if resp, err := relayClient.Get(relayURL + "/stream/v1/ws/flag/change?apiKey=" + relayKey); err != nil {
			ok = false
		} else {
			_ = resp.Body.Close()
			ok = ok && assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		}

		// Malformed collector JSON is ignored without breaking valid event delivery later.
		st, _, _ = doAuth(http.MethodPost, "/v1/data/collector", "{not json", "")
		ok = ok && assert.Equal(t, http.StatusOK, st)

		routesOK.Store(ok)
	}

	wsReady := make(chan struct{})
	wsConnected := make(chan struct{})
	startWS := func(ctx context.Context, url, key string) {
		go func() {
			defer close(wsReady)
			connectedClosed := false
			markConnected := func() {
				if !connectedClosed {
					connectedClosed = true
					close(wsConnected)
				}
			}
			defer markConnected()
			wsAddr := strings.TrimPrefix(url, "http://")
			var d net.Dialer
			conn, err := d.DialContext(ctx, "tcp", wsAddr)
			if err != nil {
				wsResultCh <- err
				return
			}
			defer func() { _ = conn.Close() }()
			req := "GET /stream/v1/ws/flag/change?apiKey=" + key + " HTTP/1.1\r\n" +
				"Host: " + wsAddr + "\r\n" +
				"Upgrade: websocket\r\n" +
				"Connection: Upgrade\r\n" +
				"Sec-WebSocket-Version: 13\r\n" +
				"Sec-WebSocket-Key: " + sampleNonce + "\r\n\r\n"
			if _, err = conn.Write([]byte(req)); err != nil {
				wsResultCh <- err
				return
			}
			br := bufio.NewReader(conn)
			statusLine, err := br.ReadString('\n')
			if err != nil {
				wsResultCh <- err
				return
			}
			if !strings.Contains(statusLine, "101 Switching Protocols") {
				wsResultCh <- assert.AnError
				return
			}
			for {
				line, lErr := br.ReadString('\n')
				if lErr != nil {
					wsResultCh <- lErr
					return
				}
				if strings.HasPrefix(strings.ToLower(line), "sec-websocket-accept:") {
					_, val, _ := strings.Cut(line, ":")
					wsAccept.Store(strings.TrimSpace(val))
				}
				if line == "\r\n" {
					break
				}
			}
			markConnected()
			// Send a masked empty Ping frame and verify Pong arrives.
			if _, err = conn.Write([]byte{0x89, 0x80, 0x00, 0x00, 0x00, 0x00}); err != nil {
				wsResultCh <- err
				return
			}
			if err = conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
				wsResultCh <- err
				return
			}
			var pongHdr [2]byte
			if _, err = io.ReadFull(br, pongHdr[:]); err != nil {
				wsResultCh <- err
				return
			}
			wsPongOK.Store(pongHdr[0] == 0x8A && pongHdr[1] == 0x00)

			// Wait for the drivercheck flag flip to push an update frame.
			if err = conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				wsResultCh <- err
				return
			}
			var hdr [2]byte
			if _, err = io.ReadFull(br, hdr[:]); err != nil {
				wsResultCh <- err
				return
			}
			payload := make([]byte, int(hdr[1]))
			if _, err = io.ReadFull(br, payload); err != nil {
				wsResultCh <- err
				return
			}
			wsGotFlip.Store(hdr[0] == 0x81 && strings.Contains(string(payload), flagKey))
			wsResultCh <- nil
		}()
	}

	var onceProbe sync.Once
	var onceWS sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/v1/health" {
			_ = json.NewEncoder(w).Encode(drivercheck.HealthResponse{
				Driver: "go",
				Providers: []drivercheck.ProviderInfo{{
					Kind:        "goff-inprocess",
					SDK:         "example.com/p",
					Version:     "1.0.0",
					OpenFeature: drivercheck.LibraryInfo{SDK: "example.com/of", Version: "1.0.0"},
				}},
			})
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/v1/clients/bad" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/v1/clients/goff-inprocess-refused" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"error":{"class":"auth","code":"UNAUTHORIZED","message":"refused"}}`))
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/v1/clients/goff-inprocess" {
			var req drivercheck.CreateRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			relayURL = req.RelayURL
			relayKey = req.APIKey
			mu.Unlock()
			onceProbe.Do(probeRelay)
			_, _ = w.Write([]byte(`{"ready":true}`))
			return
		}
		if r.Method == http.MethodDelete {
			mu.Lock()
			if r.URL.Path == "/v1/clients/goff-inprocess" {
				deleted = true
			}
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/evaluate") {
			mu.Lock()
			isDeleted := deleted && strings.HasPrefix(r.URL.Path, "/v1/clients/goff-inprocess/")
			mu.Unlock()
			if isDeleted {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"NOT_FOUND","message":"deleted"}}`))
				return
			}
			raw, _ := io.ReadAll(r.Body)
			_, body, _ := doAuth(http.MethodPost, "/ofrep/v1/evaluate/flags/"+flagKey, string(raw), "")
			var ans struct {
				Value bool `json:"value"`
			}
			_ = json.Unmarshal([]byte(body), &ans)
			_ = json.NewEncoder(w).Encode(drivercheck.EvalResponse{Value: ans.Value})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/context") {
			raw, _ := io.ReadAll(r.Body)
			_, _, _ = doAuth(http.MethodPost, "/ofrep/v1/evaluate/flags", string(raw), "")
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/events") {
			mu.Lock()
			step := evStep
			evStep++
			u, k := relayURL, relayKey
			mu.Unlock()
			if step == 0 {
				// Complete WebSocket handshake before returning ready, since checkEvents starts FlipDelay next.
				onceWS.Do(func() { startWS(r.Context(), u, k) })
				<-wsConnected
				_, _ = w.Write([]byte(`{"events":[{"type":"ready"}],"last":1}`))
				return
			}
			deadline := time.Now().Add(4 * time.Second)
			for time.Now().Before(deadline) {
				_, body, _ := doAuth(http.MethodPost, "/ofrep/v1/evaluate/flags/"+flagKey, `{"context":{}}`, "")
				if strings.Contains(body, `"value":false`) {
					select {
					case <-wsReady:
					case <-r.Context().Done():
						return
					}
					_, _ = w.Write([]byte(`{"events":[{"type":"configurationChanged"}],"last":2}`))
					return
				}
				timer := time.NewTimer(10 * time.Millisecond)
				select {
				case <-timer.C:
				case <-r.Context().Done():
					timer.Stop()
					return
				}
			}
			_, _ = w.Write([]byte(`{"events":[],"last":1}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/track") {
			var req drivercheck.TrackRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			payload, _ := json.Marshal(map[string]any{
				"events": []map[string]any{{
					"kind":                 "tracking",
					"key":                  req.Name,
					"userKey":              "tracker",
					"trackingEventDetails": req.Details,
				}},
			})
			_, _, _ = doAuth(http.MethodPost, "/v1/data/collector", string(payload), "")
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	rt := &runtime.Runtime{Ctx: t.Context(), Stdout: &stdout, Stderr: &stderr}
	cmd := &drivercheck.Cmd{
		BaseURL:      srv.URL,
		Kinds:        []string{"goff-inprocess"},
		SkipVersions: true,
		EventTimeout: 5 * time.Second,
		LongPollMs:   50,
		FlipDelay:    150 * time.Millisecond,
	}
	require.NoError(t, cmd.Run(rt), "stdout=%s stderr=%s", stdout.String(), stderr.String())

	<-wsReady
	require.NoError(t, <-wsResultCh)
	assert.True(t, routesOK.Load(), "fakeRelay HTTP route checks failed")
	assert.Equal(t, wantAccept, wsAccept.Load(), "RFC 6455 Sec-WebSocket-Accept mismatch")
	assert.True(t, wsPongOK.Load(), "expected Pong frame after Ping")
	assert.True(t, wsGotFlip.Load(), "expected WebSocket text frame containing flag key on flip")
}

func TestFakeRelayWaitEventContextCancelBlackBox(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var (
		mu          sync.Mutex
		evStep      int
		trackCalled atomic.Bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/health":
			_ = json.NewEncoder(w).Encode(drivercheck.HealthResponse{
				Driver: "go",
				Providers: []drivercheck.ProviderInfo{{
					Kind:        "goff",
					SDK:         "example.com/p",
					Version:     "1.0.0",
					OpenFeature: drivercheck.LibraryInfo{SDK: "example.com/of", Version: "1.0.0"},
				}},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/v1/clients/bad":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/clients/goff-refused":
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"error":{"class":"auth","code":"UNAUTHORIZED","message":"refused"}}`))
		case r.Method == http.MethodPut:
			_, _ = w.Write([]byte(`{"ready":true}`))
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/evaluate"):
			_, _ = w.Write([]byte(`{"value":true}`))
		case strings.HasSuffix(r.URL.Path, "/events"):
			mu.Lock()
			step := evStep
			evStep++
			mu.Unlock()
			if step == 0 {
				_, _ = w.Write([]byte(`{"events":[{"type":"ready"}],"last":1}`))
				return
			}
			waitMs := 50
			if n, err := json.Number(r.URL.Query().Get("waitMs")).Int64(); err == nil && n > 0 {
				waitMs = int(n)
			}
			timer := time.NewTimer(time.Duration(waitMs) * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write([]byte(`{"events":[],"last":1}`))
		case strings.HasSuffix(r.URL.Path, "/track"):
			trackCalled.Store(true)
			// Return ok without forwarding to the collector, then cancel context so waitEvent exits promptly.
			go func() {
				timer := time.NewTimer(25 * time.Millisecond)
				defer timer.Stop()
				<-timer.C
				cancel()
			}()
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	start := time.Now()
	rt := &runtime.Runtime{Ctx: ctx, Stdout: io.Discard, Stderr: io.Discard}
	err := (&drivercheck.Cmd{
		BaseURL:      srv.URL,
		Kinds:        []string{"goff"},
		SkipVersions: true,
		EventTimeout: 10 * time.Second,
		LongPollMs:   50,
	}).Run(rt)
	require.Error(t, err)
	assert.True(t, trackCalled.Load(), "expected /track to be reached before waitEvent cancellation")
	assert.ErrorIs(t, ctx.Err(), context.Canceled, "expected context to be canceled by /track timer")
	assert.Less(t, time.Since(start), 3*time.Second, "expected context cancellation to exit waitEvent promptly")
}
