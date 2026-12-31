package golang

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

var sha40HexRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// PRBodyCmd renders the pull request body for a Go PGO refresh.
type PRBodyCmd struct {
	Dir         string `arg:"" help:"Directory containing top.txt and overlap.txt (and optional workload.txt, sources.txt, merging.txt)."`
	Commit      string `env:"PGO_COMMIT" help:"Commit SHA that was profiled." name:"commit" required:""`
	Date        string `env:"PGO_DATE" help:"UTC date string (default: today YYYY-MM-DD)." name:"date"`
	ProfilePath string `default:"default.pgo" help:"Committed profile path named in body." name:"profile-path"`
	Issue       string `help:"Optional issue footer (for example: Part of #84)." name:"issue"`
}

// Run prints the rendered PR body to stdout.
func (c *PRBodyCmd) Run(rt *runtime.Runtime) error {
	top, err := os.ReadFile(filepath.Join(c.Dir, "top.txt"))
	if err != nil {
		return fmt.Errorf("read top.txt: %w", err)
	}
	overlap, err := os.ReadFile(filepath.Join(c.Dir, "overlap.txt"))
	if err != nil {
		return fmt.Errorf("read overlap.txt: %w", err)
	}
	date := c.Date
	if date == "" {
		date = time.Now().UTC().Format("2006-01-02")
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Weekly refresh of `%s` (the PGO workflow).\n\n", c.ProfilePath)
	fmt.Fprintf(&sb, "- Date: %s\n", date)
	fmt.Fprintf(&sb, "- Commit profiled: %s\n\n", c.Commit)
	for _, sec := range []struct {
		file    string
		heading string
	}{
		{"workload.txt", "Workload"},
		{"sources.txt", "Profile sources"},
		{"merging.txt", "Merging"},
	} {
		data, rErr := os.ReadFile(filepath.Join(c.Dir, sec.file))
		if rErr == nil && len(bytes.TrimSpace(data)) > 0 {
			fmt.Fprintf(&sb, "## %s\n\n", sec.heading)
			sb.Write(data)
			if !strings.HasSuffix(string(data), "\n") {
				sb.WriteByte('\n')
			}
			sb.WriteByte('\n')
		}
	}
	sb.WriteString("## Top functions of the new profile\n\n```\n")
	sb.Write(top)
	if !strings.HasSuffix(string(top), "\n") {
		sb.WriteByte('\n')
	}
	sb.WriteString("```\n\n## Overlap with the committed profile (information only)\n\n```\n")
	sb.Write(overlap)
	if !strings.HasSuffix(string(overlap), "\n") {
		sb.WriteByte('\n')
	}
	sb.WriteString("```\n")
	if c.Issue != "" {
		fmt.Fprintf(&sb, "\n%s\n", c.Issue)
	}
	_, err = rt.Stdout.Write([]byte(sb.String()))
	return err
}

// OpenPRCmd commits a validated Go PGO profile via GraphQL createCommitOnBranch, opens or updates
// the pull request, dispatches CI when using GITHUB_TOKEN, and enables squash auto-merge.
type OpenPRCmd struct {
	Profile     string `arg:"" help:"Path to candidate Go PGO profile."`
	BodyFile    string `arg:"" help:"Path to rendered PR body markdown file."`
	Repo        string `env:"REPO,GITHUB_REPOSITORY" help:"Repository in owner/name format." name:"repo" required:""`
	BaseSHA     string `env:"BASE_SHA" help:"40-hex commit SHA that the profile was measured on." name:"base-sha" required:""`
	Branch      string `env:"PGO_BRANCH" help:"Fixed automation branch name." name:"branch" required:""`
	BaseBranch  string `default:"main" help:"Base branch to branch from and target." name:"base-branch"`
	ProfilePath string `default:"default.pgo" help:"Repository path of the committed profile." name:"profile-path"`
	Title       string `default:"perf: refresh the PGO profile" help:"Pull request title." name:"title"`
	Workflow    string `default:"ci.yml" help:"Workflow dispatched when token-kind is github." name:"workflow"`
	TokenKind   string `default:"github" env:"PGO_TOKEN_KIND" help:"github or custom token (empty defaults to github)." name:"token-kind"`
	GHBin       string `default:"gh" env:"TOOLKIT_GH" help:"GitHub CLI executable." name:"gh"`
	GoCmd       string `default:"go" env:"GOCMD" help:"Go executable for profile validation." name:"go-cmd"`
	MinBytes    int64  `default:"4096" env:"PGO_PROFILE_MIN_BYTES" help:"Minimum profile size in bytes." name:"min-bytes"`
	MaxBytes    int64  `default:"2097152" env:"PGO_PROFILE_MAX_BYTES" help:"Maximum profile size in bytes." name:"max-bytes"`
}

// Run validates inputs, commits the profile via createCommitOnBranch, opens/updates the PR, and arms auto-merge.
func (c *OpenPRCmd) Run(rt *runtime.Runtime) error {
	if !sha40HexRe.MatchString(c.BaseSHA) {
		return fmt.Errorf("base-sha %q is not a 40-hex commit id", c.BaseSHA)
	}
	if c.Branch == c.BaseBranch {
		return fmt.Errorf("branch %q must differ from base-branch %q", c.Branch, c.BaseBranch)
	}
	tokenKind := strings.TrimSpace(c.TokenKind)
	if tokenKind == "" {
		tokenKind = "github"
	}
	if tokenKind != "github" && tokenKind != "custom" {
		return &runtime.ExitError{
			Code: runtime.ExitUsage,
			Err:  fmt.Errorf("invalid token-kind %q (allowed: github, custom)", c.TokenKind),
		}
	}
	if err := (&ValidateCmd{
		Profile:        c.Profile,
		GoCmd:          c.GoCmd,
		MinBytes:       c.MinBytes,
		MaxBytes:       c.MaxBytes,
		RequireSamples: true,
	}).Run(&runtime.Runtime{
		Ctx:       rt.Ctx,
		Stdin:     rt.Stdin,
		Stdout:    io.Discard,
		Stderr:    rt.Stderr,
		LookupEnv: rt.LookupEnv,
	}); err != nil {
		return err
	}

	ghBin := c.GHBin
	if ghBin == "" {
		ghBin = "gh"
	}
	listJQ := `[.[] | select(.isCrossRepository == false)][0].number // empty`
	number, err := ghRunTrim(rt, ghBin, "pr", "list", "--repo", c.Repo,
		"--head", c.Branch, "--state", "open", "--json", "number,isCrossRepository", "--jq", listJQ)
	if err != nil {
		return ghErrHint("list open PR for "+c.Branch, tokenKind, err)
	}

	head, err := c.prepareBranch(rt, ghBin, number)
	if err != nil {
		return err
	}
	oid, err := c.commitProfile(rt, ghBin, head)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(rt.Stdout, "commit %s on %s\n", oid, c.Branch)

	if number != "" {
		if _, eErr := ghRunTrim(rt, ghBin, "pr", "edit", number, "--repo", c.Repo,
			"--title", c.Title, "--body-file", c.BodyFile); eErr != nil {
			return ghErrHint("edit PR #"+number, tokenKind, eErr)
		}
		_, _ = fmt.Fprintf(rt.Stdout, "updated pull request #%s\n", number)
	} else {
		if _, cErr := ghRunTrim(rt, ghBin, "pr", "create", "--repo", c.Repo,
			"--base", c.BaseBranch, "--head", c.Branch, "--title", c.Title, "--body-file", c.BodyFile); cErr != nil {
			return ghErrHint("create PR", tokenKind, cErr)
		}
		number, err = ghRunTrim(rt, ghBin, "pr", "list", "--repo", c.Repo,
			"--head", c.Branch, "--state", "open", "--json", "number,isCrossRepository", "--jq", listJQ)
		if err != nil || number == "" {
			return fmt.Errorf("pull request not found after creation")
		}
	}

	if tokenKind != "custom" {
		if _, err := ghRunTrim(
			rt,
			ghBin,
			"workflow",
			"run",
			c.Workflow,
			"--repo",
			c.Repo,
			"--ref",
			c.Branch,
		); err != nil {
			return ghErrHint("dispatch "+c.Workflow, tokenKind, err)
		}
		_, _ = fmt.Fprintf(rt.Stdout, "dispatched %s on %s\n", c.Workflow, c.Branch)
	}
	if _, err := ghRunTrim(rt, ghBin, "pr", "merge", number, "--repo", c.Repo, "--auto", "--squash"); err != nil {
		return ghErrHint("enable auto-merge on PR #"+number, tokenKind, err)
	}
	_, _ = fmt.Fprintf(rt.Stdout, "auto-merge enabled on pull request #%s\n", number)
	return nil
}

func (c *OpenPRCmd) prepareBranch(rt *runtime.Runtime, ghBin, openNumber string) (string, error) {
	head, err := ghRunTrim(rt, ghBin, "api",
		fmt.Sprintf("repos/%s/git/ref/heads/%s", c.Repo, c.Branch), "--jq", ".object.sha")
	if err == nil && head != "" {
		if openNumber != "" {
			_, _ = fmt.Fprintf(rt.Stdout,
				"branch %s exists at %s with open PR #%s: adding commit on top\n", c.Branch, head, openNumber)
			behind, bErr := ghRunTrim(rt, ghBin, "api",
				fmt.Sprintf("repos/%s/compare/%s...%s", c.Repo, c.BaseBranch, head), "--jq", ".behind_by")
			if bErr == nil && behind != "" && behind != "0" {
				_, _ = fmt.Fprintf(rt.Stdout,
					"branch %s is behind %s (%s commits)\n", c.Branch, c.BaseBranch, behind)
			}
			return head, nil
		}
		if _, delErr := ghRunTrim(rt, ghBin, "api", "-X", "DELETE",
			fmt.Sprintf("repos/%s/git/refs/heads/%s", c.Repo, c.Branch)); delErr != nil {
			return "", fmt.Errorf("delete stale branch %s: %w", c.Branch, delErr)
		}
	}
	return c.createBranch(rt, ghBin)
}

func (c *OpenPRCmd) createBranch(rt *runtime.Runtime, ghBin string) (string, error) {
	tip, err := ghRunTrim(rt, ghBin, "api",
		fmt.Sprintf("repos/%s/git/ref/heads/%s", c.Repo, c.BaseBranch), "--jq", ".object.sha")
	if err != nil {
		return "", fmt.Errorf("read head of %s: %w", c.BaseBranch, err)
	}
	if !sha40HexRe.MatchString(tip) {
		return "", fmt.Errorf("head of %s is not a commit id: %q", c.BaseBranch, tip)
	}
	_, _ = fmt.Fprintf(rt.Stderr,
		"profile measured at %s; branch starts at head of %s, %s\n", c.BaseSHA, c.BaseBranch, tip)
	if _, err := ghRunTrim(rt, ghBin, "api", fmt.Sprintf("repos/%s/git/refs", c.Repo),
		"-f", "ref=refs/heads/"+c.Branch, "-f", "sha="+tip); err != nil {
		return "", fmt.Errorf("create branch %s at %s: %w", c.Branch, tip, err)
	}
	return tip, nil
}

func (c *OpenPRCmd) commitProfile(rt *runtime.Runtime, ghBin, head string) (string, error) {
	raw, err := os.ReadFile(c.Profile)
	if err != nil {
		return "", err
	}
	b64 := base64.StdEncoding.EncodeToString(raw)
	payload := map[string]any{
		"query": "mutation($input: CreateCommitOnBranchInput!) { createCommitOnBranch(input: $input) { commit { oid } } }",
		"variables": map[string]any{
			"input": map[string]any{
				"branch":          map[string]string{"repositoryNameWithOwner": c.Repo, "branchName": c.Branch},
				"expectedHeadOid": head,
				"message": map[string]string{
					"headline": c.Title,
					"body":     "Produced by the PGO workflow.",
				},
				"fileChanges": map[string]any{
					"additions": []map[string]string{{"path": c.ProfilePath, "contents": b64}},
				},
			},
		},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	reqFile, err := os.CreateTemp("", "pgo-graphql-*.json")
	if err != nil {
		return "", err
	}
	reqPath := reqFile.Name()
	defer func() { _ = os.Remove(reqPath) }()
	_, wErr := reqFile.Write(data)
	cErr := reqFile.Close()
	if wErr != nil {
		return "", wErr
	}
	if cErr != nil {
		return "", cErr
	}
	oid, err := ghRunTrim(rt, ghBin, "api", "graphql", "--input", reqPath,
		"--jq", ".data.createCommitOnBranch.commit.oid // empty")
	if err != nil {
		return "", fmt.Errorf("commit profile on %s: %w", c.Branch, err)
	}
	if oid == "" {
		return "", fmt.Errorf("createCommitOnBranch returned no commit")
	}
	return oid, nil
}

func ghErrHint(op, tokenKind string, err error) error {
	if tokenKind == "github" {
		msg := err.Error()
		if strings.Contains(msg, "403") || strings.Contains(msg, "Resource not accessible") {
			return fmt.Errorf("%s: %w (configure PGO_PR_TOKEN with a token allowed to write PRs)", op, err)
		}
	}
	return fmt.Errorf("%s: %w", op, err)
}

func ghRunTrim(rt *runtime.Runtime, ghBin string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := proc.Command(rt.Ctx, ghBin, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		msg := strings.TrimSpace(stderr.String())
		if msg == "" && errors.As(err, &exitErr) {
			msg = strings.TrimSpace(string(exitErr.Stderr))
		}
		if msg != "" {
			return "", fmt.Errorf("%w: %s", err, msg)
		}
		return "", err
	}
	return strings.TrimSpace(stdout.String()), nil
}
