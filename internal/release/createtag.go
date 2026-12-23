package release

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/go-github/v83/github"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/ghapi"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// CreateTagCmd creates an annotated tag via the official go-github client and reads it back to verify.
type CreateTagCmd struct {
	Repo    string `env:"REPO,GITHUB_REPOSITORY" help:"Repository in owner/name format." name:"repo" required:""`
	Tag     string `env:"TAG" help:"Tag name to create." name:"tag" required:""`
	Commit  string `env:"COMMIT" help:"Target commit SHA." name:"commit" required:""`
	Message string `help:"Tag message (default: tag name)." name:"message"`
	Token   string `env:"GH_TOKEN,GITHUB_TOKEN" help:"GitHub API token." name:"token"`
	APIURL  string `env:"GITHUB_API_URL" help:"Override GitHub API base URL." name:"api-url"`
}

// Run creates and verifies the annotated tag.
func (c *CreateTagCmd) Run(rt *runtime.Runtime) error {
	if !gitSHARe.MatchString(c.Commit) {
		msg := "the planned commit is not a valid git object name"
		gha.ErrorAnnotation(rt.Stdout, "", msg)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
	}
	owner, repo, err := ghapi.SplitRepo(c.Repo)
	if err != nil {
		gha.ErrorAnnotation(rt.Stdout, "", err.Error())
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: err, Printed: true}
	}

	msg := c.Message
	if msg == "" {
		msg = c.Tag
	}

	client, err := ghapi.NewClient(c.APIURL, c.Token, rt.LookupEnv)
	if err != nil {
		return err
	}
	fallback := fmt.Sprintf(
		"Fallback: git tag -s %s %s && git push origin refs/tags/%s",
		c.Tag, c.Commit, c.Tag,
	)

	now := time.Now().UTC()
	created, _, err := client.Git.CreateTag(rt.Ctx, owner, repo, github.CreateTag{
		Tag:     c.Tag,
		Message: msg,
		Object:  c.Commit,
		Type:    "commit",
		Tagger: &github.CommitAuthor{
			Name:  github.Ptr("github-actions[bot]"),
			Email: github.Ptr("41898282+github-actions[bot]@users.noreply.github.com"),
			Date:  &github.Timestamp{Time: now},
		},
	})
	if err != nil {
		out := fmt.Sprintf("creating the tag object of %s was refused (%v). %s", c.Tag, err, fallback)
		gha.ErrorAnnotation(rt.Stdout, "", out)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(out), Printed: true}
	}
	tagSHA := created.GetSHA()
	if !gitSHARe.MatchString(tagSHA) {
		out := fmt.Sprintf("the API returned no valid tag object SHA for %s", c.Tag)
		gha.ErrorAnnotation(rt.Stdout, "", out)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(out), Printed: true}
	}

	if _, _, err := client.Git.CreateRef(rt.Ctx, owner, repo, github.CreateRef{
		Ref: "refs/tags/" + c.Tag,
		SHA: tagSHA,
	}); err != nil {
		var out string
		if strings.Contains(strings.ToLower(err.Error()), "already exists") {
			out = fmt.Sprintf("tag %s appeared during the run (reference already exists): start the run again, the plan reuses it", c.Tag)
		} else {
			out = fmt.Sprintf("creating ref refs/tags/%s was refused (%v). %s", c.Tag, err, fallback)
		}
		gha.ErrorAnnotation(rt.Stdout, "", out)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(out), Printed: true}
	}

	refObj, _, err := client.Git.GetRef(rt.Ctx, owner, repo, "tags/"+c.Tag)
	if err != nil {
		return fmt.Errorf("read back refs/tags/%s: %w", c.Tag, err)
	}
	if refObj.GetObject().GetType() != "tag" || refObj.GetObject().GetSHA() != tagSHA {
		out := fmt.Sprintf("refs/tags/%s is not the annotated tag just created", c.Tag)
		gha.ErrorAnnotation(rt.Stdout, "", out)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(out), Printed: true}
	}

	tagObj, _, err := client.Git.GetTag(rt.Ctx, owner, repo, tagSHA)
	if err != nil {
		return fmt.Errorf("read back tag object %s: %w", tagSHA, err)
	}
	if tagObj.GetObject().GetSHA() != c.Commit {
		out := fmt.Sprintf("tag %s points at %s, not at the planned commit %s", c.Tag, tagObj.GetObject().GetSHA(), c.Commit)
		gha.ErrorAnnotation(rt.Stdout, "", out)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(out), Printed: true}
	}

	_, _ = fmt.Fprintf(rt.Stdout, "created annotated tag %s on %s\n", c.Tag, c.Commit)
	return nil
}
