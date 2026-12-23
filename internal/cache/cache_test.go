package cache_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-github/v83/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/cache"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func newRuntime() (*runtime.Runtime, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	rt := &runtime.Runtime{
		Ctx:       context.Background(),
		Stdin:     &bytes.Buffer{},
		Stdout:    &stdout,
		Stderr:    &stderr,
		LookupEnv: func(string) (string, bool) { return "", false },
	}
	return rt, &stdout, &stderr
}

func TestTrimCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		setup          func(t *testing.T) (dir, oldPath, newPath string)
		buildCmd       func(dir string) cache.TrimCmd
		wantErr        bool
		wantOldRemoved bool
		wantNewExists  bool
		wantStdout     string
		wantStderr     string
	}{
		{
			name: "deletes old files only",
			setup: func(t *testing.T) (string, string, string) {
				t.Helper()
				dir := t.TempDir()
				oldFile := filepath.Join(dir, "old")
				newFile := filepath.Join(dir, "new")
				require.NoError(t, os.WriteFile(oldFile, []byte("old-data"), 0o600))
				require.NoError(t, os.WriteFile(newFile, []byte("new-data"), 0o600))
				oldTime := time.Now().Add(-5 * time.Hour)
				require.NoError(t, os.Chtimes(oldFile, oldTime, oldTime))
				return dir, oldFile, newFile
			},
			buildCmd: func(dir string) cache.TrimCmd {
				return cache.TrimCmd{Dir: dir, Minutes: 60}
			},
			wantOldRemoved: true,
			wantNewExists:  true,
			wantStdout:     "1 files",
		},
		{
			name: "missing dir exits cleanly",
			setup: func(t *testing.T) (string, string, string) {
				t.Helper()
				return filepath.Join(t.TempDir(), "missing"), "", ""
			},
			buildCmd: func(dir string) cache.TrimCmd {
				return cache.TrimCmd{Dir: dir, Minutes: 10}
			},
			wantStdout: "does not exist",
		},
		{
			name: "if-low skips trim when space and size are within limits",
			setup: func(t *testing.T) (string, string, string) {
				t.Helper()
				dir := t.TempDir()
				f := filepath.Join(dir, "keep")
				require.NoError(t, os.WriteFile(f, []byte("data"), 0o600))
				return dir, "", f
			},
			buildCmd: func(dir string) cache.TrimCmd {
				return cache.TrimCmd{Dir: dir, IfLow: true, MinFreeGB: 0, MaxGB: 10000}
			},
			wantNewExists: true,
		},
		{
			name: "if-low trims aged files when over max-gb",
			setup: func(t *testing.T) (string, string, string) {
				t.Helper()
				dir := t.TempDir()
				f := filepath.Join(dir, "entry")
				require.NoError(t, os.WriteFile(f, []byte("hello"), 0o600))
				old := time.Now().Add(-24 * time.Hour)
				require.NoError(t, os.Chtimes(f, old, old))
				return dir, f, ""
			},
			buildCmd: func(dir string) cache.TrimCmd {
				return cache.TrimCmd{
					Dir:         dir,
					IfLow:       true,
					MinFreeGB:   0,
					MaxGB:       0,
					AgedMinutes: 60,
				}
			},
			wantOldRemoved: true,
			wantStdout:     "is over 0GB",
		},
		{
			name: "if-low warns when still below min-free-gb after trim",
			setup: func(t *testing.T) (string, string, string) {
				t.Helper()
				dir := t.TempDir()
				f := filepath.Join(dir, "entry")
				require.NoError(t, os.WriteFile(f, []byte("world"), 0o600))
				return dir, "", f
			},
			buildCmd: func(dir string) cache.TrimCmd {
				return cache.TrimCmd{
					Dir:       dir,
					IfLow:     true,
					MinFreeGB: 1_000_000_000,
					Minutes:   10,
				}
			},
			wantNewExists: true,
			wantStdout:    "only ",
			wantStderr:    "::warning::",
		},
		{
			name: "empty dir resolves default GOCACHE via go env",
			setup: func(t *testing.T) (string, string, string) {
				t.Helper()
				return "", "", ""
			},
			buildCmd: func(_ string) cache.TrimCmd {
				return cache.TrimCmd{IfLow: true, MinFreeGB: 0, MaxGB: 10000}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir, oldFile, newFile := tc.setup(t)
			rt, stdout, stderr := newRuntime()
			cmd := tc.buildCmd(dir)
			err := cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)

			if tc.wantStdout != "" {
				assert.Contains(t, stdout.String(), tc.wantStdout)
			}
			if tc.wantStderr != "" {
				assert.Contains(t, stderr.String(), tc.wantStderr)
			}
			if oldFile != "" && tc.wantOldRemoved {
				_, statErr := os.Stat(oldFile)
				assert.True(t, os.IsNotExist(statErr))
			}
			if newFile != "" && tc.wantNewExists {
				_, statErr := os.Stat(newFile)
				assert.NoError(t, statErr)
			}
		})
	}
}

func TestCleanupCmd(t *testing.T) {
	t.Parallel()

	sha := "1111111111111111111111111111111111111111"

	tests := []struct {
		name        string
		repo        string
		ref         string
		keepGo      int
		keepCodeQL  int
		dryRun      bool
		badAPIURL   string
		handler     func(t *testing.T, srvURL *string, deleted *[]string) http.HandlerFunc
		wantErr     bool
		wantDeleted []string
		wantStdout  string
	}{
		{
			name:       "deletes stale go and codeql entries keeping newest",
			repo:       "o/r",
			ref:        "refs/heads/main",
			keepGo:     1,
			keepCodeQL: 1,
			handler: func(_ *testing.T, _ *string, deleted *[]string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.Method {
					case http.MethodGet:
						_, _ = w.Write([]byte(`{"actions_caches":[
							{"id":1,"key":"go-build-Linux-hash-a","created_at":"2026-12-01T00:00:00Z"},
							{"id":2,"key":"go-build-Linux-hash-b","created_at":"2026-12-02T00:00:00Z"},
							{"id":3,"key":"setup-go-Linux-hash","created_at":"2026-11-01T00:00:00Z"},
							{"id":4,"key":"codeql-overlay-base-database-go-` + sha + `-1-1","created_at":"2026-12-01T00:00:00Z"},
							{"id":5,"key":"codeql-overlay-base-database-go-` + sha + `-2-1","created_at":"2026-12-02T00:00:00Z"}
						]}`))
					case http.MethodDelete:
						*deleted = append(*deleted, filepath.Base(r.URL.Path))
						w.WriteHeader(http.StatusNoContent)
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}
			},
			wantDeleted: []string{"4", "1"},
			wantStdout:  "stale entries: 2",
		},
		{
			name:   "dry-run reports stale entries without deleting",
			repo:   "o/r",
			keepGo: 1,
			dryRun: true,
			handler: func(_ *testing.T, _ *string, _ *[]string) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"actions_caches":[
						{"id":1,"key":"go-lint-Linux-h-a","created_at":"2026-12-01T00:00:00Z"},
						{"id":2,"key":"go-lint-Linux-h-b","created_at":"2026-12-02T00:00:00Z"}
					]}`))
				}
			},
			wantStdout: "would delete 1",
		},
		{
			name:   "list API failure emits warning without failing",
			repo:   "bad/repo",
			keepGo: 1,
			handler: func(_ *testing.T, _ *string, _ *[]string) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"message":"forbidden"}`))
				}
			},
			wantStdout: "::warning::",
		},
		{
			name:   "paginates and warns on delete failure",
			repo:   "o/r",
			ref:    "refs/heads/main",
			keepGo: 1,
			handler: func(_ *testing.T, srvURL *string, _ *[]string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.Method == http.MethodGet && r.URL.Query().Get("page") == "1" {
						w.Header().Set("Link", `<`+*srvURL+`/repos/o/r/actions/caches?page=2>; rel="next"`)
						_, _ = w.Write([]byte(`{"actions_caches":[{"id":1,"key":"go-a-Linux-h-1","created_at":"2026-12-01T00:00:00Z"}]}`))
						return
					}
					if r.Method == http.MethodGet {
						_, _ = w.Write([]byte(`{"actions_caches":[{"id":2,"key":"go-a-Linux-h-2","created_at":"2026-12-02T00:00:00Z"}]}`))
						return
					}
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"message":"err"}`))
				}
			},
			wantStdout: "could not delete",
		},
		{
			name:    "invalid repo returns error",
			repo:    "invalid",
			wantErr: true,
		},
		{
			name:      "invalid api url returns error",
			repo:      "o/r",
			badAPIURL: "://bad url",
			wantErr:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var deleted []string
			var srvURL string
			if tc.handler != nil {
				srv := httptest.NewServer(tc.handler(t, &srvURL, &deleted))
				srvURL = srv.URL
				t.Cleanup(srv.Close)
			}
			apiURL := srvURL
			if tc.badAPIURL != "" {
				apiURL = tc.badAPIURL
			}

			rt, stdout, _ := newRuntime()
			cmd := cache.CleanupCmd{
				Repo:       tc.repo,
				Ref:        tc.ref,
				KeepGo:     tc.keepGo,
				KeepCodeQL: tc.keepCodeQL,
				DryRun:     tc.dryRun,
				Token:      "tok",
				APIURL:     apiURL,
			}
			err := cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tc.wantStdout != "" {
				assert.Contains(t, stdout.String(), tc.wantStdout)
			}
			if tc.wantDeleted != nil {
				assert.Equal(t, tc.wantDeleted, deleted)
			}
		})
	}
}

func TestSelectStaleCaches(t *testing.T) {
	t.Parallel()

	ts := func(day int) *github.Timestamp {
		return &github.Timestamp{Time: time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC)}
	}
	sha := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sha256Hex := strings.Repeat("b", 64)

	tests := []struct {
		name       string
		entries    []*github.ActionsCache
		keepGo     int
		keepCodeQL int
		wantIDs    []int64
	}{
		{
			name:    "empty slice",
			entries: nil,
			keepGo:  1,
		},
		{
			name: "keeps newest per group and ignores unrelated keys",
			entries: []*github.ActionsCache{
				{ID: github.Ptr(int64(1)), Key: github.Ptr("go-build-Linux-1"), CreatedAt: ts(1)},
				{ID: github.Ptr(int64(2)), Key: github.Ptr("go-build-Linux-2"), CreatedAt: ts(3)},
				{ID: github.Ptr(int64(3)), Key: github.Ptr("go-build-Linux-3"), CreatedAt: ts(2)},
				{ID: github.Ptr(int64(4)), Key: github.Ptr("codeql-overlay-base-database-go-" + sha + "-1-1"), CreatedAt: ts(1)},
				{ID: github.Ptr(int64(5)), Key: github.Ptr("codeql-overlay-base-database-go-" + sha + "-2-1"), CreatedAt: ts(2)},
				{ID: github.Ptr(int64(6)), Key: github.Ptr("other-cache"), CreatedAt: ts(1)},
			},
			keepGo:     1,
			keepCodeQL: 1,
			wantIDs:    []int64{4, 3, 1},
		},
		{
			name: "groups and prunes sha256 codeql overlay keys",
			entries: []*github.ActionsCache{
				{ID: github.Ptr(int64(10)), Key: github.Ptr("codeql-overlay-base-database-rust-" + sha256Hex + "-1-1"), CreatedAt: ts(1)},
				{ID: github.Ptr(int64(11)), Key: github.Ptr("codeql-overlay-base-database-rust-" + strings.Repeat("c", 64) + "-2-1"), CreatedAt: ts(2)},
				{ID: github.Ptr(int64(12)), Key: github.Ptr("codeql-overlay-base-database-rust-" + strings.Repeat("d", 64) + "-3-1"), CreatedAt: ts(3)},
			},
			keepGo:     1,
			keepCodeQL: 1,
			wantIDs:    []int64{11, 10},
		},
		{
			name: "keeps all entries when keep exceeds count",
			entries: []*github.ActionsCache{
				{ID: github.Ptr(int64(1)), Key: github.Ptr("go-build-macOS-1"), CreatedAt: ts(1)},
			},
			keepGo:     2,
			keepCodeQL: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			stale := cache.SelectStaleCaches(tc.entries, tc.keepGo, tc.keepCodeQL)
			var got []int64
			for _, e := range stale {
				got = append(got, e.GetID())
			}
			assert.Equal(t, tc.wantIDs, got)
		})
	}
}
