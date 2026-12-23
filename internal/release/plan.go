package release

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// PlanCmd unifies release-plan rules across semaphore, semaffore, and huma-middleware.
type PlanCmd struct {
	EventName            string   `default:"workflow_dispatch" env:"EVENT_NAME,GITHUB_EVENT_NAME" help:"GitHub event name (workflow_dispatch or push)." name:"event-name"`
	Ref                  string   `env:"REF,GITHUB_REF" help:"Git ref (e.g. refs/heads/main)." name:"ref"`
	RefName              string   `env:"REF_NAME,GITHUB_REF_NAME" help:"Git ref short name (e.g. main or v0.1.0)." name:"ref-name"`
	SHA                  string   `env:"SHA,GITHUB_SHA" help:"Commit SHA to release (default: git rev-parse HEAD)." name:"sha"`
	Bump                 string   `env:"INPUT_BUMP,BUMP" help:"Version bump (patch, minor, or major)." name:"bump"`
	DryRun               string   `default:"true" env:"INPUT_DRY_RUN,DRY_RUN" help:"Dry run flag: true or false." name:"dry-run"`
	ReleaseTag           string   `env:"INPUT_RELEASE_TAG,RELEASE_TAG" help:"Existing tag to re-publish without creating." name:"release-tag"`
	AllowedBumps         []string `default:"patch,minor,major" help:"Allowed bump values." name:"allowed-bumps"`
	InitialVersion       string   `default:"v0.1.0" help:"First release version when no stable tags exist." name:"initial-version"`
	AllowMajorV2         bool     `help:"Allow major >= 2 tags (disable Go module /vN guard)." name:"allow-major-v2"`
	AllowPrerelease      bool     `help:"Allow pre-release suffixes (-alpha.N, -beta.N, -rc.N)." name:"allow-prerelease"`
	AllowPush            bool     `help:"Allow push events on tags." name:"allow-push"`
	ResumeExisting       bool     `help:"Reuse the highest stable tag when it already points at HEAD/SHA." name:"resume-existing"`
	CheckPrereleaseFloor bool     `help:"Refuse initial version if a higher pre-release tag exists." name:"check-prerelease-floor"`
	RequireOnMain        bool     `help:"Require HEAD/SHA to be an ancestor of main-ref on non-dry runs." name:"require-on-main"`
	MainRef              string   `default:"refs/remotes/origin/main" help:"Remote main ref checked by --require-on-main." name:"main-ref"`
	ModulePath           string   `help:"Optional Go module path shown in the step summary." name:"module-path"`
	Dir                  string   `default:"." help:"Git repository directory." name:"dir"`
}

// Run computes and validates the release plan.
func (c *PlanCmd) Run(rt *runtime.Runtime) error {
	fail := func(msg string) error {
		gha.ErrorAnnotation(rt.Stdout, "", msg)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
	}

	commit := c.SHA
	if commit == "" {
		out, err := gitOut(rt, c.Dir, "rev-parse", "HEAD")
		if err != nil {
			return fail(fmt.Sprintf("cannot determine HEAD commit: %v", err))
		}
		commit = out
	}

	var (
		tag       string
		latestTag string
		dry       bool
		createTag bool
		resume    bool
		summary   string
	)

	switch c.EventName {
	case "push":
		if !c.AllowPush {
			return fail("a release is started by hand (workflow_dispatch), not by push")
		}
		dry = false
		tag = c.RefName
		if tag == "" {
			return fail("push event requires --ref-name")
		}
		if !c.validReleaseTag(tag) {
			return fail(fmt.Sprintf("%s is not a release version", tag))
		}
	case "workflow_dispatch":
		if c.ReleaseTag != "" {
			if c.DryRun != "false" {
				return fail("release_tag publishes a tag: set dry_run=false")
			}
			dry = false
			tag = c.ReleaseTag
			if !c.validReleaseTag(tag) {
				return fail(fmt.Sprintf("%s is not a release version", tag))
			}
			if !gitRefExists(rt, c.Dir, "refs/tags/"+tag) {
				return fail(fmt.Sprintf("tag %s does not exist: release_tag never creates a tag", tag))
			}
			wantRef := "refs/tags/" + tag
			if c.Ref != wantRef {
				return fail(fmt.Sprintf("release_tag needs the run to be started on the tag (%s)", wantRef))
			}
		} else {
			var err error
			tag, latestTag, dry, createTag, resume, summary, err = c.planBump(rt, commit, fail)
			if err != nil {
				return err
			}
		}
	default:
		return fail(fmt.Sprintf("a release is started by workflow_dispatch (got %s)", c.EventName))
	}

	if summary != "" {
		if err := gha.AppendSummary(rt.SummaryPath(), summary); err != nil {
			return err
		}
	}

	dryStr := boolStr(dry)
	createStr := boolStr(createTag)
	resumeStr := boolStr(resume)
	version := strings.TrimPrefix(tag, "v")

	return gha.WriteOutputs(rt.OutputPath(), map[string]string{
		"dry-run":    dryStr,
		"tag":        tag,
		"version":    version,
		"latest":     latestTag,
		"commit":     commit,
		"create-tag": createStr,
		"resume":     resumeStr,
	})
}

func (c *PlanCmd) planBump(
	rt *runtime.Runtime,
	commit string,
	fail func(string) error,
) (tag, latestTag string, dry, createTag, resume bool, summary string, err error) {
	switch c.DryRun {
	case "true":
		dry = true
	case "false":
		dry = false
	default:
		return "", "", false, false, false, "", fail(fmt.Sprintf("dry_run must be true or false, not %q", c.DryRun))
	}

	bump := c.Bump
	if bump == "" {
		bump = defaultBump(c.AllowedBumps)
	}
	if bump != "patch" && bump != "minor" && bump != "major" {
		return "", "", false, false, false, "", fail(fmt.Sprintf("unknown bump %q (allowed: %s)", bump, strings.Join(c.AllowedBumps, ", ")))
	}
	if !slices.Contains(c.AllowedBumps, bump) {
		return "", "", false, false, false, "", fail(fmt.Sprintf("bump '%s' is not offered: choose %s", bump, strings.Join(c.AllowedBumps, " or ")))
	}

	if !dry && c.Ref != "refs/heads/main" {
		return "", "", false, false, false, "", fail("a release is cut from main only: pick main in 'Use workflow from'")
	}

	tags, err := listGitTags(rt, c.Dir)
	if err != nil {
		return "", "", false, false, false, "", fail(fmt.Sprintf("list git tags: %v", err))
	}

	latestSV, hasLatest := findHighestStable(tags)
	if hasLatest {
		latestTag = latestSV.String()
	}

	if !hasLatest {
		initSV, ok := ParseStable(c.InitialVersion)
		if !ok {
			return "", "", false, false, false, "", fail(fmt.Sprintf("invalid --initial-version %q", c.InitialVersion))
		}
		if c.CheckPrereleaseFloor {
			if highPre, okPre := findHighestPrereleaseBase(tags); okPre && Compare(highPre, initSV) > 0 {
				return "", "", false, false, false, "", fail(fmt.Sprintf(
					"only pre-release tags exist and the highest is for %s: tag the first stable version by hand, not %s",
					highPre.String(), initSV.String(),
				))
			}
		}
		tag = initSV.String()
	} else {
		latestCommit, revErr := gitOut(rt, c.Dir, "rev-list", "-n", "1", "refs/tags/"+latestTag)
		if c.ResumeExisting && revErr == nil && latestCommit == commit {
			tag = latestTag
			resume = true
		} else {
			nextSV, bErr := latestSV.Bump(bump)
			if bErr != nil {
				return "", "", false, false, false, "", fail(bErr.Error())
			}
			tag = nextSV.String()
		}
	}

	nextSV, ok := ParseStable(tag)
	if !ok {
		return "", "", false, false, false, "", fail(fmt.Sprintf("%s is not a release version (vMAJOR.MINOR.PATCH)", tag))
	}
	if !c.AllowMajorV2 && nextSV.Major >= 2 {
		return "", "", false, false, false, "", fail(fmt.Sprintf("refusing %s: major >= 2 needs a /vN module path first", tag))
	}
	if !resume && gitRefExists(rt, c.Dir, "refs/tags/"+tag) {
		return "", "", false, false, false, "", fail(fmt.Sprintf("refusing to overwrite existing tag %s", tag))
	}

	if !dry {
		if c.RequireOnMain {
			if !gitRefExists(rt, c.Dir, c.MainRef) {
				return "", "", false, false, false, "", fail(fmt.Sprintf("%s is not fetched (the checkout needs the full history)", c.MainRef))
			}
			cmd := exec.CommandContext(rt.Ctx, "git", "-C", c.Dir, "merge-base", "--is-ancestor", commit, c.MainRef)
			if err := cmd.Run(); err != nil {
				return "", "", false, false, false, "", fail(fmt.Sprintf("commit %s is not on main", commit))
			}
		}
		if !resume {
			createTag = true
		}
	}

	latestDisplay := latestTag
	if latestDisplay == "" {
		latestDisplay = "none"
	}
	_, _ = fmt.Fprintf(rt.Stdout, "Next version: %s (latest stable tag: %s, bump: %s, resume: %t)\n", tag, latestDisplay, bump, resume)

	var b strings.Builder
	b.WriteString("### Release plan\n")
	_, _ = fmt.Fprintf(&b, "- latest stable tag: `%s`\n", latestDisplay)
	_, _ = fmt.Fprintf(&b, "- bump: `%s`\n", bump)
	_, _ = fmt.Fprintf(&b, "- version: `%s` (created by this run: `%t`, existing tag on this commit: `%t`)\n", tag, createTag, resume)
	_, _ = fmt.Fprintf(&b, "- dry run: `%t`\n", dry)
	if resume {
		b.WriteString("- the tag already exists on this commit: it is kept and only the release is created\n")
	}
	if c.ModulePath != "" {
		_, _ = fmt.Fprintf(&b, "- fetch it with: `go get %s@%s`\n", c.ModulePath, tag)
	}
	return tag, latestTag, dry, createTag, resume, b.String(), nil
}

func (c *PlanCmd) validReleaseTag(tag string) bool {
	if c.AllowPrerelease {
		_, ok := ParseRelease(tag)
		return ok
	}
	_, ok := ParseStable(tag)
	return ok
}

func defaultBump(allowed []string) string {
	if slices.Contains(allowed, "minor") {
		return "minor"
	}
	if len(allowed) > 0 {
		return allowed[0]
	}
	return "minor"
}

func findHighestStable(tags []string) (Semver, bool) {
	var best Semver
	found := false
	for _, t := range tags {
		sv, ok := ParseStable(t)
		if !ok {
			continue
		}
		if !found || Compare(sv, best) > 0 {
			best = sv
			found = true
		}
	}
	return best, found
}

func findHighestPrereleaseBase(tags []string) (Semver, bool) {
	var best Semver
	found := false
	for _, t := range tags {
		sv, ok := parseAnyPrereleaseBase(t)
		if !ok {
			continue
		}
		if !found || Compare(sv, best) > 0 {
			best = sv
			found = true
		}
	}
	return best, found
}

func listGitTags(rt *runtime.Runtime, dir string) ([]string, error) {
	out, err := gitOut(rt, dir, "tag", "--list", "v*")
	if err != nil {
		return nil, err
	}
	var tags []string
	sc := bufio.NewScanner(bytes.NewReader([]byte(out)))
	for sc.Scan() {
		t := strings.TrimSpace(sc.Text())
		if t != "" {
			tags = append(tags, t)
		}
	}
	return tags, nil
}

func gitOut(rt *runtime.Runtime, dir string, args ...string) (string, error) {
	fullArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(rt.Ctx, "git", fullArgs...)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func gitRefExists(rt *runtime.Runtime, dir, ref string) bool {
	cmd := exec.CommandContext(rt.Ctx, "git", "-C", dir, "rev-parse", "-q", "--verify", ref)
	return cmd.Run() == nil
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
