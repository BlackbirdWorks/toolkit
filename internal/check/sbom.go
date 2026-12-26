package check

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// SBOMCmd verifies that SPDX JSON documents (from files or container image attestations)
// contain all required exact package names.
type SBOMCmd struct {
	Files     []string `arg:"" optional:"" help:"SPDX JSON files to inspect."`
	Require   []string `help:"Required exact package names (repeatable or comma-separated)." name:"require"`
	Exact     string   `help:"File of the crates the binary links (cargo tree -e normal,no-proc-macro --prefix none); each SPDX file must list exactly these, names and versions." name:"exact"`
	ExactImg  []string `help:"With --image: PLATFORM=FILE, as --exact for that platform (repeatable)." name:"exact-image"`
	Image     string   `help:"Container image reference to inspect for per-platform SPDX SBOMs." name:"image"`
	Platforms []string `help:"Platforms to verify when --image is set (e.g. linux/amd64)." name:"platform"`
	Docker    string   `default:"docker" env:"TOOLKIT_DOCKER" help:"Docker CLI binary." name:"docker"`
}

// Run validates all specified SBOM files and/or image platform SBOMs.
func (c *SBOMCmd) Run(rt *runtime.Runtime) error {
	if len(c.Files) == 0 && c.Image == "" {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("specify at least one SPDX file or --image")}
	}
	if c.Exact != "" && len(c.Files) == 0 {
		return &runtime.ExitError{
			Code: runtime.ExitUsage,
			Err:  errors.New("--exact needs SPDX files: use --exact-image with --image"),
		}
	}
	var req []string
	seen := make(map[string]bool)
	for _, raw := range c.Require {
		for _, part := range strings.Split(raw, ",") {
			name := strings.TrimSpace(part)
			if name != "" && !seen[name] {
				seen[name] = true
				req = append(req, name)
			}
		}
	}
	if len(req) == 0 && c.Exact == "" && len(c.ExactImg) == 0 {
		return &runtime.ExitError{
			Code: runtime.ExitUsage,
			Err:  errors.New("--require must list at least one package name, or give --exact or --exact-image"),
		}
	}
	exact, err := c.loadExact()
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: err}
	}

	failed := false
	for _, f := range c.Files {
		data, err := os.ReadFile(f)
		if err != nil {
			gha.ErrorAnnotation(rt.Stderr, f, "is not a readable SPDX document")
			failed = true
			continue
		}
		if err := verifySPDX(rt, f, data, req, exact.files); err != nil {
			failed = true
		}
	}

	if c.Image != "" {
		platforms := c.Platforms
		if len(platforms) == 0 {
			platforms = []string{"linux/amd64", "linux/arm64"}
		}
		dockerBin := c.Docker
		if dockerBin == "" {
			dockerBin = "docker"
		}
		out, err := proc.Command(
			rt.Ctx, dockerBin, "buildx", "imagetools", "inspect", c.Image, "--format", "{{ json .SBOM }}",
		).Output()
		if err != nil {
			gha.ErrorAnnotation(
				rt.Stderr,
				"",
				fmt.Sprintf("could not inspect SBOM for %s: %s", c.Image, runtime.RedactToolPath(err)),
			)
			failed = true
		} else {
			var sboms map[string]struct {
				SPDX json.RawMessage `json:"SPDX"`
			}
			if jErr := json.Unmarshal(out, &sboms); jErr != nil {
				gha.ErrorAnnotation(rt.Stderr, "", fmt.Sprintf("%s returned invalid SBOM JSON: %v", c.Image, jErr))
				failed = true
			} else {
				for _, plat := range platforms {
					entry, ok := sboms[plat]
					if !ok || len(entry.SPDX) == 0 || string(entry.SPDX) == "null" {
						gha.ErrorAnnotation(rt.Stderr, "", fmt.Sprintf("%s has no SBOM for %s", c.Image, plat))
						failed = true
						continue
					}
					label := fmt.Sprintf("%s (%s)", c.Image, plat)
					if err := verifySPDX(rt, label, entry.SPDX, req, exact.image[plat]); err != nil {
						failed = true
					}
				}
			}
		}
	}

	if failed {
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New("SBOM verification failed"), Printed: true}
	}
	return nil
}

// VerifySPDX parses SPDX JSON data and checks that every package in required appears by exact name.
func VerifySPDX(rt *runtime.Runtime, label string, data []byte, required []string) error {
	return verifySPDX(rt, label, data, required, nil)
}

type crateSet map[string]bool

type exactSets struct {
	files crateSet
	image map[string]crateSet
}

func (c *SBOMCmd) loadExact() (exactSets, error) {
	var out exactSets
	if c.Exact != "" {
		set, err := readCrateList(c.Exact)
		if err != nil {
			return out, err
		}
		out.files = set
	}
	if len(c.ExactImg) == 0 {
		return out, nil
	}
	if c.Image == "" {
		return out, errors.New("--exact-image needs --image")
	}
	platforms := c.Platforms
	if len(platforms) == 0 {
		platforms = []string{"linux/amd64", "linux/arm64"}
	}
	out.image = make(map[string]crateSet)
	for _, spec := range c.ExactImg {
		plat, path, ok := strings.Cut(spec, "=")
		if !ok || plat == "" || path == "" {
			return out, fmt.Errorf("--exact-image %q must be PLATFORM=FILE", spec)
		}
		if !slices.Contains(platforms, plat) {
			return out, fmt.Errorf("--exact-image names %s, which is not one of the checked platforms", plat)
		}
		set, err := readCrateList(path)
		if err != nil {
			return out, err
		}
		out.image[plat] = set
	}
	return out, nil
}

// readCrateList reads `cargo tree --prefix none` lines: a name, then v<version>, then anything else.
func readCrateList(path string) (crateSet, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read crate list %s: %w", path, err)
	}
	set := make(crateSet)
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		set[f[0]+" "+strings.TrimPrefix(f[1], "v")] = true
	}
	if len(set) == 0 {
		return nil, fmt.Errorf("crate list %s names no crates", path)
	}
	return set, nil
}

func verifySPDX(rt *runtime.Runtime, label string, data []byte, required []string, exact crateSet) error {
	var doc struct {
		Packages []struct {
			Name    string `json:"name"`
			Version string `json:"versionInfo"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(data, &doc); err != nil || doc.Packages == nil {
		gha.ErrorAnnotation(rt.Stderr, label, "is not a readable SPDX document")
		return fmt.Errorf("%s is not a readable SPDX document", label)
	}
	present := make(map[string]bool, len(doc.Packages))
	for _, pkg := range doc.Packages {
		present[pkg.Name] = true
	}
	if len(required) > 0 {
		var missing []string
		for _, want := range required {
			if !present[want] {
				missing = append(missing, want)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			msg := fmt.Sprintf("does not list the required packages (missing: %s)", strings.Join(missing, " "))
			gha.ErrorAnnotation(rt.Stderr, label, msg)
			return fmt.Errorf("%s %s", label, msg)
		}
		_, _ = fmt.Fprintf(
			rt.Stdout, "%s: %d packages, with %s\n", label, len(doc.Packages), strings.Join(required, " "))
	}
	if exact == nil {
		return nil
	}
	listed := make(crateSet, len(doc.Packages))
	for _, pkg := range doc.Packages {
		listed[strings.TrimSpace(pkg.Name+" "+pkg.Version)] = true
	}
	extra, absent := diffSets(listed, exact)
	if len(extra) > 0 || len(absent) > 0 {
		var parts []string
		if len(extra) > 0 {
			parts = append(parts, "only in the SBOM: "+strings.Join(extra, ", "))
		}
		if len(absent) > 0 {
			parts = append(parts, "only in the list: "+strings.Join(absent, ", "))
		}
		msg := "does not list exactly the given crates (" + strings.Join(parts, "; ") + ")"
		gha.ErrorAnnotation(rt.Stderr, label, msg)
		return fmt.Errorf("%s %s", label, msg)
	}
	_, _ = fmt.Fprintf(rt.Stdout, "%s: %d packages, exactly the listed crates\n", label, len(listed))
	return nil
}

// diffSets returns the sorted members only in a, and only in b.
func diffSets(a, b crateSet) (onlyA, onlyB []string) {
	for k := range a {
		if !b[k] {
			onlyA = append(onlyA, k)
		}
	}
	for k := range b {
		if !a[k] {
			onlyB = append(onlyB, k)
		}
	}
	sort.Strings(onlyA)
	sort.Strings(onlyB)
	return onlyA, onlyB
}
