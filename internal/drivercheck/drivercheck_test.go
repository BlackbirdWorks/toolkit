package drivercheck_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/drivercheck"
	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

type stubDriver struct {
	driver    string
	providers []drivercheck.ProviderInfo
	mu        sync.Mutex
	clients   map[string]drivercheck.CreateRequest
	events    map[string]int
	relayHTTP *http.Client
	delay     time.Duration
}

func newStubDriver(driver string, providers []drivercheck.ProviderInfo) *httptest.Server {
	s := &stubDriver{
		driver:    driver,
		providers: providers,
		clients:   make(map[string]drivercheck.CreateRequest),
		events:    make(map[string]int),
		relayHTTP: &http.Client{Timeout: 5 * time.Second},
	}
	return httptest.NewServer(http.HandlerFunc(s.serve))
}

func (s *stubDriver) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet && r.URL.Path == "/v1/health" {
		_ = json.NewEncoder(w).Encode(drivercheck.HealthResponse{
			Driver:    s.driver,
			Providers: s.providers,
		})
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/v1/clients/") {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"NOT_FOUND","message":"unknown route"}}`))
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/v1/clients/")
	kind, action, hasAction := strings.Cut(rest, "/")
	if !hasAction {
		s.serveClientLifecycle(w, r, kind)
		return
	}
	s.serveClientAction(w, r, kind, action)
}

func (s *stubDriver) serveClientLifecycle(w http.ResponseWriter, r *http.Request, kind string) {
	switch r.Method {
	case http.MethodPut:
		raw, _ := io.ReadAll(r.Body)
		var req drivercheck.CreateRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"BAD_REQUEST","message":"invalid json"}}`))
			return
		}
		if strings.HasSuffix(kind, "-refused") {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"error":{"class":"auth","code":"UNAUTHORIZED","message":"refused"}}`))
			return
		}
		s.mu.Lock()
		s.clients[kind] = req
		s.events[kind] = 0
		s.mu.Unlock()
		_, _ = w.Write([]byte(`{"ready":true}`))
	case http.MethodDelete:
		s.mu.Lock()
		delete(s.clients, kind)
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *stubDriver) serveClientAction(w http.ResponseWriter, r *http.Request, kind, action string) {
	s.mu.Lock()
	cfg, exists := s.clients[kind]
	s.mu.Unlock()
	if !exists {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"NOT_FOUND","message":"missing client"}}`))
		return
	}
	if s.delay > 0 {
		timer := time.NewTimer(s.delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-r.Context().Done():
			return
		}
	}
	switch action {
	case "evaluate":
		s.serveEvaluate(w, r, cfg)
	case "context":
		raw, _ := io.ReadAll(r.Body)
		s.forwardToRelay(cfg, "/ofrep/v1/evaluate/flags", raw)
		_, _ = w.Write([]byte(`{"ok":true}`))
	case "events":
		s.serveEvents(w, r, kind, cfg)
	case "track":
		s.serveTrack(w, r, kind, cfg)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *stubDriver) serveEvaluate(w http.ResponseWriter, r *http.Request, cfg drivercheck.CreateRequest) {
	raw, _ := io.ReadAll(r.Body)
	respBytes := s.forwardToRelay(cfg, "/ofrep/v1/evaluate/flags/selfcheck-flag", raw)
	var ans struct {
		Value bool `json:"value"`
	}
	_ = json.Unmarshal(respBytes, &ans)
	_ = json.NewEncoder(w).Encode(drivercheck.EvalResponse{Value: ans.Value})
}

func (s *stubDriver) serveEvents(w http.ResponseWriter, r *http.Request, kind string, cfg drivercheck.CreateRequest) {
	after := r.URL.Query().Get("after")
	s.mu.Lock()
	step := s.events[kind]
	s.events[kind] = step + 1
	s.mu.Unlock()
	if after == "0" || step == 0 {
		_, _ = w.Write([]byte(`{"events":[{"type":"ready"}],"last":1}`))
		return
	}
	changeKind := (s.driver == "js" && (kind == "ofrep-web" || kind == "goff-inprocess" || kind == "goff-web")) ||
		(kind == "goff-inprocess")
	if changeKind {
		// Poll relay until value flips or timeout.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			ans := s.forwardToRelay(cfg, "/ofrep/v1/evaluate/flags/selfcheck-flag", []byte(`{"context":{}}`))
			if strings.Contains(string(ans), `"value":false`) {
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
	waitStr := r.URL.Query().Get("waitMs")
	waitMs := 500
	if n, err := json.Number(waitStr).Int64(); err == nil && n > 0 {
		waitMs = int(n)
	}
	timer := time.NewTimer(time.Duration(waitMs) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-r.Context().Done():
	}
	_, _ = w.Write([]byte(`{"events":[],"last":1}`))
}

func (s *stubDriver) serveTrack(w http.ResponseWriter, r *http.Request, kind string, cfg drivercheck.CreateRequest) {
	supported := (s.driver == "js" && (kind == "goff" || kind == "goff-inprocess" || kind == "goff-web")) ||
		((s.driver == "go" || s.driver == "java" || s.driver == "dotnet") && (kind == "goff" || kind == "goff-inprocess"))
	if !supported {
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = w.Write([]byte(`{"error":{"code":"NOT_SUPPORTED","message":"no tracking"}}`))
		return
	}
	var req drivercheck.TrackRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	user := "tracker"
	if kind == "ofrep-web" || kind == "goff-web" {
		user = "alice"
	}
	payload, _ := json.Marshal(map[string]any{
		"events": []map[string]any{{
			"kind":                 "tracking",
			"key":                  req.Name,
			"userKey":              user,
			"trackingEventDetails": req.Details,
		}},
	})
	s.forwardToRelay(cfg, "/v1/data/collector", payload)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func (s *stubDriver) forwardToRelay(cfg drivercheck.CreateRequest, path string, body []byte) []byte {
	req, err := http.NewRequest(http.MethodPost, cfg.RelayURL+path, bytes.NewReader(body))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", cfg.APIKey)
	resp, err := s.relayHTTP.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	return data
}

func TestHelperHealth503(t *testing.T) {
	port := os.Getenv("HELPER_503_PORT")
	if port == "" {
		return
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:"+port)
	if err != nil {
		return
	}
	if rf := os.Getenv("HELPER_503_READY"); rf != "" {
		_ = os.WriteFile(rf, []byte("ok"), 0o600)
	}
	defer func() { _ = ln.Close() }()
	srv := &http.Server{
		ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("down"))
		}),
	}
	_ = srv.Serve(ln)
}

func TestParseLockfile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tests := []struct {
		name    string
		driver  string
		file    string
		content string
		wantKey string
		wantVer string
		wantErr bool
	}{
		{
			name:    "go",
			driver:  "go",
			file:    "go.mod",
			content: "module example.com/d\nrequire github.com/open-feature/go-sdk v1.21.0\n",
			wantKey: "github.com/open-feature/go-sdk",
			wantVer: "1.21.0",
		},
		{
			name:    "js",
			driver:  "js",
			file:    "package-lock.json",
			content: `{"packages":{"":{"version":"1.0.0"},"node_modules/@openfeature/server-sdk":{"version":"1.23.0"}}}`,
			wantKey: "@openfeature/server-sdk",
			wantVer: "1.23.0",
		},
		{
			name:    "python",
			driver:  "python",
			file:    "requirements.txt",
			content: "openfeature-provider-ofrep==0.3.0 \\\n    --hash=sha256:abc\n",
			wantKey: "openfeature-provider-ofrep",
			wantVer: "0.3.0",
		},
		{
			name:    "java",
			driver:  "java",
			file:    "pom.xml",
			content: `<project><dependencies><dependency><groupId>dev.openfeature</groupId><artifactId>sdk</artifactId><version>1.23.0</version></dependency></dependencies></project>`,
			wantKey: "dev.openfeature:sdk",
			wantVer: "1.23.0",
		},
		{
			name:    "dotnet",
			driver:  "dotnet",
			file:    "packages.lock.json",
			content: `{"dependencies":{"net11.0":{"OpenFeature":{"resolved":"2.14.2"}}}}`,
			wantKey: "OpenFeature",
			wantVer: "2.14.2",
		},
		{
			name:    "dotnet rejects multiple target frameworks",
			driver:  "dotnet",
			file:    "packages.lock.json",
			content: `{"dependencies":{"net9.0":{},"net11.0":{}}}`,
			wantErr: true,
		},
		{
			name:    "unknown driver",
			driver:  "zig",
			file:    "zig.lock",
			content: "",
			wantErr: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := filepath.Join(dir, tc.name+"-"+tc.file)
			require.NoError(t, os.WriteFile(p, []byte(tc.content), 0o600))
			pins, err := drivercheck.ParseLockfile(tc.driver, p)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantVer, pins[tc.wantKey])
		})
	}
}

func TestDriverCheckContract(t *testing.T) {
	t.Parallel()

	jsProvs := []drivercheck.ProviderInfo{
		{
			Kind:        "ofrep-web",
			SDK:         "@openfeature/ofrep-web-provider",
			Version:     "0.4.3",
			OpenFeature: drivercheck.LibraryInfo{SDK: "@openfeature/web-sdk", Version: "1.10.0"},
		},
		{
			Kind:        "ofrep-server",
			SDK:         "@openfeature/ofrep-provider",
			Version:     "0.2.5",
			OpenFeature: drivercheck.LibraryInfo{SDK: "@openfeature/server-sdk", Version: "1.23.0"},
		},
		{
			Kind:        "goff",
			SDK:         "@openfeature/go-feature-flag-provider",
			Version:     "2.3.1",
			OpenFeature: drivercheck.LibraryInfo{SDK: "@openfeature/server-sdk", Version: "1.23.0"},
		},
		{
			Kind:        "goff-web",
			SDK:         "@openfeature/go-feature-flag-web-provider",
			Version:     "0.2.11",
			OpenFeature: drivercheck.LibraryInfo{SDK: "@openfeature/web-sdk", Version: "1.10.0"},
		},
	}

	t.Run("concurrent check passes with lockfile, json, and providers-out", func(t *testing.T) {
		t.Parallel()
		srv := newStubDriver("js", jsProvs)
		defer srv.Close()

		dir := t.TempDir()
		lockPath := filepath.Join(dir, "package-lock.json")
		lock := `{"packages":{` +
			`"node_modules/@openfeature/ofrep-web-provider":{"version":"0.4.3"},` +
			`"node_modules/@openfeature/ofrep-provider":{"version":"0.2.5"},` +
			`"node_modules/@openfeature/go-feature-flag-provider":{"version":"2.3.1"},` +
			`"node_modules/@openfeature/go-feature-flag-web-provider":{"version":"0.2.11"},` +
			`"node_modules/@openfeature/web-sdk":{"version":"1.10.0"},` +
			`"node_modules/@openfeature/server-sdk":{"version":"1.23.0"}}}`
		require.NoError(t, os.WriteFile(lockPath, []byte(lock), 0o600))
		outPath := filepath.Join(dir, "providers.json")

		var stdout, stderr bytes.Buffer
		rt := &runtime.Runtime{Ctx: context.Background(), Stdout: &stdout, Stderr: &stderr}
		cmd := &drivercheck.Cmd{
			BaseURL:      srv.URL,
			Kinds:        []string{"ofrep-web", "ofrep-server", "goff", "goff-web"},
			Lock:         lockPath,
			ProvidersOut: outPath,
			JSON:         true,
			EventTimeout: 5 * time.Second,
			LongPollMs:   50,
			FlipDelay:    20 * time.Millisecond,
		}
		require.NoError(t, cmd.Run(rt))

		var rep drivercheck.Report
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &rep))
		assert.Equal(t, "js", rep.Driver)
		assert.Equal(t, 0, rep.Failed)
		provBytes, err := os.ReadFile(outPath)
		require.NoError(t, err)
		assert.Contains(t, string(provBytes), "ofrep-web")
	})

	t.Run("missing image and base-url returns usage error", func(t *testing.T) {
		t.Parallel()
		rt := &runtime.Runtime{Ctx: context.Background(), Stdout: io.Discard, Stderr: io.Discard}
		err := (&drivercheck.Cmd{}).Run(rt)
		assert.Equal(t, runtime.ExitUsage, runtime.ExitCodeOf(err))
		err = (&drivercheck.Cmd{BaseURL: "http://127.0.0.1:1"}).Run(rt)
		assert.Equal(t, runtime.ExitUsage, runtime.ExitCodeOf(err))
	})

	t.Run("version mismatch and missing kind fail with exit 1", func(t *testing.T) {
		t.Parallel()
		srv := newStubDriver("go", []drivercheck.ProviderInfo{
			{
				Kind:        "ofrep",
				SDK:         "github.com/open-feature/go-sdk-contrib/providers/ofrep",
				Version:     "0.1.7",
				OpenFeature: drivercheck.LibraryInfo{SDK: "github.com/open-feature/go-sdk", Version: "1.21.0"},
			},
		})
		defer srv.Close()

		dir := t.TempDir()
		goMod := filepath.Join(dir, "go.mod")
		require.NoError(t, os.WriteFile(goMod, []byte("require github.com/open-feature/go-sdk v1.20.0\n"), 0o600))
		var stdout bytes.Buffer
		rt := &runtime.Runtime{Ctx: context.Background(), Stdout: &stdout, Stderr: io.Discard}
		cmd := &drivercheck.Cmd{
			BaseURL:      srv.URL,
			Kinds:        []string{"ofrep", "goff"},
			Lock:         goMod,
			LongPollMs:   20,
			EventTimeout: 2 * time.Second,
			FlipDelay:    10 * time.Millisecond,
		}
		err := cmd.Run(rt)
		assert.Equal(t, runtime.ExitFailure, runtime.ExitCodeOf(err))
		assert.Contains(t, stdout.String(), "FAIL kinds")
		assert.Contains(t, stdout.String(), "FAIL versions")
	})

	t.Run("docker lifecycle via fake docker", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		fakeDocker := filepath.Join(dir, "fake-docker")
		testhelpers.WriteExec(t, fakeDocker, `#!/bin/sh
case "$1" in
  run) echo "cid-1" ;;
  inspect) echo "healthy 10001:10001" ;;
  rm) exit 0 ;;
  logs) echo "container log" ;;
esac
`)
		// Wait: with fake docker, no real server listens on the random port, so health succeeds
		// and GET /v1/health fails, verifying docker start/inspect/rm and dumpLogs all ran cleanly.
		var stderr bytes.Buffer
		rt := &runtime.Runtime{Ctx: context.Background(), Stdout: io.Discard, Stderr: &stderr}
		cmd := &drivercheck.Cmd{
			Image:         "ofrep-providers/test:local",
			Docker:        fakeDocker,
			SkipVersions:  true,
			HealthTimeout: 2 * time.Second,
			PollInterval:  0,
		}
		err := cmd.Run(rt)
		require.ErrorContains(t, err, "GET /v1/health")
		assert.Contains(t, stderr.String(), "container log")

		// Also verify dumpLogs runs when runContract returns rep.Failed > 0 (not just transport error).
		var failStderr bytes.Buffer
		var failStdout bytes.Buffer
		helperDocker := filepath.Join(dir, "docker-503")
		readyFile := filepath.Join(dir, "ready-503")
		pidFile := filepath.Join(dir, "pid-503")
		testhelpers.WriteExec(t, helperDocker, fmt.Sprintf(`#!/bin/sh
case "$1" in
  run)
    port=""
    prev=""
    for a in "$@"; do
      if [ "$prev" = "-e" ]; then port="${a#PORT=}"; fi
      prev="$a"
    done
    HELPER_503_PORT="$port" HELPER_503_READY=%q %q -test.run=^TestHelperHealth503$ >/dev/null 2>&1 &
    echo $! > %q
    echo "cid-503"
    ;;
  inspect)
    if [ -f %q ]; then echo "healthy 10001:10001"; else echo "starting 10001:10001"; fi
    ;;
  logs) echo "contract-fail-marker" ;;
  rm)
    if [ -f %q ]; then kill "$(cat %q)" 2>/dev/null || true; fi
    ;;
esac
`, readyFile, os.Args[0], pidFile, readyFile, pidFile, pidFile))
		err = (&drivercheck.Cmd{
			Image:         "ofrep-providers/fail:local",
			Docker:        helperDocker,
			SkipVersions:  true,
			HealthTimeout: 2 * time.Second,
			PollInterval:  10 * time.Millisecond,
		}).Run(&runtime.Runtime{Ctx: context.Background(), Stdout: &failStdout, Stderr: &failStderr})
		assert.Equal(t, runtime.ExitFailure, runtime.ExitCodeOf(err))
		assert.Contains(t, failStdout.String(), "FAIL health")
		assert.Contains(t, failStderr.String(), "contract-fail-marker")

		// Verify --skip-versions cannot be combined with --lock or --root.
		err = (&drivercheck.Cmd{BaseURL: "http://127.0.0.1:1", SkipVersions: true, Lock: "go.mod"}).Run(rt)
		assert.Equal(t, runtime.ExitUsage, runtime.ExitCodeOf(err))
		err = (&drivercheck.Cmd{BaseURL: "http://127.0.0.1:1", SkipVersions: true, Root: dir}).Run(rt)
		assert.Equal(t, runtime.ExitUsage, runtime.ExitCodeOf(err))
	})

	t.Run("huge int fits exact big.Int json", func(t *testing.T) {
		t.Parallel()
		v := new(big.Int).Lsh(big.NewInt(1), 70)
		b, err := json.Marshal(v)
		require.NoError(t, err)
		assert.Equal(t, "1180591620717411303424", string(b))
	})

	t.Run("lockfile auto-discovery via --root for all drivers", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			driver string
			rel    string
			body   string
			prov   drivercheck.ProviderInfo
		}{
			{
				driver: "go",
				rel:    filepath.Join("go", "go.mod"),
				body:   "require example.com/p v1.2.3\nrequire example.com/of v2.0.0\n",
				prov: drivercheck.ProviderInfo{
					Kind:        "ofrep",
					SDK:         "example.com/p",
					Version:     "1.2.3",
					OpenFeature: drivercheck.LibraryInfo{SDK: "example.com/of", Version: "2.0.0"},
				},
			},
			{
				driver: "js",
				rel:    filepath.Join("js", "package-lock.json"),
				body:   `{"packages":{"node_modules/p":{"version":"1.2.3"},"node_modules/of":{"version":"2.0.0"}}}`,
				prov: drivercheck.ProviderInfo{
					Kind:        "ofrep-server",
					SDK:         "p",
					Version:     "1.2.3",
					OpenFeature: drivercheck.LibraryInfo{SDK: "of", Version: "2.0.0"},
				},
			},
			{
				driver: "python",
				rel:    filepath.Join("python", "requirements.txt"),
				body:   "p==1.2.3\nof==2.0.0\n",
				prov: drivercheck.ProviderInfo{
					Kind:        "ofrep",
					SDK:         "p",
					Version:     "1.2.3",
					OpenFeature: drivercheck.LibraryInfo{SDK: "of", Version: "2.0.0"},
				},
			},
			{
				driver: "java",
				rel:    filepath.Join("java", "pom.xml"),
				body:   `<project><dependencies><dependency><groupId>g</groupId><artifactId>p</artifactId><version>1.2.3</version></dependency><dependency><groupId>g</groupId><artifactId>of</artifactId><version>2.0.0</version></dependency></dependencies></project>`,
				prov: drivercheck.ProviderInfo{
					Kind:        "ofrep",
					SDK:         "g:p",
					Version:     "1.2.3",
					OpenFeature: drivercheck.LibraryInfo{SDK: "g:of", Version: "2.0.0"},
				},
			},
			{
				driver: "dotnet",
				rel:    filepath.Join("dotnet", "packages.lock.json"),
				body:   `{"dependencies":{"net11.0":{"p":{"resolved":"1.2.3"},"of":{"resolved":"2.0.0"}}}}`,
				prov: drivercheck.ProviderInfo{
					Kind:        "ofrep",
					SDK:         "p",
					Version:     "1.2.3",
					OpenFeature: drivercheck.LibraryInfo{SDK: "of", Version: "2.0.0"},
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.driver, func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				lockFile := filepath.Join(root, tc.rel)
				require.NoError(t, os.MkdirAll(filepath.Dir(lockFile), 0o750))
				require.NoError(t, os.WriteFile(lockFile, []byte(tc.body), 0o600))
				srv := newStubDriver(tc.driver, []drivercheck.ProviderInfo{tc.prov})
				defer srv.Close()
				var stdout bytes.Buffer
				rt := &runtime.Runtime{Ctx: context.Background(), Stdout: &stdout, Stderr: io.Discard}
				cmd := &drivercheck.Cmd{
					BaseURL:      srv.URL,
					Root:         root,
					Sequential:   true,
					LongPollMs:   20,
					EventTimeout: 2 * time.Second,
					FlipDelay:    10 * time.Millisecond,
				}
				require.NoError(t, cmd.Run(rt))
				assert.Contains(t, stdout.String(), "ok   versions")
			})
		}
	})

	t.Run("contract failures cover error paths", func(t *testing.T) {
		t.Parallel()
		faults := []struct {
			name    string
			driver  string
			handler func(w http.ResponseWriter, r *http.Request)
			wantOut string
			wantErr bool
		}{
			{
				name: "unhealthy status",
				handler: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte("down"))
				},
				wantOut: "FAIL health",
			},
			{
				name: "malformed body not 400 and invalid version",
				handler: func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v1/health" {
						_, _ = w.Write(
							[]byte(
								`{"driver":"go","providers":[{"kind":"ofrep","sdk":"s","version":"not-a-ver","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
							),
						)
						return
					}
					w.WriteHeader(http.StatusOK)
				},
				wantOut: "FAIL malformed-body",
			},
			{
				name: "create fails",
				handler: func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v1/health" {
						_, _ = w.Write(
							[]byte(
								`{"driver":"go","providers":[{"kind":"ofrep","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
							),
						)
						return
					}
					if r.URL.Path == "/v1/clients/bad" {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
						return
					}
					w.WriteHeader(http.StatusInternalServerError)
				},
				wantOut: "create: status=500",
			},
			{
				name: "evaluate fails after create",
				handler: func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.URL.Path == "/v1/health":
						_, _ = w.Write(
							[]byte(
								`{"driver":"go","providers":[{"kind":"ofrep","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
							),
						)
					case r.URL.Path == "/v1/clients/bad":
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
					case r.Method == http.MethodPut && r.URL.Path == "/v1/clients/ofrep":
						_, _ = w.Write([]byte(`{"ready":true}`))
					case strings.HasSuffix(r.URL.Path, "/evaluate"):
						_, _ = w.Write([]byte(`{"value":false}`))
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				},
				wantOut: "evaluate: status=200",
			},
			{
				name: "missing ready event",
				handler: func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.URL.Path == "/v1/health":
						_, _ = w.Write(
							[]byte(
								`{"driver":"go","providers":[{"kind":"ofrep","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
							),
						)
					case r.URL.Path == "/v1/clients/bad":
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
					case r.Method == http.MethodPut:
						_, _ = w.Write([]byte(`{"ready":true}`))
					case strings.HasSuffix(r.URL.Path, "/evaluate"):
						_, _ = w.Write([]byte(`{"value":true}`))
					case strings.HasSuffix(r.URL.Path, "/events"):
						_, _ = w.Write([]byte(`{"events":[],"last":0}`))
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				},
				wantOut: "ready event",
			},
			{
				name: "track expected 501 got 200",
				handler: func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.URL.Path == "/v1/health":
						_, _ = w.Write(
							[]byte(
								`{"driver":"go","providers":[{"kind":"ofrep","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
							),
						)
					case r.URL.Path == "/v1/clients/bad":
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
					case r.Method == http.MethodPut:
						_, _ = w.Write([]byte(`{"ready":true}`))
					case strings.HasSuffix(r.URL.Path, "/evaluate"):
						_, _ = w.Write([]byte(`{"value":true}`))
					case strings.HasSuffix(r.URL.Path, "/events"):
						if r.URL.Query().Get("after") == "0" {
							_, _ = w.Write([]byte(`{"events":[{"type":"ready"}],"last":1}`))
							return
						}
						timer := time.NewTimer(25 * time.Millisecond)
						<-timer.C
						_, _ = w.Write([]byte(`{"events":[],"last":1}`))
					case strings.HasSuffix(r.URL.Path, "/track"):
						_, _ = w.Write([]byte(`{"ok":true}`))
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				},
				wantOut: "track expected 501 NOT_SUPPORTED",
			},
			{
				name: "missing configurationChanged event",
				handler: func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.URL.Path == "/v1/health":
						_, _ = w.Write(
							[]byte(
								`{"driver":"go","providers":[{"kind":"goff-inprocess","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
							),
						)
					case r.URL.Path == "/v1/clients/bad":
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
					case r.Method == http.MethodPut:
						_, _ = w.Write([]byte(`{"ready":true}`))
					case strings.HasSuffix(r.URL.Path, "/evaluate"):
						_, _ = w.Write([]byte(`{"value":true}`))
					case strings.HasSuffix(r.URL.Path, "/events"):
						if r.URL.Query().Get("after") == "0" {
							_, _ = w.Write([]byte(`{"events":[{"type":"ready"}],"last":1}`))
							return
						}
						_, _ = w.Write([]byte(`{"events":[],"last":1}`))
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				},
				wantOut: "no configurationChanged event",
			},
			{
				name: "refused key and delete failure",
				handler: func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.URL.Path == "/v1/health":
						_, _ = w.Write(
							[]byte(
								`{"driver":"go","providers":[{"kind":"ofrep","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
							),
						)
					case r.URL.Path == "/v1/clients/bad":
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
					case r.URL.Path == "/v1/clients/ofrep-refused":
						w.WriteHeader(http.StatusUnprocessableEntity)
						_, _ = w.Write([]byte(`{"error":{}}`))
					case r.Method == http.MethodPut:
						_, _ = w.Write([]byte(`{"ready":true}`))
					case strings.HasSuffix(r.URL.Path, "/evaluate"):
						_, _ = w.Write([]byte(`{"value":true}`))
					case strings.HasSuffix(r.URL.Path, "/events"):
						if r.URL.Query().Get("after") == "0" {
							_, _ = w.Write([]byte(`{"events":[{"type":"ready"}],"last":1}`))
							return
						}
						timer := time.NewTimer(25 * time.Millisecond)
						<-timer.C
						_, _ = w.Write([]byte(`{"events":[],"last":1}`))
					case strings.HasSuffix(r.URL.Path, "/track"):
						w.WriteHeader(http.StatusNotImplemented)
						_, _ = w.Write([]byte(`{"error":{"code":"NOT_SUPPORTED","message":"no"}}`))
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				},
				wantOut: "typed context never reached relay",
			},
			{
				name: "unknown driver in --root fails with error",
				handler: func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write(
						[]byte(
							`{"driver":"unknown","providers":[{"kind":"ofrep","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
						),
					)
				},
				wantErr: true,
			},
		}
		for _, tc := range faults {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				srv := httptest.NewServer(http.HandlerFunc(tc.handler))
				defer srv.Close()
				var stdout bytes.Buffer
				rt := &runtime.Runtime{Ctx: context.Background(), Stdout: &stdout, Stderr: io.Discard}
				cmd := &drivercheck.Cmd{
					BaseURL:      srv.URL,
					Root:         t.TempDir(),
					LongPollMs:   20,
					EventTimeout: 60 * time.Millisecond,
					FlipDelay:    10 * time.Millisecond,
				}
				if tc.name == "malformed body not 400 and invalid version" {
					cmd.Lock = filepath.Join(t.TempDir(), "missing.mod")
					cmd.Root = ""
				} else if tc.name != "unknown driver in --root fails with error" {
					cmd.Root = ""
					cmd.SkipVersions = true
				}
				err := cmd.Run(rt)
				require.Error(t, err)
				if !tc.wantErr {
					assert.Equal(t, runtime.ExitFailure, runtime.ExitCodeOf(err))
					assert.Contains(t, stdout.String(), tc.wantOut)
				}
			})
		}
	})

	t.Run("docker unhealthy dumps logs and start failure returns error", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		unhealthy := filepath.Join(dir, "docker-unhealthy")
		testhelpers.WriteExec(t, unhealthy, `#!/bin/sh
case "$1" in
  run) echo "cid-2" ;;
  inspect) echo "unhealthy 10001:10001" ;;
  logs) echo "boom-log" ;;
  rm) exit 0 ;;
esac
`)
		var stderr bytes.Buffer
		rt := &runtime.Runtime{Ctx: context.Background(), Stdout: io.Discard, Stderr: &stderr}
		err := (&drivercheck.Cmd{
			Image:         "ofrep-providers/test:local",
			Docker:        unhealthy,
			SkipVersions:  true,
			HealthTimeout: 2 * time.Second,
		}).Run(rt)
		require.ErrorContains(t, err, "unhealthy")
		assert.Contains(t, stderr.String(), "boom-log")

		failStart := filepath.Join(dir, "docker-fail")
		testhelpers.WriteExec(t, failStart, "#!/bin/sh\necho 'no image' >&2\nexit 1\n")
		err = (&drivercheck.Cmd{
			Image:        "ofrep-providers/missing:local",
			Docker:       failStart,
			SkipVersions: true,
		}).Run(rt)
		require.ErrorContains(t, err, "start container")

		exited := filepath.Join(dir, "docker-exited")
		testhelpers.WriteExec(t, exited, `#!/bin/sh
case "$1" in
  run) echo "cid-3" ;;
  inspect) echo "exited 10001:10001" ;;
  logs) echo "exit-log" ;;
  rm) exit 0 ;;
esac
`)
		err = (&drivercheck.Cmd{
			Image:         "ofrep-providers/exited:local",
			Docker:        exited,
			SkipVersions:  true,
			HealthTimeout: 2 * time.Second,
		}).Run(rt)
		require.ErrorContains(t, err, "exited")

		timeoutDocker := filepath.Join(dir, "docker-timeout")
		testhelpers.WriteExec(t, timeoutDocker, `#!/bin/sh
case "$1" in
  run) echo "cid-4" ;;
  inspect) echo "starting 10001:10001" ;;
  logs) echo "still-starting" ;;
  rm) exit 0 ;;
esac
`)
		err = (&drivercheck.Cmd{
			Image:         "ofrep-providers/slow:local",
			Docker:        timeoutDocker,
			SkipVersions:  true,
			HealthTimeout: 30 * time.Millisecond,
			PollInterval:  10 * time.Millisecond,
		}).Run(rt)
		require.ErrorContains(t, err, "did not become healthy")

		// Invalid SDK version format in lockfile comparison.
		badVerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/health" {
				_, _ = w.Write(
					[]byte(
						`{"driver":"go","providers":[{"kind":"ofrep","sdk":"s","version":"v1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
					),
				)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
		}))
		defer badVerSrv.Close()
		modPath := filepath.Join(dir, "go.mod")
		require.NoError(t, os.WriteFile(modPath, []byte("require s v1.0.0\n"), 0o600))
		var outBuf bytes.Buffer
		rtOut := &runtime.Runtime{Ctx: context.Background(), Stdout: &outBuf, Stderr: io.Discard}
		err = (&drivercheck.Cmd{
			BaseURL:      badVerSrv.URL,
			Lock:         modPath,
			EventTimeout: 50 * time.Millisecond,
			LongPollMs:   10,
		}).Run(rtOut)
		require.Error(t, err)
		assert.Contains(t, outBuf.String(), "invalid version")
	})

	t.Run("more checkKind error branches", func(t *testing.T) {
		t.Parallel()
		makeHandler := func(kind string, opts func(w http.ResponseWriter, r *http.Request) bool) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/health" {
					_, _ = w.Write(
						[]byte(
							`{"driver":"js","providers":[{"kind":"` + kind + `","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
						),
					)
					return
				}
				if r.URL.Path == "/v1/clients/bad" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
					return
				}
				if opts(w, r) {
					return
				}
				switch {
				case r.Method == http.MethodPut && r.URL.Path == "/v1/clients/"+kind:
					_, _ = w.Write([]byte(`{"ready":true}`))
				case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/context"):
					_, _ = w.Write([]byte(`{"ok":true}`))
				case strings.HasSuffix(r.URL.Path, "/evaluate"):
					_, _ = w.Write([]byte(`{"value":true}`))
				case strings.HasSuffix(r.URL.Path, "/events"):
					if r.URL.Query().Get("after") == "0" {
						_, _ = w.Write([]byte(`{"events":[{"type":"ready"}],"last":1}`))
						return
					}
					timer := time.NewTimer(25 * time.Millisecond)
					<-timer.C
					_, _ = w.Write([]byte(`{"events":[],"last":1}`))
				case strings.HasSuffix(r.URL.Path, "/track"):
					w.WriteHeader(http.StatusNotImplemented)
					_, _ = w.Write([]byte(`{"error":{"code":"NOT_SUPPORTED","message":"no"}}`))
				case r.Method == http.MethodDelete:
					w.WriteHeader(http.StatusNoContent)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}
		}

		// Forward helper to relay inside fault server.
		forward := func(cfg drivercheck.CreateRequest, path string, body []byte) {
			req, _ := http.NewRequest(http.MethodPost, cfg.RelayURL+path, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-API-Key", cfg.APIKey)
			c := &http.Client{Timeout: 2 * time.Second}
			resp, err := c.Do(req)
			if err == nil {
				_ = resp.Body.Close()
			}
		}

		cases := []struct {
			name     string
			kind     string
			override func(cfg *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool
			wantOut  string
		}{
			{
				name: "web context change returns 500",
				kind: "ofrep-web",
				override: func(_ *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/events") && r.URL.Query().Get("after") != "0" {
						_, _ = w.Write([]byte(`{"events":[{"type":"configurationChanged"}],"last":2}`))
						return true
					}
					if strings.HasSuffix(r.URL.Path, "/context") {
						w.WriteHeader(http.StatusInternalServerError)
						return true
					}
					return false
				},
				wantOut: "evaluate after change",
			},
			{
				name: "web context change fails after flip",
				kind: "ofrep-web",
				override: func() func(_ *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					var mu sync.Mutex
					evals := 0
					return func(_ *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
						if strings.HasSuffix(r.URL.Path, "/events") && r.URL.Query().Get("after") != "0" {
							_, _ = w.Write([]byte(`{"events":[{"type":"configurationChanged"}],"last":2}`))
							return true
						}
						if strings.HasSuffix(r.URL.Path, "/evaluate") {
							mu.Lock()
							evals++
							n := evals
							mu.Unlock()
							if n == 1 {
								_, _ = w.Write([]byte(`{"value":true}`))
							} else {
								_, _ = w.Write([]byte(`{"value":false}`))
							}
							return true
						}
						if strings.HasSuffix(r.URL.Path, "/context") {
							w.WriteHeader(http.StatusInternalServerError)
							return true
						}
						return false
					}
				}(),
				wantOut: "context change: status=500",
			},
			{
				name: "js tracking wrong value",
				kind: "goff",
				override: func(cfg *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/track") {
						var tr drivercheck.TrackRequest
						_ = json.NewDecoder(r.Body).Decode(&tr)
						payload, _ := json.Marshal(map[string]any{
							"events": []map[string]any{{
								"kind":                 "tracking",
								"key":                  tr.Name,
								"userKey":              "tracker",
								"trackingEventDetails": map[string]any{"value": 99.0, "currency": "EUR", "items": 3},
							}},
						})
						forward(*cfg, "/v1/data/collector", payload)
						_, _ = w.Write([]byte(`{"ok":true}`))
						return true
					}
					return false
				},
				wantOut: "tracking value:",
			},
			{
				name: "context field value differs",
				kind: "ofrep-server",
				override: func(cfg *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/evaluate") {
						raw, _ := io.ReadAll(r.Body)
						if strings.Contains(string(raw), `"num"`) {
							raw = bytes.ReplaceAll(raw, []byte(`"num":7`), []byte(`"num":99`))
						}
						forward(*cfg, "/ofrep/v1/evaluate/flags/selfcheck-flag", raw)
						_, _ = w.Write([]byte(`{"value":true}`))
						return true
					}
					return false
				},
				wantOut: "context field \"num\" changed",
			},
			{
				name: "change event returns 500",
				kind: "goff-inprocess",
				override: func(_ *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/events") && r.URL.Query().Get("after") != "0" {
						w.WriteHeader(http.StatusInternalServerError)
						return true
					}
					return false
				},
				wantOut: "events: status=500",
			},
			{
				name: "evaluate after change still true",
				kind: "goff-inprocess",
				override: func(_ *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/events") && r.URL.Query().Get("after") != "0" {
						_, _ = w.Write([]byte(`{"events":[{"type":"configurationChanged"}],"last":2}`))
						return true
					}
					return false
				},
				wantOut: "evaluate after change",
			},
			{
				name: "long poll returns event unexpectedly",
				kind: "ofrep-server",
				override: func(_ *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/events") && r.URL.Query().Get("after") != "0" {
						_, _ = w.Write([]byte(`{"events":[{"type":"ready"}],"last":2}`))
						return true
					}
					return false
				},
				wantOut: "long poll",
			},
			{
				name: "supported track returns 500",
				kind: "goff",
				override: func(_ *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/track") {
						w.WriteHeader(http.StatusInternalServerError)
						return true
					}
					return false
				},
				wantOut: "track: status=500",
			},
			{
				name: "supported track emits no event at collector",
				kind: "goff",
				override: func(_ *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/track") {
						_, _ = w.Write([]byte(`{"ok":true}`))
						return true
					}
					return false
				},
				wantOut: "no tracking event",
			},
			{
				name: "supported track wrong userKey",
				kind: "goff",
				override: func(cfg *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/track") {
						var tr drivercheck.TrackRequest
						_ = json.NewDecoder(r.Body).Decode(&tr)
						payload, _ := json.Marshal(map[string]any{
							"events": []map[string]any{{"kind": "tracking", "key": tr.Name, "userKey": "wrong"}},
						})
						forward(*cfg, "/v1/data/collector", payload)
						_, _ = w.Write([]byte(`{"ok":true}`))
						return true
					}
					return false
				},
				wantOut: "tracking userKey",
			},
			{
				name: "supported track missing attributes",
				kind: "goff",
				override: func(cfg *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/track") {
						var tr drivercheck.TrackRequest
						_ = json.NewDecoder(r.Body).Decode(&tr)
						payload, _ := json.Marshal(map[string]any{
							"events": []map[string]any{{"kind": "tracking", "key": tr.Name, "userKey": "tracker"}},
						})
						forward(*cfg, "/v1/data/collector", payload)
						_, _ = w.Write([]byte(`{"ok":true}`))
						return true
					}
					return false
				},
				wantOut: "tracking attributes missing",
			},
			{
				name: "context field changed on relay",
				kind: "ofrep-server",
				override: func(cfg *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/evaluate") {
						raw, _ := io.ReadAll(r.Body)
						if strings.Contains(string(raw), `"num"`) {
							forward(
								*cfg,
								"/ofrep/v1/evaluate/flags/selfcheck-flag",
								[]byte(`{"context":{"targetingKey":"alice"}}`),
							)
						}
						_, _ = w.Write([]byte(`{"value":true}`))
						return true
					}
					return false
				},
				wantOut: "context field \"",
			},
			{
				name: "refused key 422 missing class/code",
				kind: "ofrep-server",
				override: func(cfg *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if r.URL.Path == "/v1/clients/ofrep-server-refused" {
						w.WriteHeader(http.StatusUnprocessableEntity)
						_, _ = w.Write([]byte(`{"error":{}}`))
						return true
					}
					if strings.HasSuffix(r.URL.Path, "/evaluate") {
						raw, _ := io.ReadAll(r.Body)
						forward(*cfg, "/ofrep/v1/evaluate/flags/selfcheck-flag", raw)
						_, _ = w.Write([]byte(`{"value":true}`))
						return true
					}
					return false
				},
				wantOut: "refused key 422 missing class/code",
			},
			{
				name: "refused key 200 eval returns true",
				kind: "ofrep-server",
				override: func(cfg *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if r.URL.Path == "/v1/clients/ofrep-server-refused" {
						_, _ = w.Write([]byte(`{"ready":true}`))
						return true
					}
					if r.URL.Path == "/v1/clients/ofrep-server-refused/evaluate" {
						_, _ = w.Write([]byte(`{"value":true}`))
						return true
					}
					if strings.HasSuffix(r.URL.Path, "/evaluate") {
						raw, _ := io.ReadAll(r.Body)
						forward(*cfg, "/ofrep/v1/evaluate/flags/selfcheck-flag", raw)
						_, _ = w.Write([]byte(`{"value":true}`))
						return true
					}
					return false
				},
				wantOut: "refused key eval",
			},
			{
				name: "delete returns 500",
				kind: "ofrep-server",
				override: func(cfg *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if r.URL.Path == "/v1/clients/ofrep-server-refused" {
						w.WriteHeader(http.StatusUnprocessableEntity)
						_, _ = w.Write([]byte(`{"error":{"class":"auth","code":"UNAUTHORIZED","message":"no"}}`))
						return true
					}
					if r.Method == http.MethodDelete {
						w.WriteHeader(http.StatusInternalServerError)
						return true
					}
					if strings.HasSuffix(r.URL.Path, "/evaluate") {
						raw, _ := io.ReadAll(r.Body)
						forward(*cfg, "/ofrep/v1/evaluate/flags/selfcheck-flag", raw)
						_, _ = w.Write([]byte(`{"value":true}`))
						return true
					}
					return false
				},
				wantOut: "delete: status=500",
			},
			{
				name: "after delete returns 200",
				kind: "ofrep-server",
				override: func(cfg *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if r.URL.Path == "/v1/clients/ofrep-server-refused" {
						w.WriteHeader(http.StatusUnprocessableEntity)
						_, _ = w.Write([]byte(`{"error":{"class":"auth","code":"UNAUTHORIZED","message":"no"}}`))
						return true
					}
					if strings.HasSuffix(r.URL.Path, "/evaluate") {
						raw, _ := io.ReadAll(r.Body)
						forward(*cfg, "/ofrep/v1/evaluate/flags/selfcheck-flag", raw)
						_, _ = w.Write([]byte(`{"value":true}`))
						return true
					}
					return false
				},
				wantOut: "after delete: status=200",
			},
			{
				name: "huge int returns 400 with wrong message",
				kind: "ofrep-server",
				override: func(cfg *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/evaluate") {
						raw, _ := io.ReadAll(r.Body)
						if strings.Contains(string(raw), `"huge"`) {
							w.WriteHeader(http.StatusBadRequest)
							_, _ = w.Write([]byte(`{"error":{"code":"BAD_REQUEST","message":"generic"}}`))
							return true
						}
						forward(*cfg, "/ofrep/v1/evaluate/flags/selfcheck-flag", raw)
						_, _ = w.Write([]byte(`{"value":true}`))
						return true
					}
					return false
				},
				wantOut: "huge number:",
			},
			{
				name: "huge int changed on relay",
				kind: "ofrep-server",
				override: func(cfg *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/evaluate") {
						raw, _ := io.ReadAll(r.Body)
						if strings.Contains(string(raw), `"huge"`) {
							forward(*cfg, "/ofrep/v1/evaluate/flags/selfcheck-flag", []byte(`{"context":{"huge":123}}`))
							_, _ = w.Write([]byte(`{"value":true}`))
							return true
						}
						forward(*cfg, "/ofrep/v1/evaluate/flags/selfcheck-flag", raw)
						_, _ = w.Write([]byte(`{"value":true}`))
						return true
					}
					return false
				},
				wantOut: "huge number changed",
			},
			{
				name: "huge int returns 500",
				kind: "ofrep-server",
				override: func(cfg *drivercheck.CreateRequest, w http.ResponseWriter, r *http.Request) bool {
					if strings.HasSuffix(r.URL.Path, "/evaluate") {
						raw, _ := io.ReadAll(r.Body)
						if strings.Contains(string(raw), `"huge"`) {
							w.WriteHeader(http.StatusInternalServerError)
							return true
						}
						forward(*cfg, "/ofrep/v1/evaluate/flags/selfcheck-flag", raw)
						_, _ = w.Write([]byte(`{"value":true}`))
						return true
					}
					return false
				},
				wantOut: "huge number: status=500",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var saved drivercheck.CreateRequest
				srv := httptest.NewServer(makeHandler(tc.kind, func(w http.ResponseWriter, r *http.Request) bool {
					if r.Method == http.MethodPut && r.URL.Path == "/v1/clients/"+tc.kind {
						raw, _ := io.ReadAll(r.Body)
						var req drivercheck.CreateRequest
						_ = json.Unmarshal(raw, &req)
						mu.Lock()
						saved = req
						mu.Unlock()
						_, _ = w.Write([]byte(`{"ready":true}`))
						return true
					}
					mu.Lock()
					cfg := saved
					mu.Unlock()
					return tc.override(&cfg, w, r)
				}))
				defer srv.Close()
				var stdout bytes.Buffer
				rt := &runtime.Runtime{Ctx: context.Background(), Stdout: &stdout, Stderr: io.Discard}
				err := (&drivercheck.Cmd{
					BaseURL:      srv.URL,
					SkipVersions: true,
					LongPollMs:   20,
					EventTimeout: 2 * time.Second,
					FlipDelay:    5 * time.Millisecond,
				}).Run(rt)
				require.Error(t, err)
				assert.Contains(t, stdout.String(), tc.wantOut)
			})
		}
	})

	t.Run("unwritable providers-out returns error", func(t *testing.T) {
		t.Parallel()
		srv := newStubDriver("go", []drivercheck.ProviderInfo{
			{
				Kind:        "ofrep",
				SDK:         "example.com/p",
				Version:     "1.0.0",
				OpenFeature: drivercheck.LibraryInfo{SDK: "example.com/of", Version: "1.0.0"},
			},
		})
		defer srv.Close()
		rt := &runtime.Runtime{Ctx: context.Background(), Stdout: io.Discard, Stderr: io.Discard}
		err := (&drivercheck.Cmd{
			BaseURL:      srv.URL,
			SkipVersions: true,
			ProvidersOut: filepath.Join(t.TempDir(), "missing-dir", "providers.json"),
			LongPollMs:   20,
			EventTimeout: 2 * time.Second,
			FlipDelay:    10 * time.Millisecond,
		}).Run(rt)
		require.ErrorContains(t, err, "providers-out")
	})

	t.Run("lockfile parse errors", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		_, err := drivercheck.ParseLockfile("go", filepath.Join(dir, "absent"))
		require.Error(t, err)
		bad := filepath.Join(dir, "bad")
		require.NoError(t, os.WriteFile(bad, []byte("{bad"), 0o600))
		_, err = drivercheck.ParseLockfile("js", bad)
		require.Error(t, err)
		_, err = drivercheck.ParseLockfile("java", bad)
		require.Error(t, err)
		_, err = drivercheck.ParseLockfile("dotnet", bad)
		require.Error(t, err)
	})

	t.Run("mid-flight disconnects cover transport error branches", func(t *testing.T) {
		t.Parallel()
		dropNow := func(w http.ResponseWriter) {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
		}
		stages := []string{
			"malformed", "create", "evaluate", "ready", "events", "eval-after",
			"longpoll", "track", "context-change", "typed-ctx", "huge-ctx", "refused",
			"delete", "after-delete", "refused-500", "refused-eval-drop", "track-wrong-kind",
			"ctx-bad-json", "ctx-marshal-fail",
		}
		for _, stage := range stages {
			t.Run(stage, func(t *testing.T) {
				t.Parallel()
				kind := "ofrep-server"
				switch stage {
				case "events", "eval-after":
					kind = "goff-inprocess"
				case "context-change":
					kind = "ofrep-web"
				case "track", "track-wrong-kind":
					kind = "goff"
				}
				var mu sync.Mutex
				var saved drivercheck.CreateRequest
				var evalCount int
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v1/health" {
						_, _ = w.Write(
							[]byte(
								`{"driver":"js","providers":[{"kind":"` + kind + `","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
							),
						)
						return
					}
					if r.URL.Path == "/v1/clients/bad" {
						if stage == "malformed" {
							dropNow(w)
							return
						}
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
						return
					}
					if r.URL.Path == "/v1/clients/"+kind+"-refused" {
						switch stage {
						case "refused":
							dropNow(w)
						case "refused-500":
							w.WriteHeader(http.StatusInternalServerError)
						case "refused-eval-drop":
							_, _ = w.Write([]byte(`{"ready":true}`))
						default:
							w.WriteHeader(http.StatusUnprocessableEntity)
							_, _ = w.Write([]byte(`{"error":{"class":"auth","code":"UNAUTHORIZED","message":"no"}}`))
						}
						return
					}
					if strings.HasSuffix(r.URL.Path, "-refused/evaluate") && stage == "refused-eval-drop" {
						dropNow(w)
						return
					}
					if r.Method == http.MethodPut && r.URL.Path == "/v1/clients/"+kind {
						if stage == "create" {
							dropNow(w)
							return
						}
						raw, _ := io.ReadAll(r.Body)
						var req drivercheck.CreateRequest
						_ = json.Unmarshal(raw, &req)
						mu.Lock()
						saved = req
						mu.Unlock()
						_, _ = w.Write([]byte(`{"ready":true}`))
						return
					}
					mu.Lock()
					cfg := saved
					mu.Unlock()
					forward := func(body []byte, p string) {
						req, _ := http.NewRequest(http.MethodPost, cfg.RelayURL+p, bytes.NewReader(body))
						req.Header.Set("Content-Type", "application/json")
						req.Header.Set("X-API-Key", cfg.APIKey)
						if resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req); err == nil {
							_ = resp.Body.Close()
						}
					}
					switch {
					case strings.HasSuffix(r.URL.Path, "/evaluate"):
						raw, _ := io.ReadAll(r.Body)
						mu.Lock()
						evalCount++
						n := evalCount
						mu.Unlock()
						if stage == "evaluate" ||
							(stage == "eval-after" && n == 2) ||
							(stage == "typed-ctx" && strings.Contains(string(raw), `"num"`)) ||
							(stage == "huge-ctx" && strings.Contains(string(raw), `"huge"`)) ||
							(stage == "after-delete" && n >= 4) {
							dropNow(w)
							return
						}
						if stage == "ctx-bad-json" && strings.Contains(string(raw), `"num"`) {
							forward([]byte(`{"context":{not-json}`), "/ofrep/v1/evaluate/flags/selfcheck-flag")
							_, _ = w.Write([]byte(`{"value":true}`))
							return
						}
						if stage == "ctx-marshal-fail" && strings.Contains(string(raw), `"num"`) {
							raw = bytes.ReplaceAll(raw, []byte(`"num":7`), []byte(`"num":"bad"`))
						}
						if strings.Contains(string(raw), `"num"`) || strings.Contains(string(raw), `"huge"`) {
							forward(raw, "/ofrep/v1/evaluate/flags/selfcheck-flag")
						}
						if kind == "ofrep-web" && n == 2 {
							_, _ = w.Write([]byte(`{"value":false}`))
							return
						}
						_, _ = w.Write([]byte(`{"value":true}`))
					case strings.HasSuffix(r.URL.Path, "/events"):
						if r.URL.Query().Get("after") == "0" {
							if stage == "ready" {
								dropNow(w)
								return
							}
							_, _ = w.Write([]byte(`{"events":[{"type":"ready"}],"last":1}`))
							return
						}
						if stage == "events" || stage == "longpoll" {
							dropNow(w)
							return
						}
						if kind == "goff-inprocess" || kind == "ofrep-web" {
							_, _ = w.Write([]byte(`{"events":[{"type":"configurationChanged"}],"last":2}`))
							return
						}
						timer := time.NewTimer(25 * time.Millisecond)
						<-timer.C
						_, _ = w.Write([]byte(`{"events":[],"last":1}`))
					case strings.HasSuffix(r.URL.Path, "/track"):
						if stage == "track" {
							dropNow(w)
							return
						}
						if stage == "track-wrong-kind" {
							var tr drivercheck.TrackRequest
							_ = json.NewDecoder(r.Body).Decode(&tr)
							payload, _ := json.Marshal(map[string]any{
								"events": []map[string]any{{"kind": "wrong", "key": tr.Name}},
							})
							forward(payload, "/v1/data/collector")
							_, _ = w.Write([]byte(`{"ok":true}`))
							return
						}
						w.WriteHeader(http.StatusNotImplemented)
						_, _ = w.Write([]byte(`{"error":{"code":"NOT_SUPPORTED","message":"no"}}`))
					case strings.HasSuffix(r.URL.Path, "/context"):
						if stage == "context-change" {
							dropNow(w)
							return
						}
						_, _ = w.Write([]byte(`{"ok":true}`))
					case r.Method == http.MethodDelete:
						if stage == "delete" {
							dropNow(w)
							return
						}
						w.WriteHeader(http.StatusNoContent)
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer srv.Close()
				var stdout bytes.Buffer
				rt := &runtime.Runtime{Ctx: context.Background(), Stdout: &stdout, Stderr: io.Discard}
				err := (&drivercheck.Cmd{
					BaseURL:      srv.URL,
					SkipVersions: true,
					LongPollMs:   20,
					EventTimeout: 2 * time.Second,
					FlipDelay:    5 * time.Millisecond,
				}).Run(rt)
				require.Error(t, err)
				want := map[string]struct {
					step string
					msg  string
				}{
					"malformed":         {msg: "malformed body check"},
					"create":            {step: "create", msg: "EOF"},
					"evaluate":          {step: "evaluate", msg: "EOF"},
					"ready":             {step: "ready", msg: "EOF"},
					"events":            {step: "events", msg: "events:"},
					"eval-after":        {step: "events", msg: "evaluate after change:"},
					"longpoll":          {step: "events", msg: "long poll:"},
					"track":             {step: "tracking", msg: "EOF"},
					"context-change":    {step: "context-change", msg: "context change:"},
					"typed-ctx":         {step: "context", msg: "EOF"},
					"huge-ctx":          {step: "context", msg: "EOF"},
					"refused":           {step: "refused-key", msg: "EOF"},
					"delete":            {step: "delete", msg: "delete:"},
					"after-delete":      {step: "after-delete", msg: "after delete:"},
					"refused-500":       {step: "refused-key", msg: "refused key: status=500"},
					"refused-eval-drop": {step: "refused-key", msg: "refused key eval:"},
					"track-wrong-kind":  {step: "tracking", msg: "tracking kind:"},
					"ctx-bad-json":      {step: "context", msg: "typed context never reached relay"},
					"ctx-marshal-fail":  {step: "context", msg: "context field \"num\" changed"},
				}[stage]
				if stage == "malformed" {
					assert.Contains(t, err.Error(), want.msg)
				} else {
					out := stdout.String()
					assert.Contains(t, out, "FAIL kind:"+kind+":"+want.step)
					assert.Contains(t, out, want.msg)
				}
			})
		}
	})

	t.Run(
		"review regressions: strict JSON, post-change eval, huge-int drop, cleanup, docker stderr and inspect timeout",
		func(t *testing.T) {
			t.Parallel()
			t.Run("malformed 2xx json and empty 2xx body fail", func(t *testing.T) {
				t.Parallel()
				for _, body := range []string{`{"value":true,"errorCode":23}`, ``} {
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						switch {
						case r.URL.Path == "/v1/health":
							_, _ = w.Write(
								[]byte(
									`{"driver":"go","providers":[{"kind":"ofrep","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
								),
							)
						case r.URL.Path == "/v1/clients/bad":
							w.WriteHeader(http.StatusBadRequest)
							_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
						case r.Method == http.MethodPut:
							_, _ = w.Write([]byte(`{"ready":true}`))
						case strings.HasSuffix(r.URL.Path, "/evaluate"):
							_, _ = w.Write([]byte(body))
						case r.Method == http.MethodDelete:
							w.WriteHeader(http.StatusNoContent)
						default:
							w.WriteHeader(http.StatusNotFound)
						}
					}))
					defer srv.Close()
					var stdout bytes.Buffer
					rt := &runtime.Runtime{Ctx: context.Background(), Stdout: &stdout, Stderr: io.Discard}
					err := (&drivercheck.Cmd{BaseURL: srv.URL, SkipVersions: true, LongPollMs: 10, EventTimeout: 50 * time.Millisecond}).Run(
						rt,
					)
					require.Error(t, err)
					if body == "" {
						assert.Contains(t, stdout.String(), "empty JSON response")
					} else {
						assert.Contains(t, stdout.String(), "decode JSON")
					}
				}
			})

			t.Run("post-change eval rejects errorCode and empty object", func(t *testing.T) {
				t.Parallel()
				for _, second := range []string{`{"value":false,"errorCode":"GENERAL"}`, `{}`} {
					var mu sync.Mutex
					evals := 0
					var deleted bool
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						switch {
						case r.URL.Path == "/v1/health":
							_, _ = w.Write(
								[]byte(
									`{"driver":"go","providers":[{"kind":"goff-inprocess","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
								),
							)
						case r.URL.Path == "/v1/clients/bad":
							w.WriteHeader(http.StatusBadRequest)
							_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
						case r.Method == http.MethodPut:
							_, _ = w.Write([]byte(`{"ready":true}`))
						case strings.HasSuffix(r.URL.Path, "/evaluate"):
							mu.Lock()
							evals++
							n := evals
							mu.Unlock()
							if n == 1 {
								_, _ = w.Write([]byte(`{"value":true}`))
							} else {
								_, _ = w.Write([]byte(second))
							}
						case strings.HasSuffix(r.URL.Path, "/events"):
							if r.URL.Query().Get("after") == "0" {
								_, _ = w.Write([]byte(`{"events":[{"type":"ready"}],"last":1}`))
							} else {
								_, _ = w.Write([]byte(`{"events":[{"type":"configurationChanged"}],"last":2}`))
							}
						case r.Method == http.MethodDelete:
							mu.Lock()
							deleted = true
							mu.Unlock()
							w.WriteHeader(http.StatusNoContent)
						default:
							w.WriteHeader(http.StatusNotFound)
						}
					}))
					defer srv.Close()
					var stdout bytes.Buffer
					rt := &runtime.Runtime{Ctx: context.Background(), Stdout: &stdout, Stderr: io.Discard}
					err := (&drivercheck.Cmd{BaseURL: srv.URL, SkipVersions: true, LongPollMs: 10, EventTimeout: 2 * time.Second, FlipDelay: 5 * time.Millisecond}).Run(
						rt,
					)
					require.Error(t, err)
					assert.Contains(t, stdout.String(), "evaluate after change:")
					mu.Lock()
					wasDeleted := deleted
					mu.Unlock()
					assert.True(t, wasDeleted, "expected best-effort DELETE cleanup on failure")
				}
			})

			t.Run("huge int silent drop fails when relay receives nothing", func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var saved drivercheck.CreateRequest
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v1/health" {
						_, _ = w.Write(
							[]byte(
								`{"driver":"go","providers":[{"kind":"ofrep","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
							),
						)
						return
					}
					if r.URL.Path == "/v1/clients/bad" {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
						return
					}
					if r.Method == http.MethodPut && r.URL.Path == "/v1/clients/ofrep" {
						raw, _ := io.ReadAll(r.Body)
						var req drivercheck.CreateRequest
						_ = json.Unmarshal(raw, &req)
						mu.Lock()
						saved = req
						mu.Unlock()
						_, _ = w.Write([]byte(`{"ready":true}`))
						return
					}
					if r.URL.Path == "/v1/clients/ofrep-refused" {
						w.WriteHeader(http.StatusUnprocessableEntity)
						_, _ = w.Write([]byte(`{"error":{"class":"auth","code":"UNAUTHORIZED","message":"no"}}`))
						return
					}
					mu.Lock()
					cfg := saved
					mu.Unlock()
					switch {
					case strings.HasSuffix(r.URL.Path, "/evaluate"):
						raw, _ := io.ReadAll(r.Body)
						if strings.Contains(string(raw), `"num"`) {
							req, _ := http.NewRequest(
								http.MethodPost,
								cfg.RelayURL+"/ofrep/v1/evaluate/flags/selfcheck-flag",
								bytes.NewReader(raw),
							)
							req.Header.Set("Content-Type", "application/json")
							req.Header.Set("X-API-Key", cfg.APIKey)
							if resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req); err == nil {
								_ = resp.Body.Close()
							}
						}
						_, _ = w.Write([]byte(`{"value":true}`))
					case strings.HasSuffix(r.URL.Path, "/events"):
						if r.URL.Query().Get("after") == "0" {
							_, _ = w.Write([]byte(`{"events":[{"type":"ready"}],"last":1}`))
							return
						}
						timer := time.NewTimer(25 * time.Millisecond)
						<-timer.C
						_, _ = w.Write([]byte(`{"events":[],"last":1}`))
					case strings.HasSuffix(r.URL.Path, "/track"):
						w.WriteHeader(http.StatusNotImplemented)
						_, _ = w.Write([]byte(`{"error":{"code":"NOT_SUPPORTED","message":"no"}}`))
					case r.Method == http.MethodDelete:
						w.WriteHeader(http.StatusNoContent)
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer srv.Close()
				var stdout bytes.Buffer
				rt := &runtime.Runtime{Ctx: context.Background(), Stdout: &stdout, Stderr: io.Discard}
				err := (&drivercheck.Cmd{BaseURL: srv.URL, SkipVersions: true, LongPollMs: 20, EventTimeout: 50 * time.Millisecond}).Run(
					rt,
				)
				require.Error(t, err)
				assert.Contains(t, stdout.String(), "huge number context never reached relay")
			})

			t.Run("docker stderr warning does not corrupt cid and slow inspect times out", func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				logFile := filepath.Join(dir, "docker.log")
				fakeDocker := filepath.Join(dir, "docker-stderr")
				testhelpers.WriteExec(t, fakeDocker, fmt.Sprintf(`#!/bin/sh
echo "$*" >> %q
case "$1" in
  run)
    echo "Unable to find image locally" >&2
    echo "cid-clean"
    ;;
  inspect)
    echo "healthy 10001:10001"
    ;;
  rm) exit 0 ;;
esac
`, logFile))
				rt := &runtime.Runtime{Ctx: context.Background(), Stdout: io.Discard, Stderr: io.Discard}
				err := (&drivercheck.Cmd{
					Image: "img:test", Docker: fakeDocker, SkipVersions: true, HealthTimeout: 2 * time.Second,
				}).Run(rt)
				require.ErrorContains(t, err, "GET /v1/health")
				logBytes, lErr := os.ReadFile(logFile)
				require.NoError(t, lErr)
				assert.Contains(t, string(logBytes), "inspect -f {{.State.Health.Status}} {{.Config.User}} cid-clean")
				assert.Contains(t, string(logBytes), "rm -f cid-clean")
				assert.NotContains(t, string(logBytes), "Unable to find image locally")

				slowDocker := filepath.Join(dir, "docker-slow-inspect")
				testhelpers.WriteExec(t, slowDocker, `#!/bin/sh
case "$1" in
  run) echo "cid-slow" ;;
  inspect) sleep 5 ;;
  logs) echo "timeout-log" ;;
  rm) exit 0 ;;
esac
`)
				var stderr bytes.Buffer
				rtSlow := &runtime.Runtime{Ctx: context.Background(), Stdout: io.Discard, Stderr: &stderr}
				started := time.Now()
				err = (&drivercheck.Cmd{
					Image: "img:slow", Docker: slowDocker, SkipVersions: true, HealthTimeout: 100 * time.Millisecond, PollInterval: 20 * time.Millisecond,
				}).Run(rtSlow)
				require.ErrorContains(t, err, "did not become healthy")
				assert.Less(t, time.Since(started), 3*time.Second)
				assert.Contains(t, stderr.String(), "timeout-log")
			})

			t.Run("duplicate health kinds and missing events/value rejected", func(t *testing.T) {
				t.Parallel()
				dupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v1/health" {
						_, _ = w.Write(
							[]byte(
								`{"driver":"go","providers":[{"kind":"ofrep","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}},{"kind":"ofrep","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
							),
						)
						return
					}
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
				}))
				defer dupSrv.Close()
				var stdout bytes.Buffer
				err := (&drivercheck.Cmd{BaseURL: dupSrv.URL, SkipVersions: true, LongPollMs: 10}).Run(
					&runtime.Runtime{Ctx: context.Background(), Stdout: &stdout, Stderr: io.Discard},
				)
				require.Error(t, err)
				assert.Contains(t, stdout.String(), "FAIL duplicate-kinds")

				// Long poll returning 200 {} (nil Events) fails.
				lpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.URL.Path == "/v1/health":
						_, _ = w.Write(
							[]byte(
								`{"driver":"go","providers":[{"kind":"ofrep","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
							),
						)
					case r.URL.Path == "/v1/clients/bad":
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
					case r.Method == http.MethodPut:
						_, _ = w.Write([]byte(`{"ready":true}`))
					case strings.HasSuffix(r.URL.Path, "/evaluate"):
						_, _ = w.Write([]byte(`{"value":true}`))
					case strings.HasSuffix(r.URL.Path, "/events"):
						if r.URL.Query().Get("after") == "0" {
							_, _ = w.Write([]byte(`{"events":[{"type":"ready"}],"last":1}`))
							return
						}
						timer := time.NewTimer(25 * time.Millisecond)
						defer timer.Stop()
						<-timer.C
						_, _ = w.Write([]byte(`{}`))
					case r.Method == http.MethodDelete:
						w.WriteHeader(http.StatusNoContent)
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer lpSrv.Close()
				stdout.Reset()
				err = (&drivercheck.Cmd{BaseURL: lpSrv.URL, SkipVersions: true, LongPollMs: 20, EventTimeout: 50 * time.Millisecond}).Run(
					&runtime.Runtime{Ctx: context.Background(), Stdout: &stdout, Stderr: io.Discard},
				)
				require.Error(t, err)
				assert.Contains(t, stdout.String(), "long poll:")

				// Refused key eval returning {"errorCode":"X"} without value fails.
				refSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.URL.Path == "/v1/health":
						_, _ = w.Write(
							[]byte(
								`{"driver":"go","providers":[{"kind":"ofrep","sdk":"s","version":"1.0.0","openFeature":{"sdk":"o","version":"1.0.0"}}]}`,
							),
						)
					case r.URL.Path == "/v1/clients/bad":
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"message":"bad"}}`))
					case r.URL.Path == "/v1/clients/ofrep-refused/evaluate":
						_, _ = w.Write([]byte(`{"errorCode":"X"}`))
					case r.Method == http.MethodPut:
						_, _ = w.Write([]byte(`{"ready":true}`))
					case strings.HasSuffix(r.URL.Path, "/evaluate"):
						_, _ = w.Write([]byte(`{"value":true}`))
					case strings.HasSuffix(r.URL.Path, "/events"):
						if r.URL.Query().Get("after") == "0" {
							_, _ = w.Write([]byte(`{"events":[{"type":"ready"}],"last":1}`))
							return
						}
						timer := time.NewTimer(25 * time.Millisecond)
						defer timer.Stop()
						<-timer.C
						_, _ = w.Write([]byte(`{"events":[],"last":1}`))
					case strings.HasSuffix(r.URL.Path, "/track"):
						w.WriteHeader(http.StatusNotImplemented)
						_, _ = w.Write([]byte(`{"error":{"code":"NOT_SUPPORTED","message":"no"}}`))
					case r.Method == http.MethodDelete:
						w.WriteHeader(http.StatusNoContent)
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer refSrv.Close()
				stdout.Reset()
				err = (&drivercheck.Cmd{BaseURL: refSrv.URL, SkipVersions: true, LongPollMs: 20, EventTimeout: 50 * time.Millisecond}).Run(
					&runtime.Runtime{Ctx: context.Background(), Stdout: &stdout, Stderr: io.Discard},
				)
				require.Error(t, err)
				assert.Contains(t, stdout.String(), "refused key eval:")
			})
		},
	)
}
