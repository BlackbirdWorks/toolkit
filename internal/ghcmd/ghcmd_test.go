package ghcmd_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/ghcmd"
	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

func makeRT(envPath string) (*runtime.Runtime, *bytes.Buffer) {
	var stdout bytes.Buffer
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdin:  &bytes.Buffer{},
		Stdout: &stdout,
		Stderr: &bytes.Buffer{},
		LookupEnv: func(k string) (string, bool) {
			if k == "GITHUB_ENV" {
				return envPath, envPath != ""
			}
			return "", false
		},
	}
	return rt, &stdout
}

func TestPRCommentCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		setup      func(t *testing.T, dir string, srvURL *string, lastBody *string, methodHit *string) (ghcmd.PRCommentCmd, http.HandlerFunc)
		wantErr    bool
		wantMethod string
		wantBody   string
		wantStdout string
	}{
		{
			name: "creates comment when none matches",
			setup: func(_ *testing.T, _ string, _ *string, lastBody, methodHit *string) (ghcmd.PRCommentCmd, http.HandlerFunc) {
				return ghcmd.PRCommentCmd{
					Repo:    "o/r",
					PR:      7,
					Marker:  "<!-- mark -->",
					Body:    "first",
					BotOnly: true,
					Token:   "tok",
				}, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.Method + " " + r.URL.Path {
					case "GET /repos/o/r/issues/7/comments":
						_, _ = w.Write([]byte(`[]`))
					case "POST /repos/o/r/issues/7/comments":
						var p map[string]string
						_ = json.NewDecoder(r.Body).Decode(&p)
						*lastBody = p["body"]
						*methodHit = "POST"
						w.WriteHeader(http.StatusCreated)
						_, _ = w.Write([]byte(`{"id":42}`))
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}
			},
			wantMethod: "POST",
			wantBody:   "<!-- mark -->\nfirst",
			wantStdout: "created comment",
		},
		{
			name: "paginates and edits matching bot comment preserving existing marker prefix",
			setup: func(_ *testing.T, _ string, srvURL, lastBody, methodHit *string) (ghcmd.PRCommentCmd, http.HandlerFunc) {
				return ghcmd.PRCommentCmd{
					Repo:    "o/r",
					PR:      7,
					Marker:  "<!-- mark -->",
					Body:    "<!-- mark -->\nupdated",
					BotOnly: true,
					Token:   "tok",
				}, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.Method + " " + r.URL.Path {
					case "GET /repos/o/r/issues/7/comments":
						if r.URL.Query().Get("page") == "" || r.URL.Query().Get("page") == "1" {
							w.Header().Set("Link", `<`+*srvURL+`/repos/o/r/issues/7/comments?page=2>; rel="next"`)
							_, _ = w.Write([]byte(`[{"id":1,"body":"<!-- mark -->\nhuman","user":{"login":"alice"}}]`))
							return
						}
						_, _ = w.Write([]byte(`[{"id":42,"body":"<!-- mark -->\nold",` +
							`"user":{"login":"github-actions[bot]"}}]`))
					case "PATCH /repos/o/r/issues/comments/42":
						var p map[string]string
						_ = json.NewDecoder(r.Body).Decode(&p)
						*lastBody = p["body"]
						*methodHit = "PATCH"
						_, _ = w.Write([]byte(`{"id":42}`))
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}
			},
			wantMethod: "PATCH",
			wantBody:   "<!-- mark -->\nupdated",
			wantStdout: "updated comment 42",
		},
		{
			name: "reads body-file truncates to max-len and skips human comment",
			setup: func(t *testing.T, dir string, _ *string, lastBody, methodHit *string) (ghcmd.PRCommentCmd, http.HandlerFunc) {
				t.Helper()
				bodyFile := filepath.Join(dir, "body.md")
				require.NoError(t, os.WriteFile(bodyFile, []byte("abcdef"), 0o600))
				return ghcmd.PRCommentCmd{
					Repo:     "o/r",
					PR:       3,
					Marker:   "<!-- m -->",
					BodyFile: bodyFile,
					BotOnly:  true,
					MaxLen:   3,
				}, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.Method + " " + r.URL.Path {
					case "GET /repos/o/r/issues/3/comments":
						_, _ = w.Write([]byte(`[{"id":9,"body":"<!-- m -->\nuser","user":{"login":"alice"}}]`))
					case "POST /repos/o/r/issues/3/comments":
						var p map[string]string
						_ = json.NewDecoder(r.Body).Decode(&p)
						*lastBody = p["body"]
						*methodHit = "POST"
						w.WriteHeader(http.StatusCreated)
						_, _ = w.Write([]byte(`{"id":10}`))
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}
			},
			wantMethod: "POST",
			wantBody:   "<!-- m -->\nabc",
			wantStdout: "created comment",
		},
		{
			name: "invalid repo returns error",
			setup: func(_ *testing.T, _ string, _, _, _ *string) (ghcmd.PRCommentCmd, http.HandlerFunc) {
				return ghcmd.PRCommentCmd{Repo: "bad", PR: 1, Marker: "m"}, nil
			},
			wantErr: true,
		},
		{
			name: "missing body-file returns error",
			setup: func(_ *testing.T, dir string, _, _, _ *string) (ghcmd.PRCommentCmd, http.HandlerFunc) {
				return ghcmd.PRCommentCmd{Repo: "o/r", PR: 1, Marker: "m", BodyFile: filepath.Join(dir, "missing")}, nil
			},
			wantErr: true,
		},
		{
			name: "invalid api-url returns error",
			setup: func(_ *testing.T, _ string, _, _, _ *string) (ghcmd.PRCommentCmd, http.HandlerFunc) {
				return ghcmd.PRCommentCmd{Repo: "o/r", PR: 1, Marker: "m", APIURL: "://bad"}, nil
			},
			wantErr: true,
		},
		{
			name: "list API error returns error",
			setup: func(_ *testing.T, _ string, _, _, _ *string) (ghcmd.PRCommentCmd, http.HandlerFunc) {
				return ghcmd.PRCommentCmd{
					Repo:   "o/r",
					PR:     1,
					Marker: "m",
				}, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"message":"boom"}`))
				}
			},
			wantErr: true,
		},
		{
			name: "edit API error returns error",
			setup: func(_ *testing.T, _ string, _, _, _ *string) (ghcmd.PRCommentCmd, http.HandlerFunc) {
				return ghcmd.PRCommentCmd{
					Repo:   "o/r",
					PR:     1,
					Marker: "m",
					Body:   "new",
				}, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.Method == http.MethodGet {
						_, _ = w.Write([]byte(`[{"id":5,"body":"m\nold"}]`))
						return
					}
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"message":"boom"}`))
				}
			},
			wantErr: true,
		},
		{
			name: "create API error returns error",
			setup: func(_ *testing.T, _ string, _, _, _ *string) (ghcmd.PRCommentCmd, http.HandlerFunc) {
				return ghcmd.PRCommentCmd{
					Repo:   "o/r",
					PR:     1,
					Marker: "m",
					Body:   "new",
				}, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.Method == http.MethodGet {
						_, _ = w.Write([]byte(`[]`))
						return
					}
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"message":"boom"}`))
				}
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var srvURL, lastBody, methodHit string
			cmd, handler := tc.setup(t, t.TempDir(), &srvURL, &lastBody, &methodHit)
			if handler != nil {
				srv := httptest.NewServer(handler)
				srvURL = srv.URL
				cmd.APIURL = srv.URL
				t.Cleanup(srv.Close)
			}

			rt, stdout := makeRT("")
			err := cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantMethod, methodHit)
			assert.Equal(t, tc.wantBody, lastBody)
			assert.Contains(t, stdout.String(), tc.wantStdout)
		})
	}
}

func TestIssueSyncCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		setup       func(t *testing.T, dir string, srvURL *string, actions *[]string) (ghcmd.IssueSyncCmd, http.HandlerFunc)
		wantErr     bool
		wantActions []string
		wantStdout  string
	}{
		{
			name: "creates new open issue",
			setup: func(_ *testing.T, _ string, _ *string, actions *[]string) (ghcmd.IssueSyncCmd, http.HandlerFunc) {
				return ghcmd.IssueSyncCmd{
						Repo:  "o/r",
						Title: "Nightly failed",
						State: "open",
						Body:  "boom",
						Token: "tok",
					},
					func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						switch r.Method + " " + r.URL.Path {
						case "GET /repos/o/r/issues":
							_, _ = w.Write([]byte(`[]`))
						case "POST /repos/o/r/issues":
							*actions = append(*actions, "create")
							_, _ = w.Write([]byte(`{"number":5}`))
						default:
							w.WriteHeader(http.StatusNotFound)
						}
					}
			},
			wantActions: []string{"create"},
			wantStdout:  "created issue #5",
		},
		{
			name: "paginates and comments on existing open issue",
			setup: func(_ *testing.T, _ string, srvURL *string, actions *[]string) (ghcmd.IssueSyncCmd, http.HandlerFunc) {
				return ghcmd.IssueSyncCmd{
						Repo:  "o/r",
						Title: "Nightly failed",
						State: "open",
						Body:  "again",
						Token: "tok",
					},
					func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						switch r.Method + " " + r.URL.Path {
						case "GET /repos/o/r/issues":
							if r.URL.Query().Get("page") == "" || r.URL.Query().Get("page") == "1" {
								w.Header().Set("Link", `<`+*srvURL+`/repos/o/r/issues?page=2>; rel="next"`)
								_, _ = w.Write(
									[]byte(
										`[{"number":99,"title":"Nightly failed","pull_request":{"url":"https://example.com"}}]`,
									),
								)
								return
							}
							_, _ = w.Write([]byte(`[{"number":5,"title":"Nightly failed"}]`))
						case "POST /repos/o/r/issues/5/comments":
							*actions = append(*actions, "comment")
							_, _ = w.Write([]byte(`{}`))
						default:
							w.WriteHeader(http.StatusNotFound)
						}
					}
			},
			wantActions: []string{"comment"},
			wantStdout:  "commented on issue #5",
		},
		{
			name: "closes existing issue with comment",
			setup: func(_ *testing.T, _ string, _ *string, actions *[]string) (ghcmd.IssueSyncCmd, http.HandlerFunc) {
				return ghcmd.IssueSyncCmd{
						Repo:  "o/r",
						Title: "Nightly failed",
						State: "closed",
						Body:  "clean",
						Token: "tok",
					},
					func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						switch r.Method + " " + r.URL.Path {
						case "GET /repos/o/r/issues":
							_, _ = w.Write([]byte(`[{"number":5,"title":"Nightly failed"}]`))
						case "POST /repos/o/r/issues/5/comments":
							*actions = append(*actions, "comment")
							_, _ = w.Write([]byte(`{}`))
						case "PATCH /repos/o/r/issues/5":
							*actions = append(*actions, "close")
							_, _ = w.Write([]byte(`{}`))
						default:
							w.WriteHeader(http.StatusNotFound)
						}
					}
			},
			wantActions: []string{"comment", "close"},
			wantStdout:  "closed issue #5",
		},
		{
			name: "closing absent issue skips pull request with same title",
			setup: func(t *testing.T, dir string, _ *string, _ *[]string) (ghcmd.IssueSyncCmd, http.HandlerFunc) {
				t.Helper()
				bodyFile := filepath.Join(dir, "body.md")
				require.NoError(t, os.WriteFile(bodyFile, []byte("done"), 0o600))
				return ghcmd.IssueSyncCmd{Repo: "o/r", Title: "Track", State: "closed", BodyFile: bodyFile},
					func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write(
							[]byte(`[{"number":99,"title":"Track","pull_request":{"url":"https://example.com"}}]`),
						)
					}
			},
			wantStdout: "nothing to close",
		},
		{
			name: "invalid repo returns error",
			setup: func(_ *testing.T, _ string, _ *string, _ *[]string) (ghcmd.IssueSyncCmd, http.HandlerFunc) {
				return ghcmd.IssueSyncCmd{Repo: "bad", Title: "t", State: "open"}, nil
			},
			wantErr: true,
		},
		{
			name: "missing body-file returns error",
			setup: func(_ *testing.T, dir string, _ *string, _ *[]string) (ghcmd.IssueSyncCmd, http.HandlerFunc) {
				return ghcmd.IssueSyncCmd{
					Repo:     "o/r",
					Title:    "t",
					State:    "open",
					BodyFile: filepath.Join(dir, "missing"),
				}, nil
			},
			wantErr: true,
		},
		{
			name: "invalid api-url returns error",
			setup: func(_ *testing.T, _ string, _ *string, _ *[]string) (ghcmd.IssueSyncCmd, http.HandlerFunc) {
				return ghcmd.IssueSyncCmd{Repo: "o/r", Title: "t", State: "open", APIURL: "://bad"}, nil
			},
			wantErr: true,
		},
		{
			name: "list API error returns error",
			setup: func(_ *testing.T, _ string, _ *string, _ *[]string) (ghcmd.IssueSyncCmd, http.HandlerFunc) {
				return ghcmd.IssueSyncCmd{
					Repo:  "o/r",
					Title: "t",
					State: "open",
				}, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"message":"boom"}`))
				}
			},
			wantErr: true,
		},
		{
			name: "close edit API error returns error",
			setup: func(_ *testing.T, _ string, _ *string, _ *[]string) (ghcmd.IssueSyncCmd, http.HandlerFunc) {
				return ghcmd.IssueSyncCmd{
					Repo:  "o/r",
					Title: "t",
					State: "closed",
				}, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if r.Method == http.MethodGet {
						_, _ = w.Write([]byte(`[{"number":5,"title":"t"}]`))
						return
					}
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"message":"boom"}`))
				}
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var srvURL string
			var actions []string
			cmd, handler := tc.setup(t, t.TempDir(), &srvURL, &actions)
			if handler != nil {
				srv := httptest.NewServer(handler)
				srvURL = srv.URL
				cmd.APIURL = srv.URL
				t.Cleanup(srv.Close)
			}

			rt, stdout := makeRT("")
			err := cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantActions, actions)
			assert.Contains(t, stdout.String(), tc.wantStdout)
		})
	}
}

func TestSetupGoEnvCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		preferMiss bool
		preferRO   bool
		sudo       bool
		sudoScript string
		allMiss    bool
		vars       []string
		envIsDir   bool
		wantErr    bool
		wantSub    string
		wantEnvAll []string
		wantEnvNot []string
		wantPrefer bool
	}{
		{
			name:       "uses writable prefer dir",
			wantSub:    "gocache",
			wantEnvAll: []string{"GOTMPDIR=", "TMPDIR=", "GOCACHE=", "GOLANGCI_LINT_CACHE="},
			wantPrefer: true,
		},
		{
			name:       "subset vars exports only selected variables",
			vars:       []string{"GOTMPDIR", "TMPDIR", "GOCACHE"},
			wantSub:    "gocache",
			wantEnvAll: []string{"GOTMPDIR=", "TMPDIR=", "GOCACHE="},
			wantEnvNot: []string{"GOLANGCI_LINT_CACHE="},
			wantPrefer: true,
		},
		{
			name:       "sudo prepares non-writable prefer dir",
			preferRO:   true,
			sudo:       true,
			sudoScript: "#!/usr/bin/env bash\nshift\ncmd=\"$1\"\nshift\nif [[ \"$cmd\" == mkdir ]]; then chmod 0755 \"$PREFER\"; mkdir -p \"$@\"; fi\nexit 0\n",
			wantSub:    "gocache",
			wantEnvAll: []string{"GOTMPDIR=", "GOCACHE="},
			wantPrefer: true,
		},
		{
			name:       "falls back when sudo fails on non-writable prefer dir",
			preferRO:   true,
			sudo:       true,
			sudoScript: "#!/usr/bin/env bash\nexit 1\n",
			wantSub:    "gocache",
			wantEnvAll: []string{"GOTMPDIR=", "GOCACHE="},
		},
		{
			name:       "falls back when prefer dir missing",
			preferMiss: true,
			wantSub:    "gocache",
			wantEnvAll: []string{"GOTMPDIR=", "GOLANGCI_LINT_CACHE="},
		},
		{
			name:       "falls back to TempDir when both missing",
			allMiss:    true,
			wantSub:    "gocache",
			wantEnvAll: []string{"GOTMPDIR=", "GOLANGCI_LINT_CACHE="},
		},
		{
			name:    "rejects unknown var name",
			vars:    []string{"PATH"},
			wantErr: true,
		},
		{
			name:     "returns error when GITHUB_ENV is directory",
			envIsDir: true,
			wantErr:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			prefer := filepath.Join(dir, "prefer")
			fallback := filepath.Join(dir, "fallback")
			require.NoError(t, os.MkdirAll(fallback, 0o755))
			if !tc.preferMiss {
				require.NoError(t, os.MkdirAll(prefer, 0o755))
			}
			if tc.preferRO {
				require.NoError(t, os.Chmod(prefer, 0o555))
				t.Cleanup(func() { _ = os.Chmod(prefer, 0o755) })
			}
			if tc.allMiss {
				prefer = filepath.Join(dir, "missing-1")
				fallback = ""
			}
			sudoBin := "sudo"
			if tc.sudoScript != "" {
				sudoBin = filepath.Join(dir, "fake-sudo")
				script := "#!/usr/bin/env bash\nPREFER=" + prefer + "\n" + tc.sudoScript[len("#!/usr/bin/env bash\n"):]
				testhelpers.WriteExec(t, sudoBin, script)
			}
			envFile := filepath.Join(dir, "github.env")
			if tc.envIsDir {
				envFile = dir
			}

			outFile := filepath.Join(dir, "github.out")
			rt, stdout := makeRT(envFile)
			rt.LookupEnv = func(k string) (string, bool) {
				switch k {
				case "GITHUB_ENV":
					return envFile, envFile != ""
				case "GITHUB_OUTPUT":
					return outFile, true
				default:
					return "", false
				}
			}
			err := (&ghcmd.SetupGoEnvCmd{
				PreferDir:   prefer,
				FallbackDir: fallback,
				Sudo:        tc.sudo,
				Vars:        tc.vars,
				SudoBin:     sudoBin,
			}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			outData, outErr := os.ReadFile(outFile)
			require.NoError(t, outErr)
			assert.Contains(t, string(outData), "cache_day=")
			assert.Contains(t, stdout.String(), tc.wantSub)
			data, readErr := os.ReadFile(envFile)
			require.NoError(t, readErr)
			envText := string(data)
			for _, want := range tc.wantEnvAll {
				assert.Contains(t, envText, want)
			}
			for _, notWant := range tc.wantEnvNot {
				assert.NotContains(t, envText, notWant)
			}
			if tc.wantPrefer && !tc.preferRO {
				assert.Contains(t, envText, prefer)
			}
			if tc.preferRO && tc.sudoScript != "" && !strings.Contains(tc.sudoScript, "exit 1") && os.Geteuid() != 0 {
				assert.Contains(t, envText, prefer)
			}
			if tc.preferRO && strings.Contains(tc.sudoScript, "exit 1") && os.Geteuid() != 0 {
				assert.Contains(t, envText, fallback)
			}
		})
	}
}
