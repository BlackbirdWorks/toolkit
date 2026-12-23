// Package ghcmd implements GitHub Actions automation commands: sticky PR comments,
// tracking issue syncing, and Go runner environment setup.
package ghcmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/go-github/v83/github"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/ghapi"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// Cmd groups GitHub helper subcommands.
type Cmd struct {
	PRComment  PRCommentCmd  `cmd:"" help:"Create or update a sticky pull request comment matched by marker." name:"pr-comment"`
	IssueSync  IssueSyncCmd  `cmd:"" help:"Open, update, or close a tracking issue matched by exact title." name:"issue-sync"`
	SetupGoEnv SetupGoEnvCmd `cmd:"" help:"Pick a writable disk dir for Go temp/cache files and write GITHUB_ENV." name:"setup-go-env"`
}

// PRCommentCmd creates or updates a single PR comment containing a marker prefix.
type PRCommentCmd struct {
	Repo     string `env:"REPO,GITHUB_REPOSITORY" help:"Repository in owner/name format." name:"repo" required:""`
	PR       int    `help:"Pull request number." name:"pr" required:""`
	Marker   string `help:"Prefix marker used to locate the existing sticky comment." name:"marker" required:""`
	BodyFile string `help:"Path to comment body file." name:"body-file"`
	Body     string `help:"Inline comment body (used if --body-file is empty)." name:"body"`
	BotOnly  bool   `help:"Only match comments authored by github-actions[bot]." name:"bot-only"`
	MaxLen   int    `default:"60000" help:"Maximum body length in bytes (excluding marker)." name:"max-len"`
	Token    string `env:"GH_TOKEN,GITHUB_TOKEN" help:"GitHub API token." name:"token"`
	APIURL   string `env:"GITHUB_API_URL" help:"Override GitHub API base URL." name:"api-url"`
}

// Run creates or updates the sticky PR comment via go-github.
func (c *PRCommentCmd) Run(rt *runtime.Runtime) error {
	owner, repo, err := ghapi.SplitRepo(c.Repo)
	if err != nil {
		return err
	}
	rawBody := c.Body
	if c.BodyFile != "" {
		data, err := os.ReadFile(c.BodyFile)
		if err != nil {
			return fmt.Errorf("read --body-file %s: %w", c.BodyFile, err)
		}
		rawBody = string(data)
	}
	if c.MaxLen > 0 && len(rawBody) > c.MaxLen {
		rawBody = rawBody[:c.MaxLen]
	}

	fullBody := rawBody
	if !strings.HasPrefix(fullBody, c.Marker) {
		fullBody = c.Marker + "\n" + fullBody
	}

	client, err := ghapi.NewClient(c.APIURL, c.Token, rt.LookupEnv)
	if err != nil {
		return err
	}

	var matchID int64
	opts := &github.IssueListCommentsOptions{
		ListOptions: github.ListOptions{PerPage: 100},
	}
	for {
		comments, resp, err := client.Issues.ListComments(rt.Ctx, owner, repo, c.PR, opts)
		if err != nil {
			return err
		}
		for _, comment := range comments {
			if c.BotOnly && comment.GetUser().GetLogin() != "github-actions[bot]" {
				continue
			}
			if strings.HasPrefix(comment.GetBody(), c.Marker) {
				matchID = comment.GetID()
				break
			}
		}
		if matchID != 0 || resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}

	payload := &github.IssueComment{Body: github.Ptr(fullBody)}
	if matchID != 0 {
		if _, _, err := client.Issues.EditComment(rt.Ctx, owner, repo, matchID, payload); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(rt.Stdout, "updated comment %d on PR #%d\n", matchID, c.PR)
		return nil
	}

	if _, _, err := client.Issues.CreateComment(rt.Ctx, owner, repo, c.PR, payload); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(rt.Stdout, "created comment on PR #%d\n", c.PR)
	return nil
}

// IssueSyncCmd opens, comments on, or closes a tracking issue matched by exact title.
type IssueSyncCmd struct {
	Repo     string `env:"REPO,GITHUB_REPOSITORY" help:"Repository in owner/name format." name:"repo" required:""`
	Title    string `help:"Exact issue title." name:"title" required:""`
	State    string `enum:"open,closed" help:"Desired state: open or closed." name:"state" required:""`
	BodyFile string `help:"Path to issue/comment body file." name:"body-file"`
	Body     string `help:"Inline issue/comment body (used if --body-file is empty)." name:"body"`
	Token    string `env:"GH_TOKEN,GITHUB_TOKEN" help:"GitHub API token." name:"token"`
	APIURL   string `env:"GITHUB_API_URL" help:"Override GitHub API base URL." name:"api-url"`
}

// Run opens, comments on, or closes the matching tracking issue via go-github.
func (c *IssueSyncCmd) Run(rt *runtime.Runtime) error {
	owner, repo, err := ghapi.SplitRepo(c.Repo)
	if err != nil {
		return err
	}
	body := c.Body
	if c.BodyFile != "" {
		data, err := os.ReadFile(c.BodyFile)
		if err != nil {
			return fmt.Errorf("read --body-file %s: %w", c.BodyFile, err)
		}
		body = string(data)
	}

	client, err := ghapi.NewClient(c.APIURL, c.Token, rt.LookupEnv)
	if err != nil {
		return err
	}

	var issueNum int
	opts := &github.IssueListByRepoOptions{
		State:       "open",
		ListOptions: github.ListOptions{PerPage: 100},
	}
	for {
		issues, resp, err := client.Issues.ListByRepo(rt.Ctx, owner, repo, opts)
		if err != nil {
			return err
		}
		for _, issue := range issues {
			if issue.IsPullRequest() {
				continue
			}
			if issue.GetTitle() == c.Title {
				issueNum = issue.GetNumber()
				break
			}
		}
		if issueNum != 0 || resp == nil || resp.NextPage == 0 {
			break
		}
		opts.ListOptions.Page = resp.NextPage
	}

	if c.State == "closed" {
		if issueNum == 0 {
			_, _ = fmt.Fprintf(rt.Stdout, "no open issue titled %q; nothing to close\n", c.Title)
			return nil
		}
		if body != "" {
			if _, _, err := client.Issues.CreateComment(rt.Ctx, owner, repo, issueNum, &github.IssueComment{Body: github.Ptr(body)}); err != nil {
				return err
			}
		}
		if _, _, err := client.Issues.Edit(rt.Ctx, owner, repo, issueNum, &github.IssueRequest{State: github.Ptr("closed")}); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(rt.Stdout, "closed issue #%d\n", issueNum)
		return nil
	}

	if issueNum != 0 {
		if _, _, err := client.Issues.CreateComment(rt.Ctx, owner, repo, issueNum, &github.IssueComment{Body: github.Ptr(body)}); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(rt.Stdout, "commented on issue #%d\n", issueNum)
		return nil
	}

	created, _, err := client.Issues.Create(rt.Ctx, owner, repo, &github.IssueRequest{
		Title: github.Ptr(c.Title),
		Body:  github.Ptr(body),
	})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(rt.Stdout, "created issue #%d\n", created.GetNumber())
	return nil
}

// SetupGoEnvCmd selects a writable base dir for Go temp and cache directories and writes GITHUB_ENV.
type SetupGoEnvCmd struct {
	PreferDir   string `default:"/mnt" help:"Preferred base directory (used if writable)." name:"prefer-dir"`
	FallbackDir string `env:"RUNNER_TEMP" help:"Fallback base directory when prefer-dir is unavailable." name:"fallback-dir"`
}

// Run creates gotmp, gocache, and lintcache dirs and exports env vars to GITHUB_ENV.
func (c *SetupGoEnvCmd) Run(rt *runtime.Runtime) error {
	base := pickBaseDir(c.PreferDir, c.FallbackDir)
	dirs := map[string]string{
		"GOTMPDIR":            filepath.Join(base, "gotmp"),
		"TMPDIR":              filepath.Join(base, "gotmp"),
		"GOCACHE":             filepath.Join(base, "gocache"),
		"GOLANGCI_LINT_CACHE": filepath.Join(base, "lintcache"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", d, err)
		}
	}
	envPath := rt.EnvPath()
	for _, key := range []string{"GOTMPDIR", "TMPDIR", "GOCACHE", "GOLANGCI_LINT_CACHE"} {
		val := dirs[key]
		if err := gha.WriteEnv(envPath, key, val); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(rt.Stdout, "%s=%s\n", key, val)
	}
	return nil
}

func pickBaseDir(prefer, fallback string) string {
	for _, cand := range []string{prefer, fallback, os.TempDir()} {
		if cand == "" {
			continue
		}
		if info, err := os.Stat(cand); err == nil && info.IsDir() {
			probe, err := os.CreateTemp(cand, ".toolkit-write-check-*")
			if err == nil {
				name := probe.Name()
				_ = probe.Close()
				_ = os.Remove(name)
				return cand
			}
		}
	}
	return os.TempDir()
}
