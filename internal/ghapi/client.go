// Package ghapi constructs configured official go-github REST API clients and helpers.
package ghapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/go-github/v83/github"

	"github.com/blackbirdworks/toolkit/internal/gha"
)

// NewClient constructs an official *github.Client using explicit baseURL/token
// or falling back to GITHUB_API_URL and GITHUB_TOKEN / GH_TOKEN from lookup.
// When baseURL is non-empty, BaseURL and UploadURL are set directly (without
// appending /api/v3/) so both GitHub Enterprise and local httptest servers work.
func NewClient(baseURL, token string, lookup gha.LookupFunc) (*github.Client, error) {
	if baseURL == "" {
		baseURL = gha.Lookup(lookup, "GITHUB_API_URL")
	}
	if token == "" {
		token = gha.Lookup(lookup, "GITHUB_TOKEN")
	}
	if token == "" {
		token = gha.Lookup(lookup, "GH_TOKEN")
	}

	client := github.NewClient(nil)
	if token != "" {
		client = client.WithAuthToken(token)
	}
	if baseURL != "" {
		normalized := strings.TrimRight(baseURL, "/") + "/"
		parsed, err := url.Parse(normalized)
		if err != nil {
			return nil, fmt.Errorf("parse GitHub API URL %q: %w", baseURL, err)
		}
		client.BaseURL = parsed
		client.UploadURL = parsed
	}
	return client, nil
}

// SplitRepo splits an "owner/name" repository identifier and validates both parts are non-empty.
func SplitRepo(repo string) (string, string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("invalid repository %q (expected owner/name)", repo)
	}
	return owner, name, nil
}

// IsNotFound reports whether err represents an HTTP 404 response from go-github.
func IsNotFound(err error) bool {
	var errResp *github.ErrorResponse
	return errors.As(err, &errResp) && errResp.Response != nil && errResp.Response.StatusCode == http.StatusNotFound
}
