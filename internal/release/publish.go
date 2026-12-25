package release

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/go-github/v83/github"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/ghapi"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// PreflightCmd validates release preconditions (unpublished release, required check run, HEAD match, absent tag).
type PreflightCmd struct {
	Repo               string `env:"REPO,GITHUB_REPOSITORY" help:"Repository in owner/name format." name:"repo" required:""`
	Tag                string `env:"TAG" help:"Planned release tag." name:"tag" required:""`
	Commit             string `env:"COMMIT" help:"Planned commit SHA." name:"commit" required:""`
	RequireUnpublished bool   `help:"Fail unless GET /releases/tags/<tag> returns 404." name:"require-unpublished"`
	RequireCheck       string `help:"Require this check run name to have conclusion=success on --commit." name:"require-check"`
	RequireHead        bool   `help:"Require git rev-parse HEAD in --dir to equal --commit." name:"require-head"`
	RequireTagAbsent   bool   `help:"Require refs/tags/<tag> not to exist locally." name:"require-tag-absent"`
	Dir                string `default:"." help:"Git repository directory." name:"dir"`
	Token              string `env:"GH_TOKEN,GITHUB_TOKEN" help:"GitHub API token." name:"token"`
	APIURL             string `env:"GITHUB_API_URL" help:"Override GitHub API base URL." name:"api-url"`
}

// Run executes all requested preflight checks.
func (c *PreflightCmd) Run(rt *runtime.Runtime) error {
	owner, repo, err := ghapi.SplitRepo(c.Repo)
	if err != nil {
		return err
	}
	if c.RequireHead {
		head, hErr := gitOut(rt, c.Dir, "rev-parse", "HEAD")
		if hErr != nil {
			return fmt.Errorf("read HEAD: %w", hErr)
		}
		if head != c.Commit {
			return fmt.Errorf("HEAD is %s, expected planned commit %s", head, c.Commit)
		}
	}
	if c.RequireTagAbsent && gitRefExists(rt, c.Dir, "refs/tags/"+c.Tag) {
		return fmt.Errorf("tag %s already exists", c.Tag)
	}
	if !c.RequireUnpublished && c.RequireCheck == "" {
		return nil
	}

	client, err := ghapi.NewClient(c.APIURL, c.Token, rt.LookupEnv)
	if err != nil {
		return err
	}

	if c.RequireUnpublished {
		_, _, rErr := client.Repositories.GetReleaseByTag(rt.Ctx, owner, repo, c.Tag)
		if rErr == nil {
			return fmt.Errorf("%s is already published: a published release is never replaced", c.Tag)
		}
		if !ghapi.IsNotFound(rErr) {
			return fmt.Errorf("cannot read release %s: %w", c.Tag, rErr)
		}
		_, _ = fmt.Fprintf(rt.Stdout, "%s has no published release\n", c.Tag)
	}

	if c.RequireCheck != "" {
		opts := &github.ListCheckRunsOptions{ListOptions: github.ListOptions{PerPage: 100}}
		conclusion := ""
		found := false
		for {
			res, resp, lErr := client.Checks.ListCheckRunsForRef(rt.Ctx, owner, repo, c.Commit, opts)
			if lErr != nil {
				return fmt.Errorf("list check runs for %s: %w", c.Commit, lErr)
			}
			for _, cr := range res.CheckRuns {
				if cr.GetName() == c.RequireCheck {
					conclusion = cr.GetConclusion()
					found = true
					break
				}
			}
			if found || resp == nil || resp.NextPage == 0 {
				break
			}
			opts.Page = resp.NextPage
		}
		if !found || conclusion != "success" {
			disp := conclusion
			if !found || disp == "" {
				disp = "missing"
			}
			return fmt.Errorf("%s is '%s' on %s: release a commit whose CI passed", c.RequireCheck, disp, c.Commit)
		}
		short := c.Commit
		if len(short) > 7 {
			short = short[:7]
		}
		_, _ = fmt.Fprintf(rt.Stdout, "%s succeeded on %s\n", c.RequireCheck, short)
	}
	return nil
}

// DraftIDCmd locates the single draft GitHub Release for a tag and writes release-id=.
type DraftIDCmd struct {
	Repo   string `env:"REPO,GITHUB_REPOSITORY" help:"Repository in owner/name format." name:"repo" required:""`
	Tag    string `env:"TAG" help:"Tag name of the draft release." name:"tag" required:""`
	Token  string `env:"GH_TOKEN,GITHUB_TOKEN" help:"GitHub API token." name:"token"`
	APIURL string `env:"GITHUB_API_URL" help:"Override GitHub API base URL." name:"api-url"`
}

// Run paginates releases and fails unless exactly one draft matches --tag.
func (c *DraftIDCmd) Run(rt *runtime.Runtime) error {
	owner, repo, err := ghapi.SplitRepo(c.Repo)
	if err != nil {
		return err
	}
	client, err := ghapi.NewClient(c.APIURL, c.Token, rt.LookupEnv)
	if err != nil {
		return err
	}

	opts := &github.ListOptions{PerPage: 100}
	var ids []int64
	for {
		page, resp, err := client.Repositories.ListReleases(rt.Ctx, owner, repo, opts)
		if err != nil {
			return err
		}
		for _, rel := range page {
			if rel.GetDraft() && rel.GetTagName() == c.Tag {
				ids = append(ids, rel.GetID())
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	if len(ids) != 1 {
		return fmt.Errorf("expected exactly one draft release for %s, found %d", c.Tag, len(ids))
	}
	idStr := fmt.Sprintf("%d", ids[0])
	_, _ = fmt.Fprintf(rt.Stdout, "release-id=%s\n", idStr)
	return gha.WriteOutput(rt.OutputPath(), "release-id", idStr)
}

// PublishCmd tags the verified image digest (version tag first, moving tags second)
// and publishes the draft GitHub Release last with make_latest matching whether `latest` was set.
type PublishCmd struct {
	Repo        string `env:"REPO,GITHUB_REPOSITORY" help:"Repository in owner/name format." name:"repo" required:""`
	Owner       string `env:"OWNER,GITHUB_REPOSITORY_OWNER" help:"GitHub org/owner of the container package (defaults to owner from --repo)." name:"owner"`
	Package     string `help:"Container package name (defaults to last path segment of image name)." name:"package"`
	Tag         string `env:"TAG" help:"Release tag (e.g. v1.2.3)." name:"tag" required:""`
	Image       string `help:"Verified image reference with digest (image@sha256:...)." name:"image" required:""`
	ReleaseID   int64  `env:"RELEASE_ID" help:"Numeric draft GitHub Release ID." name:"release-id" required:""`
	RequiredTag string `help:"Staging tag that must exist in GHCR listing before deciding tags." name:"required-tag"`
	Docker      string `default:"docker" env:"TOOLKIT_DOCKER" help:"Path to docker binary." name:"docker"`
	Token       string `env:"GH_TOKEN,GITHUB_TOKEN" help:"GitHub API token." name:"token"`
	APIURL      string `env:"GITHUB_API_URL" help:"Override GitHub API base URL." name:"api-url"`
}

// Run tags the image and publishes the draft release in strict order.
func (c *PublishCmd) Run(rt *runtime.Runtime) error {
	repoOwner, repoName, err := ghapi.SplitRepo(c.Repo)
	if err != nil {
		return err
	}
	if c.ReleaseID <= 0 {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("--release-id must be a positive integer")}
	}
	imageName, _, hasDigest := strings.Cut(c.Image, "@")
	if !hasDigest || imageName == "" {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: fmt.Errorf("--image must be name@sha256:..., got %q", c.Image)}
	}
	pkgOwner := c.Owner
	if pkgOwner == "" {
		pkgOwner = repoOwner
	}
	pkgName := c.Package
	if pkgName == "" {
		if idx := strings.LastIndexByte(imageName, '/'); idx >= 0 {
			pkgName = imageName[idx+1:]
		} else {
			pkgName = imageName
		}
	}

	client, err := ghapi.NewClient(c.APIURL, c.Token, rt.LookupEnv)
	if err != nil {
		return err
	}

	versions, _, err := listOrgContainerVersions(rt, client, pkgOwner, pkgName)
	if err != nil {
		return fmt.Errorf("list package versions for %s/%s: %w", pkgOwner, pkgName, err)
	}
	var existing []string
	for _, v := range versions {
		existing = append(existing, v.Metadata.Container.Tags...)
	}
	tags, err := ComputeImageTags(c.Tag, c.RequiredTag, existing)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(rt.Stdout, "tags: %s\n", strings.Join(tags, " "))

	// 1. Version tag first.
	out, cmdErr := proc.Command(
		rt.Ctx, c.Docker, "buildx", "imagetools", "create", c.Image, "--tag", imageName+":"+c.Tag,
	).CombinedOutput()
	if cmdErr != nil {
		return fmt.Errorf("set version tag %s: %w: %s", c.Tag, cmdErr, strings.TrimSpace(string(out)))
	}

	// 2. Moving tags second.
	var moveArgs []string
	for _, t := range tags {
		if t != c.Tag {
			moveArgs = append(moveArgs, "--tag", imageName+":"+t)
		}
	}
	if len(moveArgs) > 0 {
		cmdArgs := append([]string{"buildx", "imagetools", "create", c.Image}, moveArgs...)
		if out, cmdErr := proc.Command(rt.Ctx, c.Docker, cmdArgs...).CombinedOutput(); cmdErr != nil {
			return fmt.Errorf("set moving tags: %w: %s", cmdErr, strings.TrimSpace(string(out)))
		}
	}

	// 3. Publish draft release last.
	makeLatest := "false"
	latestLabel := "not latest"
	if slices.Contains(tags, "latest") {
		makeLatest = "true"
		latestLabel = "latest"
	}
	published, _, err := client.Repositories.EditRelease(rt.Ctx, repoOwner, repoName, c.ReleaseID, &github.RepositoryRelease{
		Draft:      github.Ptr(false),
		MakeLatest: github.Ptr(makeLatest),
	})
	if err != nil {
		return fmt.Errorf("publish release %d: %w", c.ReleaseID, err)
	}
	_, _ = fmt.Fprintf(rt.Stdout, "published %s (%s)\n", published.GetHTMLURL(), latestLabel)
	return nil
}
