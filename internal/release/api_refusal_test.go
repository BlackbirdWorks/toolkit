package release_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestGitHubRefusals(t *testing.T) {
	t.Parallel()

	type command interface {
		Run(rt *runtime.Runtime) error
	}
	const badURL = "://nothing"
	tests := []struct {
		name    string
		cmd     func(api, dir string) command
		wantErr string
	}{
		{
			name: "preflight without a repository name", wantErr: "owner/",
			cmd: func(string, string) command { return &release.PreflightCmd{Repo: "x"} },
		},
		{
			name: "preflight outside a repository", wantErr: "read HEAD",
			cmd: func(_, dir string) command {
				return &release.PreflightCmd{Repo: "o/r", RequireHead: true, Dir: dir + "/none"}
			},
		},
		{
			name: "preflight on another commit", wantErr: "expected planned commit",
			cmd: func(_, dir string) command {
				return &release.PreflightCmd{Repo: "o/r", RequireHead: true, Commit: "abc", Dir: dir}
			},
		},
		{
			name: "preflight with the tag present", wantErr: "already exists",
			cmd: func(_, dir string) command {
				return &release.PreflightCmd{Repo: "o/r", RequireTagAbsent: true, Tag: "v1.0.0", Dir: dir}
			},
		},
		{
			name: "preflight with a bad API URL", wantErr: "nothing",
			cmd: func(string, string) command {
				return &release.PreflightCmd{Repo: "o/r", RequireCheck: "ci", APIURL: badURL}
			},
		},
		{
			name: "release cannot be read", wantErr: "cannot read release",
			cmd: func(api, _ string) command {
				return &release.PreflightCmd{Repo: "o/r", Tag: "v1", RequireUnpublished: true, APIURL: api}
			},
		},
		{
			name: "check runs cannot be read", wantErr: "list check runs",
			cmd: func(api, _ string) command {
				return &release.PreflightCmd{Repo: "o/r", Commit: "abc", RequireCheck: "ci", APIURL: api}
			},
		},
		{
			name: "draft without a repository name", wantErr: "owner/",
			cmd: func(string, string) command { return &release.DraftIDCmd{Repo: "x"} },
		},
		{
			name: "draft with a bad API URL", wantErr: "nothing",
			cmd: func(string, string) command { return &release.DraftIDCmd{Repo: "o/r", APIURL: badURL} },
		},
		{
			name: "releases cannot be listed", wantErr: "500",
			cmd: func(api, _ string) command { return &release.DraftIDCmd{Repo: "o/r", APIURL: api} },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			}))
			t.Cleanup(srv.Close)
			rt, _, _ := makeRT("", "", "")
			require.ErrorContains(t, tc.cmd(srv.URL, initRepo(t, "v1.0.0")).Run(rt), tc.wantErr)
		})
	}
}
