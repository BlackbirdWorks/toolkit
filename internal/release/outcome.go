package release

import (
	"errors"
	"fmt"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// OutcomeCmd guards release workflows so a real run cannot end green without publishing.
type OutcomeCmd struct {
	DryRun  string `env:"DRY_RUN" help:"Plan dry-run output (true or false)." name:"dry-run"`
	Plan    string `env:"R_PLAN" help:"Result of plan job." name:"plan"`
	DryJob  string `env:"R_DRY_RUN_JOB" help:"Result of dry-run job." name:"dry-job"`
	Build   string `env:"R_BUILD" help:"Result of build job." name:"build"`
	Tag     string `env:"R_CREATE_TAG" help:"Result of create-tag job." name:"create-tag"`
	Release string `env:"R_RELEASE" help:"Result of release job." name:"release"`
	Images  string `env:"R_IMAGES" help:"Result of images job." name:"images"`
	Verify  string `env:"R_VERIFY" help:"Result of verify job." name:"verify"`
	Publish string `env:"R_PUBLISH" help:"Result of publish job." name:"publish"`
	Cleanup string `env:"R_CLEANUP" help:"Result of cleanup-staging job." name:"cleanup"`
}

// Run evaluates the release outcome guard.
func (c *OutcomeCmd) Run(rt *runtime.Runtime) error {
	jobs := []struct {
		name   string
		result string
	}{
		{"plan", c.Plan},
		{"dry run", c.DryJob},
		{"build", c.Build},
		{"create tag", c.Tag},
		{"release", c.Release},
		{"images", c.Images},
		{"verify", c.Verify},
		{"publish", c.Publish},
		{"cleanup-staging", c.Cleanup},
	}

	var parts []string
	for _, j := range jobs {
		val := j.result
		if val == "" {
			val = "unknown"
		}
		parts = append(parts, fmt.Sprintf("%s=%s", j.name, val))
	}
	summary := strings.Join(parts, " ")
	_, _ = fmt.Fprintf(rt.Stdout, "results: %s\n", summary)

	for _, j := range jobs {
		if j.result == "failure" || j.result == "cancelled" {
			_, _ = fmt.Fprintf(rt.Stdout, "the run is red because job '%s' %s\n", j.name, j.result)
			return nil
		}
	}

	fail := func(msg string) error {
		gha.ErrorAnnotation(rt.Stdout, "", msg)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
	}

	if c.Plan != "success" {
		planVal := c.Plan
		if planVal == "" {
			planVal = "unknown"
		}
		return fail(fmt.Sprintf("the plan job did not succeed (%s): %s", planVal, summary))
	}

	switch c.DryRun {
	case "true":
		if c.DryJob != "success" {
			return fail("a dry run did not build: " + summary)
		}
		_, _ = fmt.Fprintln(rt.Stdout, "dry run: built, nothing published by design")
		return nil
	case "false":
		if c.Publish != "success" {
			return fail("nothing was published and nothing failed: " + summary)
		}
		_, _ = fmt.Fprintln(rt.Stdout, "published")
		return nil
	default:
		return fail(fmt.Sprintf("unknown dry-run value %q", c.DryRun))
	}
}
