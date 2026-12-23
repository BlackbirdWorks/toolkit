package ghapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/ghapi"
)

func TestNewClient(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		baseURL     string
		token       string
		env         map[string]string
		useServer   bool
		wantErr     bool
		wantBaseURL string
		wantAuth    string
	}{
		{
			name:      "uses env base URL and bearer token",
			env:       map[string]string{"GH_TOKEN": "secret-token"},
			useServer: true,
			wantAuth:  "Bearer secret-token",
		},
		{
			name:        "defaults to api.github.com",
			token:       "tok",
			wantBaseURL: "https://api.github.com/",
		},
		{
			name:    "rejects invalid base URL",
			baseURL: "://bad url",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var gotAuth string
			baseURL := tc.baseURL
			env := make(map[string]string, len(tc.env)+1)
			for k, v := range tc.env {
				env[k] = v
			}

			if tc.useServer {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					gotAuth = r.Header.Get("Authorization")
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message":"Not Found"}`))
				}))
				t.Cleanup(srv.Close)
				env["GITHUB_API_URL"] = srv.URL
			}

			var lookup func(string) (string, bool)
			if len(env) > 0 {
				lookup = func(k string) (string, bool) {
					v, ok := env[k]
					return v, ok
				}
			}

			client, err := ghapi.NewClient(baseURL, tc.token, lookup)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)

			if tc.useServer {
				assert.Equal(t, env["GITHUB_API_URL"]+"/", client.BaseURL.String())
				_, _, callErr := client.Organizations.Get(context.Background(), "missing")
				require.Error(t, callErr)
				assert.True(t, ghapi.IsNotFound(callErr))
				assert.Equal(t, tc.wantAuth, gotAuth)
			} else {
				assert.Equal(t, tc.wantBaseURL, client.BaseURL.String())
			}
		})
	}
}

func TestIsNotFound(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		status    int
		useStatic bool
		want      bool
	}{
		{name: "404 response returns true", status: http.StatusNotFound, want: true},
		{name: "500 response returns false", status: http.StatusInternalServerError, want: false},
		{name: "non-github error returns false", useStatic: true, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if tc.useStatic {
				assert.Equal(t, tc.want, ghapi.IsNotFound(assert.AnError))
				return
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"message":"err"}`))
			}))
			t.Cleanup(srv.Close)

			client, err := ghapi.NewClient(srv.URL, "tok", nil)
			require.NoError(t, err)
			_, _, callErr := client.Organizations.Get(context.Background(), "org")
			require.Error(t, callErr)
			assert.Equal(t, tc.want, ghapi.IsNotFound(callErr))
		})
	}
}

func TestSplitRepo(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		input     string
		wantOwner string
		wantRepo  string
		wantErr   bool
	}{
		{name: "valid owner/repo", input: "BlackbirdWorks/toolkit", wantOwner: "BlackbirdWorks", wantRepo: "toolkit"},
		{name: "empty", input: "", wantErr: true},
		{name: "no slash", input: "noslash", wantErr: true},
		{name: "empty owner", input: "/name", wantErr: true},
		{name: "empty repo", input: "owner/", wantErr: true},
		{name: "too many slashes", input: "a/b/c", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			owner, repo, err := ghapi.SplitRepo(tc.input)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantOwner, owner)
			assert.Equal(t, tc.wantRepo, repo)
		})
	}
}
