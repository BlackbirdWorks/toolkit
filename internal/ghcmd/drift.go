package ghcmd

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/google/go-github/v83/github"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/ghapi"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// DriftCmd detects drift between regenerated and committed files and optionally fails or opens a PR.
type DriftCmd struct {
	Mode             string   `default:"fail" enum:"fail,check,pr" help:"Action on drift: fail, check, or pr." name:"mode"`
	Paths            []string `help:"Working-tree file paths to compare against HEAD via git diff." name:"paths"`
	Files            []string `help:"Pairs of repoPath=generatedPath to compare byte-for-byte." name:"file"`
	Repo             string   `env:"REPO,GITHUB_REPOSITORY" help:"Repository in owner/name format (required for --mode=pr)." name:"repo"`
	Base             string   `default:"main" help:"Base branch for drift PR." name:"base"`
	Branch           string   `help:"Branch name for drift PR (required for --mode=pr)." name:"branch"`
	Title            string   `default:"chore: refresh generated files" help:"PR title and commit headline." name:"title"`
	CommitMessage    string   `help:"Commit body message." name:"commit-message"`
	Body             string   `help:"PR body markdown." name:"body"`
	BodyFile         string   `help:"Path to PR body markdown file." name:"body-file"`
	DispatchWorkflow string   `help:"Optional workflow file to dispatch on --branch after opening PR." name:"dispatch-workflow"`
	Dir              string   `default:"." help:"Git repository directory." name:"dir"`
	Token            string   `env:"GH_TOKEN,GITHUB_TOKEN" help:"GitHub API token." name:"token"`
	APIURL           string   `env:"GITHUB_API_URL" help:"Override GitHub API base URL." name:"api-url"`
	GraphQLURL       string   `env:"GITHUB_GRAPHQL_URL" help:"Override GitHub GraphQL URL." name:"graphql-url"`
}

type driftChange struct {
	repoPath string
	content  []byte
}

// Run detects drift, writes changed=true|false, and fails or opens/updates a PR.
func (c *DriftCmd) Run(rt *runtime.Runtime) error {
	changes, err := c.collectChanges(rt)
	if err != nil {
		return err
	}
	changed := len(changes) > 0
	val := "false"
	if changed {
		val = "true"
	}
	if err := gha.WriteOutput(rt.OutputPath(), "changed", val); err != nil {
		return err
	}
	if !changed {
		_, _ = fmt.Fprintln(rt.Stdout, "changed=false")
		return nil
	}
	_, _ = fmt.Fprintf(rt.Stdout, "changed=true (%d file(s))\n", len(changes))

	switch c.Mode {
	case "check":
		return nil
	case "fail":
		names := make([]string, len(changes))
		for i, ch := range changes {
			names[i] = ch.repoPath
		}
		return &runtime.ExitError{
			Code: runtime.ExitFailure,
			Err:  fmt.Errorf("generated file drift detected: %s", strings.Join(names, ", ")),
		}
	case "pr":
		return c.openOrUpdatePR(rt, changes)
	default:
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: fmt.Errorf("unknown --mode %q", c.Mode)}
	}
}

func (c *DriftCmd) collectChanges(rt *runtime.Runtime) ([]driftChange, error) {
	var changes []driftChange
	for _, spec := range c.Files {
		repoPath, genPath, ok := strings.Cut(spec, "=")
		repoPath = strings.TrimSpace(repoPath)
		genPath = strings.TrimSpace(genPath)
		if !ok || repoPath == "" || genPath == "" {
			return nil, &runtime.ExitError{
				Code: runtime.ExitUsage,
				Err:  fmt.Errorf("invalid --file %q (want repoPath=generatedPath)", spec),
			}
		}
		genData, err := os.ReadFile(genPath)
		if err != nil {
			return nil, fmt.Errorf("read generated file %s: %w", genPath, err)
		}
		origData, err := os.ReadFile(repoPath)
		if err == nil && bytes.Equal(origData, genData) {
			continue
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read committed file %s: %w", repoPath, err)
		}
		changes = append(changes, driftChange{repoPath: repoPath, content: genData})
	}
	if len(c.Paths) > 0 {
		args := append([]string{"-C", c.Dir, "diff", "--name-only", "HEAD", "--"}, c.Paths...)
		out, err := proc.Command(rt.Ctx, "git", args...).Output()
		if err != nil {
			return nil, fmt.Errorf("git diff: %w", err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			p := strings.TrimSpace(line)
			if p == "" {
				continue
			}
			data, rErr := os.ReadFile(c.Dir + "/" + p)
			if rErr != nil {
				return nil, fmt.Errorf("read drifted file %s: %w", p, rErr)
			}
			changes = append(changes, driftChange{repoPath: p, content: data})
		}
	}
	return changes, nil
}

func (c *DriftCmd) openOrUpdatePR(rt *runtime.Runtime, changes []driftChange) error {
	if c.Repo == "" || c.Branch == "" {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("--mode=pr requires --repo and --branch")}
	}
	owner, repo, err := ghapi.SplitRepo(c.Repo)
	if err != nil {
		return err
	}
	body := c.Body
	if c.BodyFile != "" {
		b, rErr := os.ReadFile(c.BodyFile)
		if rErr != nil {
			return fmt.Errorf("read --body-file %s: %w", c.BodyFile, rErr)
		}
		body = string(b)
	}

	client, err := ghapi.NewClient(c.APIURL, c.Token, rt.LookupEnv)
	if err != nil {
		return err
	}

	prs, _, err := client.PullRequests.List(rt.Ctx, owner, repo, &github.PullRequestListOptions{
		State: "open",
		Head:  owner + ":" + c.Branch,
	})
	if err != nil {
		return err
	}
	var existingPR *github.PullRequest
	if len(prs) > 0 {
		existingPR = prs[0]
	}

	var headSHA string
	ref, _, refErr := client.Git.GetRef(rt.Ctx, owner, repo, "heads/"+c.Branch)
	if refErr == nil && existingPR != nil {
		headSHA = ref.GetObject().GetSHA()
	} else {
		if refErr == nil {
			_, _ = client.Git.DeleteRef(rt.Ctx, owner, repo, "heads/"+c.Branch)
		}
		baseRef, _, bErr := client.Git.GetRef(rt.Ctx, owner, repo, "heads/"+c.Base)
		if bErr != nil {
			return fmt.Errorf("read base ref %s: %w", c.Base, bErr)
		}
		headSHA = baseRef.GetObject().GetSHA()
		if _, _, cErr := client.Git.CreateRef(rt.Ctx, owner, repo, github.CreateRef{
			Ref: "refs/heads/" + c.Branch,
			SHA: headSHA,
		}); cErr != nil {
			return fmt.Errorf("create branch %s: %w", c.Branch, cErr)
		}
	}

	token := c.Token
	if token == "" {
		token = gha.Lookup(rt.LookupEnv, "GITHUB_TOKEN")
	}
	if token == "" {
		token = gha.Lookup(rt.LookupEnv, "GH_TOKEN")
	}
	gqlURL := c.GraphQLURL
	if gqlURL == "" {
		if c.APIURL != "" {
			gqlURL = strings.TrimRight(c.APIURL, "/") + "/graphql"
		} else {
			gqlURL = "https://api.github.com/graphql"
		}
	}

	additions := make([]map[string]string, 0, len(changes))
	for _, ch := range changes {
		additions = append(additions, map[string]string{
			"path":     ch.repoPath,
			"contents": base64.StdEncoding.EncodeToString(ch.content),
		})
	}
	msgObj := map[string]string{"headline": c.Title}
	if c.CommitMessage != "" {
		msgObj["body"] = c.CommitMessage
	}
	gqlPayload, err := json.Marshal(map[string]any{
		"query": "mutation($input: CreateCommitOnBranchInput!) { createCommitOnBranch(input: $input) { commit { oid } } }",
		"variables": map[string]any{
			"input": map[string]any{
				"branch": map[string]string{
					"repositoryNameWithOwner": c.Repo,
					"branchName":              c.Branch,
				},
				"expectedHeadOid": headSHA,
				"message":         msgObj,
				"fileChanges":     map[string]any{"additions": additions},
			},
		},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(rt.Ctx, http.MethodPost, gqlURL, bytes.NewReader(gqlPayload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return fmt.Errorf("createCommitOnBranch HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var gqlResp struct {
		Data struct {
			CreateCommitOnBranch struct {
				Commit struct {
					OID string `json:"oid"`
				} `json:"commit"`
			} `json:"createCommitOnBranch"`
		} `json:"data"`
	}
	if err := json.Unmarshal(respBody, &gqlResp); err != nil {
		return fmt.Errorf("decode GraphQL response: %w", err)
	}
	if gqlResp.Data.CreateCommitOnBranch.Commit.OID == "" {
		return errors.New("createCommitOnBranch returned empty commit oid")
	}

	if existingPR != nil {
		_, _, err = client.PullRequests.Edit(rt.Ctx, owner, repo, existingPR.GetNumber(), &github.PullRequest{
			Title: github.Ptr(c.Title),
			Body:  github.Ptr(body),
		})
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(rt.Stdout, "updated drift PR #%d\n", existingPR.GetNumber())
	} else {
		created, _, err := client.PullRequests.Create(rt.Ctx, owner, repo, &github.NewPullRequest{
			Title: github.Ptr(c.Title),
			Head:  github.Ptr(c.Branch),
			Base:  github.Ptr(c.Base),
			Body:  github.Ptr(body),
		})
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(rt.Stdout, "created drift PR #%d\n", created.GetNumber())
	}

	if c.DispatchWorkflow != "" {
		_, err = client.Actions.CreateWorkflowDispatchEventByFileName(
			rt.Ctx, owner, repo, c.DispatchWorkflow,
			github.CreateWorkflowDispatchEventRequest{Ref: c.Branch},
		)
		if err != nil {
			return fmt.Errorf("dispatch workflow %s: %w", c.DispatchWorkflow, err)
		}
	}
	return nil
}
