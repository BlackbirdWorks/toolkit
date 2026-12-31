// Package ghcmd implements GitHub Actions automation commands: sticky PR comments,
// tracking issue syncing, and Go runner environment setup.
package ghcmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/go-github/v83/github"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/ghapi"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// Cmd groups GitHub helper subcommands.
type Cmd struct {
	PRComment  PRCommentCmd  `cmd:"" help:"Create or update a sticky pull request comment matched by marker." name:"pr-comment"`
	IssueSync  IssueSyncCmd  `cmd:"" help:"Open, update, or close a tracking issue matched by exact title." name:"issue-sync"`
	SetupGoEnv SetupGoEnvCmd `cmd:"" help:"Pick a writable disk dir for Go temp/cache files and write GITHUB_ENV." name:"setup-go-env"`
	Drift      DriftCmd      `cmd:"" help:"Compare regenerated files against committed files and fail or open a PR on drift."`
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
			if _, _, cErr := client.Issues.CreateComment(
				rt.Ctx,
				owner,
				repo,
				issueNum,
				&github.IssueComment{Body: github.Ptr(body)},
			); cErr != nil {
				return cErr
			}
		}
		if _, _, eErr := client.Issues.Edit(
			rt.Ctx,
			owner,
			repo,
			issueNum,
			&github.IssueRequest{State: github.Ptr("closed")},
		); eErr != nil {
			return eErr
		}
		_, _ = fmt.Fprintf(rt.Stdout, "closed issue #%d\n", issueNum)
		return nil
	}

	if issueNum != 0 {
		if _, _, cErr := client.Issues.CreateComment(
			rt.Ctx,
			owner,
			repo,
			issueNum,
			&github.IssueComment{Body: github.Ptr(body)},
		); cErr != nil {
			return cErr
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
	PreferDir   string   `default:"/mnt" help:"Preferred base directory (used if writable)." name:"prefer-dir"`
	FallbackDir string   `env:"RUNNER_TEMP" help:"Fallback base directory when prefer-dir is unavailable." name:"fallback-dir"`
	Sudo        bool     `help:"Try sudo -n mkdir/chown on sub-directories when prefer-dir is not writable." name:"sudo"`
	Vars        []string `default:"GOTMPDIR,TMPDIR,GOCACHE,GOLANGCI_LINT_CACHE" help:"Environment variables to export." name:"vars"`
	SudoBin     string   `default:"sudo" hidden:"" name:"sudo-bin"`
}

func varSubdir(name string) (string, bool) {
	switch name {
	case "GOTMPDIR", "TMPDIR":
		return "gotmp", true
	case "GOCACHE":
		return "gocache", true
	case "GOLANGCI_LINT_CACHE":
		return "lintcache", true
	default:
		return "", false
	}
}

// Run creates required Go temp/cache dirs and exports selected env vars to GITHUB_ENV.
func (c *SetupGoEnvCmd) Run(rt *runtime.Runtime) error {
	vars := c.Vars
	if len(vars) == 0 {
		vars = []string{"GOTMPDIR", "TMPDIR", "GOCACHE", "GOLANGCI_LINT_CACHE"}
	}
	subSet := make(map[string]struct{}, 3)
	for _, k := range vars {
		sub, ok := varSubdir(k)
		if !ok {
			return &runtime.ExitError{
				Code: runtime.ExitUsage,
				Err: fmt.Errorf(
					"unknown --vars entry %q (allowed: GOTMPDIR, TMPDIR, GOCACHE, GOLANGCI_LINT_CACHE)",
					k,
				),
			}
		}
		subSet[sub] = struct{}{}
	}
	subdirs := make([]string, 0, len(subSet))
	for _, candidate := range []string{"gotmp", "gocache", "lintcache"} {
		if _, ok := subSet[candidate]; ok {
			subdirs = append(subdirs, candidate)
		}
	}

	base := c.pickBaseDir(rt, subdirs)
	for _, sub := range subdirs {
		d := filepath.Join(base, sub)
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", d, err)
		}
	}
	envPath := rt.EnvPath()
	outPath := rt.OutputPath()
	for _, key := range vars {
		sub, _ := varSubdir(key)
		val := filepath.Join(base, sub)
		if err := gha.WriteEnv(envPath, key, val); err != nil {
			return err
		}
		if outPath != "" {
			if err := gha.WriteOutput(outPath, strings.ToLower(key), val); err != nil {
				return err
			}
		}
		_, _ = fmt.Fprintf(rt.Stdout, "%s=%s\n", key, val)
	}
	if outPath != "" {
		day := time.Now().UTC().Format("20060102")
		if err := gha.WriteOutput(outPath, "cache_day", day); err != nil {
			return err
		}
	}
	return nil
}

func (c *SetupGoEnvCmd) pickBaseDir(rt *runtime.Runtime, subdirs []string) string {
	for i, cand := range []string{c.PreferDir, c.FallbackDir, os.TempDir()} {
		if cand == "" {
			continue
		}
		info, err := os.Stat(cand)
		if err != nil || !info.IsDir() {
			continue
		}
		if dirWritable(cand) {
			return cand
		}
		if i == 0 && c.Sudo && c.trySudoPrepare(rt, cand, subdirs) {
			return cand
		}
	}
	return os.TempDir()
}

func dirWritable(dir string) bool {
	probe, err := os.CreateTemp(dir, ".toolkit-write-check-*")
	if err != nil {
		return false
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return true
}

func (c *SetupGoEnvCmd) trySudoPrepare(rt *runtime.Runtime, base string, subdirs []string) bool {
	uid := os.Getuid()
	gid := os.Getgid()
	if uid < 0 || gid < 0 || len(subdirs) == 0 {
		return false
	}
	sudoBin := c.SudoBin
	if sudoBin == "" {
		sudoBin = "sudo"
	}
	targets := make([]string, 0, len(subdirs))
	for _, sub := range subdirs {
		targets = append(targets, filepath.Join(base, sub))
	}
	mkdirArgs := append([]string{"-n", "mkdir", "-p"}, targets...)
	if err := proc.Command(rt.Ctx, sudoBin, mkdirArgs...).Run(); err != nil {
		return false
	}
	chownArgs := append([]string{"-n", "chown", fmt.Sprintf("%d:%d", uid, gid)}, targets...)
	if err := proc.Command(rt.Ctx, sudoBin, chownArgs...).Run(); err != nil {
		return false
	}
	for _, t := range targets {
		if !dirWritable(t) {
			return false
		}
	}
	return true
}
