package release_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
)

func TestCreateTagCmd(t *testing.T) {
	t.Parallel()

	sha1 := strings.Repeat("1", 40)
	sha2 := strings.Repeat("2", 40)
	sha3 := strings.Repeat("3", 40)
	sha256Commit := strings.Repeat("a", 64)
	sha256Tag := strings.Repeat("b", 64)

	tests := []struct {
		name       string
		repo       string
		commit     string
		handler    http.HandlerFunc
		wantErr    bool
		wantStdout string
	}{
		{
			name:   "creates and verifies annotated tag",
			repo:   "o/r",
			commit: sha1,
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "POST /repos/o/r/git/tags":
					_ = json.NewEncoder(w).Encode(map[string]string{"sha": sha2})
				case "POST /repos/o/r/git/refs":
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{}`))
				case "GET /repos/o/r/git/ref/tags/v0.1.0":
					_, _ = w.Write([]byte(`{"object":{"type":"tag","sha":"` + sha2 + `"}}`))
				case "GET /repos/o/r/git/tags/" + sha2:
					_, _ = w.Write([]byte(`{"object":{"sha":"` + sha1 + `"}}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			},
			wantStdout: "created annotated tag v0.1.0",
		},
		{
			name:   "creates and verifies annotated tag for sha256 repository",
			repo:   "o/r",
			commit: sha256Commit,
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "POST /repos/o/r/git/tags":
					_ = json.NewEncoder(w).Encode(map[string]string{"sha": sha256Tag})
				case "POST /repos/o/r/git/refs":
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{}`))
				case "GET /repos/o/r/git/ref/tags/v0.1.0":
					_, _ = w.Write([]byte(`{"object":{"type":"tag","sha":"` + sha256Tag + `"}}`))
				case "GET /repos/o/r/git/tags/" + sha256Tag:
					_, _ = w.Write([]byte(`{"object":{"sha":"` + sha256Commit + `"}}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			},
			wantStdout: "created annotated tag v0.1.0",
		},
		{
			name:    "rejects invalid commit sha",
			repo:    "o/r",
			commit:  "not-a-sha",
			wantErr: true,
		},
		{
			name:    "rejects invalid repo",
			repo:    "noslash",
			commit:  sha1,
			wantErr: true,
		},
		{
			name:   "ref already exists reports error",
			repo:   "o/r",
			commit: sha1,
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/repos/o/r/git/tags" {
					_, _ = w.Write([]byte(`{"sha":"` + sha2 + `"}`))
					return
				}
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"Reference already exists"}`))
			},
			wantErr:    true,
			wantStdout: "already exists",
		},
		{
			name:   "tag target mismatch reports error",
			repo:   "o/r",
			commit: sha1,
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "POST /repos/o/r/git/tags":
					_, _ = w.Write([]byte(`{"sha":"` + sha2 + `"}`))
				case "POST /repos/o/r/git/refs":
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{}`))
				case "GET /repos/o/r/git/ref/tags/v0.1.0":
					_, _ = w.Write([]byte(`{"object":{"type":"tag","sha":"` + sha2 + `"}}`))
				case "GET /repos/o/r/git/tags/" + sha2:
					_, _ = w.Write([]byte(`{"object":{"sha":"` + sha3 + `"}}`))
				}
			},
			wantErr:    true,
			wantStdout: "not at the planned commit",
		},
		{
			name:   "tag creation forbidden returns error",
			repo:   "o/r",
			commit: sha1,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"denied"}`))
			},
			wantErr: true,
		},
		{
			name:   "invalid tag sha response returns error",
			repo:   "o/r",
			commit: sha1,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"sha":"bad"}`))
			},
			wantErr: true,
		},
		{
			name:   "lightweight commit ref fails verification",
			repo:   "o/r",
			commit: sha1,
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "POST /repos/o/r/git/tags":
					_, _ = w.Write([]byte(`{"sha":"` + sha2 + `"}`))
				case "POST /repos/o/r/git/refs":
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{}`))
				case "GET /repos/o/r/git/ref/tags/v0.1.0":
					_, _ = w.Write([]byte(`{"object":{"type":"commit","sha":"` + sha1 + `"}}`))
				}
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			apiURL := ""
			if tc.handler != nil {
				srv := httptest.NewServer(tc.handler)
				apiURL = srv.URL
				t.Cleanup(srv.Close)
			}

			rt, stdout, _ := makeRT("", "", "")
			err := (&release.CreateTagCmd{
				Repo:   tc.repo,
				Tag:    "v0.1.0",
				Commit: tc.commit,
				Token:  "tok",
				APIURL: apiURL,
			}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			if tc.wantStdout != "" {
				assert.Contains(t, stdout.String(), tc.wantStdout)
			}
		})
	}
}
