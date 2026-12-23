package release

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/google/go-github/v83/github"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/ghapi"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

type packageVersion struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Metadata struct {
		Container struct {
			Tags []string `json:"tags"`
		} `json:"container"`
	} `json:"metadata"`
}

// StagingVersionsCmd prints IDs of GHCR package versions that carry only staging tags.
type StagingVersionsCmd struct {
	Only  string `arg:"" optional:"" help:"Optional exact staging tag to match."`
	Input string `help:"JSON file path (default: stdin)." name:"input"`
}

// Run filters staging package versions.
func (c *StagingVersionsCmd) Run(rt *runtime.Runtime) error {
	raw, err := readInput(rt.Stdin, c.Input)
	if err != nil {
		return err
	}
	var versions []packageVersion
	if err := json.Unmarshal(raw, &versions); err != nil {
		return fmt.Errorf("parse package versions JSON: %w", err)
	}
	for _, id := range FilterStagingVersions(versions, c.Only) {
		_, _ = fmt.Fprintln(rt.Stdout, id)
	}
	return nil
}

// SignatureVersionsCmd prints IDs of GHCR package versions holding only cosign/referrer tags for a digest.
type SignatureVersionsCmd struct {
	Digest string `arg:"" help:"Image digest (sha256:<64hex>)."`
	Input  string `help:"JSON file path (default: stdin)." name:"input"`
}

// Run filters signature/referrer package versions.
func (c *SignatureVersionsCmd) Run(rt *runtime.Runtime) error {
	raw, err := readInput(rt.Stdin, c.Input)
	if err != nil {
		return err
	}
	var versions []packageVersion
	if err := json.Unmarshal(raw, &versions); err != nil {
		return fmt.Errorf("parse package versions JSON: %w", err)
	}
	ids, err := FilterSignatureVersions(versions, c.Digest)
	if err != nil {
		gha.ErrorAnnotation(rt.Stderr, "", err.Error())
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: err, Printed: true}
	}
	for _, id := range ids {
		_, _ = fmt.Fprintln(rt.Stdout, id)
	}
	return nil
}

// CleanupStagingCmd removes a failed release run's staging image and signature versions from GHCR.
type CleanupStagingCmd struct {
	Owner   string `env:"OWNER" help:"GitHub organization owning the container package." name:"owner" required:""`
	Package string `env:"PACKAGE" help:"Container package name." name:"package" required:""`
	Staging string `env:"STAGING" help:"Staging tag to remove." name:"staging" required:""`
	Token   string `env:"GH_TOKEN,GITHUB_TOKEN" help:"GitHub API token." name:"token"`
	APIURL  string `env:"GITHUB_API_URL" help:"Override GitHub API base URL." name:"api-url"`
}

// Run deletes the staging image and its signature/referrer versions from GHCR via go-github.
func (c *CleanupStagingCmd) Run(rt *runtime.Runtime) error {
	client, err := ghapi.NewClient(c.APIURL, c.Token, rt.LookupEnv)
	if err != nil {
		return err
	}

	versions, byID, err := listOrgContainerVersions(rt, client, c.Owner, c.Package)
	if err != nil {
		if ghapi.IsNotFound(err) {
			if _, _, orgErr := client.Organizations.Get(rt.Ctx, c.Owner); orgErr != nil {
				msg := fmt.Sprintf("package %s answered 404 and organisation %s cannot be read: %v", c.Package, c.Owner, orgErr)
				gha.ErrorAnnotation(rt.Stdout, "", msg)
				return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
			}
			gha.WarningAnnotation(rt.Stdout, fmt.Sprintf("package %s does not exist under %s; nothing to remove", c.Package, c.Owner))
			return nil
		}
		msg := fmt.Sprintf("cannot list versions of package %s: %v", c.Package, err)
		gha.ErrorAnnotation(rt.Stdout, "", msg)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
	}

	ids := FilterStagingVersions(versions, c.Staging)
	if len(ids) == 0 {
		_, _ = fmt.Fprintf(rt.Stdout, "no package version is tagged %s; nothing to remove\n", c.Staging)
		return nil
	}

	for _, id := range ids {
		digest := byID[id].Name
		sigs, sigErr := FilterSignatureVersions(versions, digest)
		if sigErr == nil {
			for _, sid := range sigs {
				_, _ = fmt.Fprintf(rt.Stdout, "deleting signature/referrer version %d of %s\n", sid, digest)
				_, delErr := client.Organizations.PackageDeleteVersion(rt.Ctx, c.Owner, "container", c.Package, sid)
				if delErr == nil {
					continue
				}
				if ghapi.IsNotFound(delErr) {
					_, _ = fmt.Fprintf(rt.Stdout, "version %d is already gone\n", sid)
					continue
				}
				msg := fmt.Sprintf("cannot delete signature version %d: %v", sid, delErr)
				gha.ErrorAnnotation(rt.Stdout, "", msg)
				return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
			}
		}

		_, _ = fmt.Fprintf(rt.Stdout, "deleting package version %d (%s)\n", id, c.Staging)
		_, delErr := client.Organizations.PackageDeleteVersion(rt.Ctx, c.Owner, "container", c.Package, id)
		if delErr == nil {
			_, _ = fmt.Fprintf(rt.Stdout, "deleted package version %d\n", id)
			continue
		}
		if ghapi.IsNotFound(delErr) {
			_, _ = fmt.Fprintf(rt.Stdout, "package version %d is already gone\n", id)
			continue
		}
		if !strings.Contains(strings.ToLower(delErr.Error()), "last tagged version") {
			msg := fmt.Sprintf("cannot delete package version %d: %v", id, delErr)
			gha.ErrorAnnotation(rt.Stdout, "", msg)
			return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
		}

		foreign := countForeignTags(versions, c.Staging, digest)
		if foreign != 0 {
			msg := fmt.Sprintf(
				"the staging image is the last tagged version but the package carries %d other tag(s): nothing deleted; remove %s by hand",
				foreign, c.Staging,
			)
			gha.ErrorAnnotation(rt.Stdout, "", msg)
			return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
		}
		_, _ = fmt.Fprintln(rt.Stdout, "the package holds nothing but the staging image of this run: deleting the package")
		_, pkgDelErr := client.Organizations.DeletePackage(rt.Ctx, c.Owner, "container", c.Package)
		if pkgDelErr == nil {
			_, _ = fmt.Fprintf(rt.Stdout, "deleted package %s\n", c.Package)
			return nil
		}
		if ghapi.IsNotFound(pkgDelErr) {
			_, _ = fmt.Fprintf(rt.Stdout, "package %s is already gone\n", c.Package)
			return nil
		}
		msg := fmt.Sprintf("cannot delete package %s: %v", c.Package, pkgDelErr)
		gha.ErrorAnnotation(rt.Stdout, "", msg)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
	}
	return nil
}

func listOrgContainerVersions(
	rt *runtime.Runtime,
	client *github.Client,
	owner, pkg string,
) ([]packageVersion, map[int64]packageVersion, error) {
	opts := &github.PackageListOptions{
		ListOptions: github.ListOptions{PerPage: 100},
	}
	var versions []packageVersion
	byID := make(map[int64]packageVersion)
	for {
		page, resp, err := client.Organizations.PackageGetAllVersions(rt.Ctx, owner, "container", pkg, opts)
		if err != nil {
			return nil, nil, err
		}
		for _, pv := range page {
			v := packageVersion{
				ID:   pv.GetID(),
				Name: pv.GetName(),
			}
			if len(pv.Metadata) > 0 {
				var meta github.PackageMetadata
				if err := json.Unmarshal(pv.Metadata, &meta); err == nil && meta.Container != nil {
					v.Metadata.Container.Tags = meta.Container.Tags
				}
			}
			versions = append(versions, v)
			byID[v.ID] = v
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return versions, byID, nil
}

// FilterStagingVersions selects versions whose tags are non-empty and all start with "staging-"
// (and equal only when only != "").
func FilterStagingVersions(versions []packageVersion, only string) []int64 {
	var ids []int64
	for _, v := range versions {
		tags := v.Metadata.Container.Tags
		if len(tags) == 0 {
			continue
		}
		ok := true
		for _, t := range tags {
			if !strings.HasPrefix(t, "staging-") {
				ok = false
				break
			}
			if only != "" && t != only {
				ok = false
				break
			}
		}
		if ok {
			ids = append(ids, v.ID)
		}
	}
	return ids
}

// FilterSignatureVersions selects versions whose tags are non-empty and strictly limited to
// sha256-<hex>, .sig, .att, and .sbom for digest.
func FilterSignatureVersions(versions []packageVersion, digest string) ([]int64, error) {
	if !shaDigestRe.MatchString(digest) {
		return nil, fmt.Errorf("not a sha256 digest: %s", digest)
	}
	baseTag := "sha256-" + strings.TrimPrefix(digest, "sha256:")
	allowed := map[string]bool{
		baseTag:           true,
		baseTag + ".sig":  true,
		baseTag + ".att":  true,
		baseTag + ".sbom": true,
	}
	var ids []int64
	for _, v := range versions {
		tags := v.Metadata.Container.Tags
		if len(tags) == 0 {
			continue
		}
		ok := true
		for _, t := range tags {
			if !allowed[t] {
				ok = false
				break
			}
		}
		if ok {
			ids = append(ids, v.ID)
		}
	}
	return ids, nil
}

func countForeignTags(versions []packageVersion, staging, digest string) int {
	hex := strings.TrimPrefix(digest, "sha256:")
	baseTag := "sha256-" + hex
	allowed := map[string]bool{
		staging:           true,
		baseTag:           true,
		baseTag + ".sig":  true,
		baseTag + ".att":  true,
		baseTag + ".sbom": true,
	}
	foreign := 0
	for _, v := range versions {
		for _, t := range v.Metadata.Container.Tags {
			if !allowed[t] {
				foreign++
			}
		}
	}
	return foreign
}

func readInput(stdin io.Reader, path string) ([]byte, error) {
	if path == "" || path == "-" {
		return io.ReadAll(stdin)
	}
	return os.ReadFile(path)
}
