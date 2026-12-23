package release

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// ImagesCmd extracts deduplicated container image references and sha256 digests from GoReleaser artifacts.json.
type ImagesCmd struct {
	Artifacts string `arg:"" help:"Path to GoReleaser artifacts.json."`
}

// ImageRef represents a container image name (without tag) and manifest digest.
type ImageRef struct {
	Digest string `json:"digest"`
	Name   string `json:"name"`
}

// Run parses artifacts.json and prints compact JSON.
func (c *ImagesCmd) Run(rt *runtime.Runtime) error {
	raw, err := os.ReadFile(c.Artifacts)
	if err != nil {
		return fmt.Errorf("read %s: %w", c.Artifacts, err)
	}
	images, err := ExtractImages(raw)
	if err != nil {
		gha.ErrorAnnotation(rt.Stderr, c.Artifacts, err.Error())
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: err, Printed: true}
	}
	encoded, err := json.Marshal(images)
	if err != nil {
		return err
	}
	jsonStr := string(encoded)
	_, _ = fmt.Fprintln(rt.Stdout, jsonStr)
	return gha.WriteOutput(rt.OutputPath(), "images", jsonStr)
}

// ExtractImages extracts distinct Docker Image artifacts and verifies each has a sha256 digest.
func ExtractImages(raw []byte) ([]ImageRef, error) {
	var artifacts []struct {
		Type  string `json:"type"`
		Name  string `json:"name"`
		Extra struct {
			Digest string `json:"Digest"`
		} `json:"extra"`
	}
	if err := json.Unmarshal(raw, &artifacts); err != nil {
		return nil, fmt.Errorf("parse artifacts.json: %w", err)
	}
	seen := make(map[ImageRef]struct{})
	for _, a := range artifacts {
		if a.Type != "Docker Image" {
			continue
		}
		name := stripImageTag(a.Name)
		digest := a.Extra.Digest
		if !shaDigestRe.MatchString(digest) {
			return nil, fmt.Errorf("image %q has no valid sha256 digest (got %q)", a.Name, digest)
		}
		seen[ImageRef{Name: name, Digest: digest}] = struct{}{}
	}
	if len(seen) == 0 {
		return nil, errors.New("no container image in the artifacts")
	}
	out := make([]ImageRef, 0, len(seen))
	for ref := range seen {
		out = append(out, ref)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Digest != out[j].Digest {
			return out[i].Digest < out[j].Digest
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func stripImageTag(name string) string {
	lastColon := strings.LastIndexByte(name, ':')
	lastSlash := strings.LastIndexByte(name, '/')
	if lastColon > lastSlash {
		return name[:lastColon]
	}
	return name
}

// ImageTagsCmd computes non-backwards Docker image tags for a release version.
type ImageTagsCmd struct {
	Tag          string `arg:"" help:"Release tag (vX.Y.Z or vX.Y.Z-pre)."`
	RequiredTag  string `help:"Tag that must be present in the existing tag listing." name:"required-tag"`
	ExistingFile string `help:"File containing existing registry tags (default: stdin)." name:"existing-file"`
}

// Run computes and prints image tags one per line.
func (c *ImageTagsCmd) Run(rt *runtime.Runtime) error {
	var r io.Reader = rt.Stdin
	if c.ExistingFile != "" {
		f, err := os.Open(c.ExistingFile)
		if err != nil {
			return err
		}
		defer f.Close()
		r = f
	}
	existing, err := readLines(r)
	if err != nil {
		return err
	}
	tags, err := ComputeImageTags(c.Tag, c.RequiredTag, existing)
	if err != nil {
		gha.ErrorAnnotation(rt.Stderr, "", err.Error())
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: err, Printed: true}
	}
	for _, t := range tags {
		_, _ = fmt.Fprintln(rt.Stdout, t)
	}
	return nil
}

// ComputeImageTags returns the exact tags safe to move for tag without moving any tag backwards.
func ComputeImageTags(tag, required string, existing []string) ([]string, error) {
	sv, ok := ParseRelease(tag)
	if !ok {
		return nil, fmt.Errorf("%s is not a release version", tag)
	}
	if required != "" {
		found := false
		for _, e := range existing {
			if e == required {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("the registry listing does not contain %s: refusing to decide the tags", required)
		}
	}
	if sv.HasPre {
		return []string{tag}, nil
	}

	allStable := []Semver{sv}
	for _, e := range existing {
		if esv, ok := ParseStable(e); ok {
			allStable = append(allStable, esv)
		}
	}

	var highestMinor, highestMajor, highestAll Semver
	hasMinor, hasMajor, hasAll := false, false, false
	for _, cand := range allStable {
		if !hasAll || Compare(cand, highestAll) > 0 {
			highestAll = cand
			hasAll = true
		}
		if cand.Major == sv.Major {
			if !hasMajor || Compare(cand, highestMajor) > 0 {
				highestMajor = cand
				hasMajor = true
			}
			if cand.Minor == sv.Minor {
				if !hasMinor || Compare(cand, highestMinor) > 0 {
					highestMinor = cand
					hasMinor = true
				}
			}
		}
	}

	out := []string{tag}
	if hasMinor && Compare(highestMinor, sv) == 0 {
		out = append(out, fmt.Sprintf("v%d.%d", sv.Major, sv.Minor))
	}
	if hasMajor && Compare(highestMajor, sv) == 0 {
		out = append(out, fmt.Sprintf("v%d", sv.Major))
	}
	if hasAll && Compare(highestAll, sv) == 0 {
		out = append(out, "latest")
	}
	return out, nil
}

// CheckVersionCmd compares a binary's --version output with the expected release version.
type CheckVersionCmd struct {
	Expected string `help:"Expected version string (without leading v)." name:"expected" required:""`
	Actual   string `help:"Actual printed version output." name:"actual" required:""`
	Prefix   string `help:"Optional binary name prefix (e.g. semaffore)." name:"prefix"`
	Label    string `default:"the binary" help:"Label for error messages." name:"label"`
}

// Run verifies actual matches the expected version output.
func (c *CheckVersionCmd) Run(rt *runtime.Runtime) error {
	want := c.Expected
	if c.Prefix != "" {
		want = c.Prefix + " " + c.Expected
	}
	got := strings.TrimSpace(c.Actual)
	if got != want {
		msg := fmt.Sprintf("%s reports %q, want %q", c.Label, got, want)
		gha.ErrorAnnotation(rt.Stderr, "", msg)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
	}
	_, _ = fmt.Fprintf(rt.Stdout, "%s (%s)\n", got, c.Label)
	return nil
}

// SnapshotImageCmd selects the unique staging snapshot image for an architecture.
type SnapshotImageCmd struct {
	Repo   string `help:"Container image repository prefix (e.g. ghcr.io/blackbirdworks/semaffore)." name:"repo" required:""`
	Arch   string `help:"Target architecture (e.g. amd64 or arm64)." name:"arch" required:""`
	Prefix string `default:"staging-" help:"Tag prefix before architecture suffix." name:"prefix"`
	Input  string `help:"File containing repo:tag lines (default: stdin)." name:"input"`
}

// Run finds and prints the single matching snapshot image reference.
func (c *SnapshotImageCmd) Run(rt *runtime.Runtime) error {
	var r io.Reader = rt.Stdin
	if c.Input != "" {
		f, err := os.Open(c.Input)
		if err != nil {
			return err
		}
		defer f.Close()
		r = f
	}
	lines, err := readLines(r)
	if err != nil {
		return err
	}
	img, err := SelectSnapshotImage(c.Repo, c.Prefix, c.Arch, lines)
	if err != nil {
		gha.ErrorAnnotation(rt.Stderr, "", err.Error())
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: err, Printed: true}
	}
	_, _ = fmt.Fprintln(rt.Stdout, img)
	return nil
}

// SelectSnapshotImage returns the single image matching ^<repo>:<prefix>.+-<arch>$.
func SelectSnapshotImage(repo, prefix, arch string, lines []string) (string, error) {
	pat := fmt.Sprintf("^%s:%s.+-+%s$", regexp.QuoteMeta(repo), regexp.QuoteMeta(prefix), regexp.QuoteMeta(arch))
	re, err := regexp.Compile(pat)
	if err != nil {
		return "", err
	}
	var matches []string
	for _, line := range lines {
		if re.MatchString(line) {
			matches = append(matches, line)
		}
	}
	if len(matches) != 1 {
		return "", fmt.Errorf("expected exactly one %s image for %s, found %d", prefix, arch, len(matches))
	}
	return matches[0], nil
}

func readLines(r io.Reader) ([]string, error) {
	var lines []string
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines, sc.Err()
}
