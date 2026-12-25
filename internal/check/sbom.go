package check

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
	Require   []string `help:"Required exact package names (repeatable or comma-separated)." name:"require" required:""`
	Image     string   `help:"Container image reference to inspect for per-platform SPDX SBOMs." name:"image"`
	Platforms []string `help:"Platforms to verify when --image is set (e.g. linux/amd64)." name:"platform"`
	Docker    string   `default:"docker" env:"TOOLKIT_DOCKER" help:"Docker CLI binary." name:"docker"`
}

// Run validates all specified SBOM files and/or image platform SBOMs.
func (c *SBOMCmd) Run(rt *runtime.Runtime) error {
	if len(c.Files) == 0 && c.Image == "" {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("specify at least one SPDX file or --image")}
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
	if len(req) == 0 {
		return &runtime.ExitError{
			Code: runtime.ExitUsage,
			Err:  errors.New("--require must list at least one package name"),
		}
	}

	failed := false
	for _, f := range c.Files {
		data, err := os.ReadFile(f)
		if err != nil {
			gha.ErrorAnnotation(rt.Stderr, f, "is not a readable SPDX document")
			failed = true
			continue
		}
		if err := VerifySPDX(rt, f, data, req); err != nil {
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
					if err := VerifySPDX(rt, label, entry.SPDX, req); err != nil {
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
	var doc struct {
		Packages []struct {
			Name string `json:"name"`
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
	_, _ = fmt.Fprintf(rt.Stdout, "%s: %d packages, with %s\n", label, len(doc.Packages), strings.Join(required, " "))
	return nil
}
