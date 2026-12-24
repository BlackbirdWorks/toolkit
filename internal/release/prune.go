package release

import (
	"fmt"

	"github.com/google/go-github/v83/github"

	"github.com/blackbirdworks/toolkit/internal/ghapi"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// PruneCmd deletes old GitHub Releases while keeping the newest N.
type PruneCmd struct {
	Repo               string `env:"REPO,GITHUB_REPOSITORY" help:"Repository in owner/name format." name:"repo" required:""`
	Keep               int    `default:"10" help:"Number of newest releases to keep." name:"keep"`
	IncludeDrafts      bool   `help:"Include draft releases in the count and deletion." name:"include-drafts"`
	IncludePrereleases bool   `help:"Include pre-releases in the count and deletion." name:"include-prereleases"`
	DeleteTags         bool   `help:"Also delete the git tag reference for each pruned release." name:"delete-tags"`
	DryRun             bool   `help:"Print releases that would be deleted without deleting them." name:"dry-run"`
	Token              string `env:"GH_TOKEN,GITHUB_TOKEN" help:"GitHub API token." name:"token"`
	APIURL             string `env:"GITHUB_API_URL" help:"Override GitHub API base URL." name:"api-url"`
}

// Run lists releases and deletes those older than the newest Keep entries.
func (c *PruneCmd) Run(rt *runtime.Runtime) error {
	if c.Keep < 0 {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: fmt.Errorf("--keep must be >= 0 (got %d)", c.Keep)}
	}
	owner, repo, err := ghapi.SplitRepo(c.Repo)
	if err != nil {
		return err
	}
	client, err := ghapi.NewClient(c.APIURL, c.Token, rt.LookupEnv)
	if err != nil {
		return err
	}

	opts := &github.ListOptions{PerPage: 100}
	var eligible []*github.RepositoryRelease
	for {
		page, resp, err := client.Repositories.ListReleases(rt.Ctx, owner, repo, opts)
		if err != nil {
			return err
		}
		for _, rel := range page {
			if !c.IncludeDrafts && rel.GetDraft() {
				continue
			}
			if !c.IncludePrereleases && rel.GetPrerelease() {
				continue
			}
			eligible = append(eligible, rel)
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}

	if len(eligible) <= c.Keep {
		_, _ = fmt.Fprintf(rt.Stdout, "keeping all %d release(s) (keep=%d)\n", len(eligible), c.Keep)
		return nil
	}
	toDelete := eligible[c.Keep:]
	for _, rel := range toDelete {
		tag := rel.GetTagName()
		if c.DryRun {
			_, _ = fmt.Fprintf(rt.Stdout, "would delete release %s (id %d)\n", tag, rel.GetID())
			continue
		}
		if _, err := client.Repositories.DeleteRelease(rt.Ctx, owner, repo, rel.GetID()); err != nil {
			return fmt.Errorf("delete release %s (%d): %w", tag, rel.GetID(), err)
		}
		_, _ = fmt.Fprintf(rt.Stdout, "deleted release %s (id %d)\n", tag, rel.GetID())
		if c.DeleteTags && tag != "" {
			if _, err := client.Git.DeleteRef(rt.Ctx, owner, repo, "tags/"+tag); err != nil && !ghapi.IsNotFound(err) {
				return fmt.Errorf("delete tag %s: %w", tag, err)
			}
		}
	}
	return nil
}
