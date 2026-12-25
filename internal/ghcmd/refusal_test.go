package ghcmd_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/ghcmd"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestIssueSyncAndDriftRefusals(t *testing.T) {
	t.Parallel()

	type command interface {
		Run(rt *runtime.Runtime) error
	}
	const open = `[{"number":3,"title":"T"}]`
	tests := []struct {
		name string
		// issues is the answer to the list of open issues; every write is refused
		issues string
		// closes lets the close through, so that only the comment before it can fail
		closes  bool
		cmd     func(api, dir string) command
		wantErr string
	}{
		{
			name: "no body file", wantErr: "read --body-file",
			cmd: func(_, dir string) command {
				return &ghcmd.IssueSyncCmd{Repo: "o/r", BodyFile: filepath.Join(dir, "none")}
			},
		},
		{
			name: "issues cannot be listed", wantErr: "500",
			cmd: func(api, _ string) command { return &ghcmd.IssueSyncCmd{Repo: "o/r", APIURL: api} },
		},
		{
			name: "comment before closing is refused", issues: open, closes: true, wantErr: "comments: 500",
			cmd: func(api, _ string) command {
				return &ghcmd.IssueSyncCmd{Repo: "o/r", Title: "T", State: "closed", Body: "b", APIURL: api}
			},
		},
		{
			name: "closing is refused", issues: open, wantErr: "500",
			cmd: func(api, _ string) command {
				return &ghcmd.IssueSyncCmd{Repo: "o/r", Title: "T", State: "closed", APIURL: api}
			},
		},
		{
			name: "comment is refused", issues: open, wantErr: "500",
			cmd: func(api, _ string) command {
				return &ghcmd.IssueSyncCmd{Repo: "o/r", Title: "T", State: "open", APIURL: api}
			},
		},
		{
			name: "new issue is refused", issues: "[]", wantErr: "500",
			cmd: func(api, _ string) command {
				return &ghcmd.IssueSyncCmd{Repo: "o/r", Title: "T", State: "open", APIURL: api}
			},
		},
		{
			name: "drift without a generated file", wantErr: "read generated file",
			cmd: func(_, dir string) command {
				return &ghcmd.DriftCmd{Files: []string{"a=" + filepath.Join(dir, "none")}}
			},
		},
		{
			name: "drift against a directory", wantErr: "read committed file",
			cmd: func(_, dir string) command {
				return &ghcmd.DriftCmd{Files: []string{dir + "=" + filepath.Join(dir, "generated")}}
			},
		},
		{
			name: "drift outside a repository", wantErr: "git diff",
			cmd: func(_, dir string) command {
				return &ghcmd.DriftCmd{Dir: filepath.Join(dir, "none"), Paths: []string{"."}}
			},
		},
		{
			name: "drift pull request without a body file", wantErr: "read --body-file",
			cmd: func(_, dir string) command {
				generated := filepath.Join(dir, "generated")
				return &ghcmd.DriftCmd{
					Files: []string{filepath.Join(dir, "a") + "=" + generated}, Mode: "pr", Repo: "o/r",
					Branch: "b", BodyFile: filepath.Join(dir, "none"),
				}
			},
		},
		{
			name: "drift pull requests cannot be listed", wantErr: "500",
			cmd: func(api, dir string) command {
				generated := filepath.Join(dir, "generated")
				return &ghcmd.DriftCmd{
					Files: []string{filepath.Join(dir, "a") + "=" + generated}, Mode: "pr", Repo: "o/r",
					Branch: "b", APIURL: api,
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues" && tc.issues != "" {
					_, _ = w.Write([]byte(tc.issues))
					return
				}
				if r.Method == http.MethodPatch && tc.closes {
					_, _ = w.Write([]byte("{}"))
					return
				}
				w.WriteHeader(http.StatusInternalServerError)
			}))
			t.Cleanup(srv.Close)
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "generated"), []byte("new"), 0o644))
			rt := &runtime.Runtime{
				Ctx: context.Background(), Stdout: io.Discard, Stderr: io.Discard,
				LookupEnv: func(string) (string, bool) { return "", false },
			}
			require.ErrorContains(t, tc.cmd(srv.URL, dir).Run(rt), tc.wantErr)
		})
	}
}
