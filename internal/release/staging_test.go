package release_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
)

func TestStagingVersionsCmd(t *testing.T) {
	t.Parallel()

	d1 := "sha256:" + strings.Repeat("a", 64)
	hex1 := strings.Repeat("a", 64)
	payload := `[
		{"id":1,"name":"` + d1 + `","metadata":{"container":{"tags":["staging-1.0.0-5"]}}},
		{"id":2,"name":"` + d1 + `","metadata":{"container":{"tags":["staging-1.0.0-5","v1.0.0"]}}},
		{"id":3,"name":"` + d1 + `","metadata":{"container":{"tags":["staging-1.0.0-6"]}}},
		{"id":4,"name":"` + d1 + `","metadata":{"container":{"tags":["sha256-` + hex1 + `.sig","sha256-` + hex1 + `.att"]}}},
		{"id":5,"name":"` + d1 + `","metadata":{"container":{"tags":["sha256-` + hex1 + `.sig","latest"]}}},
		{"id":6,"name":"` + d1 + `","metadata":{"container":{"tags":[]}}}
	]`

	tests := []struct {
		name       string
		stdin      string
		fileText   string
		only       string
		wantErr    bool
		wantStdout string
	}{
		{name: "selects all staging-only versions", stdin: payload, wantStdout: "1\n3\n"},
		{name: "filters to single staging tag", stdin: payload, only: "staging-1.0.0-5", wantStdout: "1\n"},
		{name: "skips mixed staging tags when filtering", fileText: `[{"id":1,"name":"` + d1 + `","metadata":{"container":{"tags":["staging-1","staging-2"]}}}]`, only: "staging-1", wantStdout: ""},
		{name: "reads from input file", fileText: `[{"id":9,"name":"` + d1 + `","metadata":{"container":{"tags":["staging-1"]}}}]`, wantStdout: "9\n"},
		{name: "invalid json fails", fileText: `{bad`, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			inFile := ""
			if tc.fileText != "" {
				inFile = filepath.Join(t.TempDir(), "versions.json")
				require.NoError(t, os.WriteFile(inFile, []byte(tc.fileText), 0o600))
			}

			rt, stdout, _ := makeRT(tc.stdin, "", "")
			err := (&release.StagingVersionsCmd{Only: tc.only, Input: inFile}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantStdout, stdout.String())
		})
	}
}

func TestSignatureVersionsCmd(t *testing.T) {
	t.Parallel()

	d1 := "sha256:" + strings.Repeat("a", 64)
	hex1 := strings.Repeat("a", 64)
	payload := `[
		{"id":4,"name":"` + d1 + `","metadata":{"container":{"tags":["sha256-` + hex1 + `.sig","sha256-` + hex1 + `.att"]}}},
		{"id":5,"name":"` + d1 + `","metadata":{"container":{"tags":["sha256-` + hex1 + `.sig","latest"]}}}
	]`

	tests := []struct {
		name       string
		digest     string
		stdin      string
		fileText   string
		wantErr    bool
		wantStdout string
	}{
		{name: "selects signature-only version", digest: d1, stdin: payload, wantStdout: "4\n"},
		{name: "rejects invalid digest", digest: "not-a-digest", stdin: payload, wantErr: true},
		{name: "invalid json fails", digest: d1, fileText: `{bad`, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			inFile := ""
			if tc.fileText != "" {
				inFile = filepath.Join(t.TempDir(), "versions.json")
				require.NoError(t, os.WriteFile(inFile, []byte(tc.fileText), 0o600))
			}

			rt, stdout, _ := makeRT(tc.stdin, "", "")
			err := (&release.SignatureVersionsCmd{Digest: tc.digest, Input: inFile}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantStdout, stdout.String())
		})
	}
}

func TestCleanupStagingCmd(t *testing.T) {
	t.Parallel()

	digest := "sha256:" + strings.Repeat("a", 64)
	hexDigest := strings.Repeat("a", 64)

	tests := []struct {
		name        string
		owner       string
		staging     string
		handler     func(deleted *[]string) http.HandlerFunc
		wantErr     bool
		wantDeleted []string
		wantStdout  string
	}{
		{
			name:    "deletes signature then staging then package when last tagged",
			owner:   "o",
			staging: "staging-1.0.0-9",
			handler: func(deleted *[]string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch {
					case r.Method == http.MethodGet && r.URL.Path == "/orgs/o/packages/container/pkg/versions":
						_, _ = w.Write([]byte(`[
							{"id":10,"name":"` + digest + `","metadata":{"container":{"tags":["staging-1.0.0-9"]}}},
							{"id":11,"name":"sha256:` + strings.Repeat("c", 64) + `","metadata":{"container":{"tags":["sha256-` + hexDigest + `.sig"]}}}
						]`))
					case r.Method == http.MethodDelete && r.URL.Path == "/orgs/o/packages/container/pkg/versions/11":
						*deleted = append(*deleted, "11")
						w.WriteHeader(http.StatusNoContent)
					case r.Method == http.MethodDelete && r.URL.Path == "/orgs/o/packages/container/pkg/versions/10":
						*deleted = append(*deleted, "10")
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"message":"Cannot delete the last tagged version"}`))
					case r.Method == http.MethodDelete && r.URL.Path == "/orgs/o/packages/container/pkg":
						*deleted = append(*deleted, "pkg")
						w.WriteHeader(http.StatusNoContent)
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}
			},
			wantDeleted: []string{"11", "10", "pkg"},
		},
		{
			name:    "missing package with existing org warns and succeeds",
			owner:   "o",
			staging: "staging-1",
			handler: func(_ *[]string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.URL.Path == "/orgs/o" {
						_ = json.NewEncoder(w).Encode(map[string]string{"login": "o"})
						return
					}
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message":"Not Found"}`))
				}
			},
			wantStdout: "::warning::",
		},
		{
			name:    "missing org returns error",
			owner:   "bad",
			staging: "staging-1",
			handler: func(_ *[]string) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message":"Not Found"}`))
				}
			},
			wantErr: true,
		},
		{
			name:    "foreign tags refuse deleting package",
			owner:   "o",
			staging: "staging-9",
			handler: func(_ *[]string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.Method == http.MethodGet {
						_, _ = w.Write([]byte(`[
							{"id":10,"name":"` + digest + `","metadata":{"container":{"tags":["staging-9"]}}},
							{"id":12,"name":"sha256:` + strings.Repeat("b", 64) + `","metadata":{"container":{"tags":["v1.0.0"]}}}
						]`))
						return
					}
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"message":"Cannot delete the last tagged version"}`))
				}
			},
			wantErr:    true,
			wantStdout: "other tag(s)",
		},
		{
			name:    "no matching staging tag exits cleanly",
			owner:   "o",
			staging: "staging-none",
			handler: func(_ *[]string) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`[{"id":10,"name":"` + digest + `","metadata":{"container":{"tags":["v1.0.0"]}}}]`))
				}
			},
			wantStdout: "nothing to remove",
		},
		{
			name:    "already gone 404 deletes succeed with notice",
			owner:   "o",
			staging: "staging-1",
			handler: func(_ *[]string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.Method == http.MethodGet {
						_, _ = w.Write([]byte(`[
							{"id":10,"name":"` + digest + `","metadata":{"container":{"tags":["staging-1"]}}},
							{"id":11,"name":"sha256:` + strings.Repeat("c", 64) + `","metadata":{"container":{"tags":["sha256-` + hexDigest + `.sig"]}}}
						]`))
						return
					}
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message":"Not Found"}`))
				}
			},
			wantStdout: "already gone",
		},
		{
			name:    "list API 500 returns error",
			owner:   "o",
			staging: "staging-1",
			handler: func(_ *[]string) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"message":"boom"}`))
				}
			},
			wantErr: true,
		},
		{
			name:    "delete API 500 returns error",
			owner:   "o",
			staging: "staging-1",
			handler: func(_ *[]string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.Method == http.MethodGet {
						_, _ = w.Write([]byte(`[{"id":10,"name":"` + digest + `","metadata":{"container":{"tags":["staging-1"]}}}]`))
						return
					}
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"message":"server boom"}`))
				}
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var deleted []string
			srv := httptest.NewServer(tc.handler(&deleted))
			t.Cleanup(srv.Close)

			rt, stdout, _ := makeRT("", "", "")
			err := (&release.CleanupStagingCmd{
				Owner:   tc.owner,
				Package: "pkg",
				Staging: tc.staging,
				Token:   "tok",
				APIURL:  srv.URL,
			}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			if tc.wantDeleted != nil {
				assert.Equal(t, tc.wantDeleted, deleted)
			}
			if tc.wantStdout != "" {
				assert.Contains(t, stdout.String(), tc.wantStdout)
			}
		})
	}
}
