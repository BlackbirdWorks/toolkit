package release

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/ghapi"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

var ghVersionRe = regexp.MustCompile(`gh version ([0-9]+)\.([0-9]+)(?:\.([0-9]+))?`)

// VerifyFilesCmd downloads a draft release's assets by numeric ID and verifies checksums,
// cosign signature, expected file patterns, and GitHub build provenance attestations.
type VerifyFilesCmd struct {
	Repo         string   `env:"REPO,GITHUB_REPOSITORY" help:"Repository in owner/name format." name:"repo" required:""`
	ReleaseID    int64    `env:"RELEASE_ID" help:"Numeric GitHub Release ID (never looked up by tag)." name:"release-id" required:""`
	Identity     string   `env:"IDENTITY" help:"Expected OIDC certificate identity." name:"identity" required:""`
	Issuer       string   `env:"ISSUER" help:"Expected OIDC certificate issuer." name:"issuer" required:""`
	SourceRef    string   `default:"refs/heads/main" help:"Expected provenance source ref." name:"source-ref"`
	SourceDigest string   `env:"COMMIT" help:"Expected provenance source commit digest." name:"source-digest" required:""`
	Expect       []string `help:"Glob pattern that at least one listed file must match (repeatable)." name:"expect"`
	OutDir       string   `help:"Optional directory to retain downloaded assets." name:"out-dir"`
	MinGHVersion string   `help:"Require installed gh CLI to be at least this semver version." name:"min-gh-version"`
	Cosign       string   `default:"cosign" env:"TOOLKIT_COSIGN" help:"Path to cosign binary." name:"cosign"`
	GH           string   `default:"gh" env:"TOOLKIT_GH" help:"Path to gh binary." name:"gh"`
	Token        string   `env:"GH_TOKEN,GITHUB_TOKEN" help:"GitHub API token." name:"token"`
	APIURL       string   `env:"GITHUB_API_URL" help:"Override GitHub API base URL." name:"api-url"`
}

// Run downloads release assets by ID and verifies checksums, signatures, and attestations.
func (c *VerifyFilesCmd) Run(rt *runtime.Runtime) error {
	if c.ReleaseID <= 0 {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("--release-id must be a positive integer")}
	}
	if c.MinGHVersion != "" {
		if err := checkMinGHVersion(rt, c.GH, c.MinGHVersion); err != nil {
			return err
		}
	}
	owner, repo, err := ghapi.SplitRepo(c.Repo)
	if err != nil {
		return err
	}
	client, err := ghapi.NewClient(c.APIURL, c.Token, rt.LookupEnv)
	if err != nil {
		return err
	}

	rel, _, err := client.Repositories.GetRelease(rt.Ctx, owner, repo, c.ReleaseID)
	if err != nil {
		return fmt.Errorf("fetch release %d: %w", c.ReleaseID, err)
	}
	dir := c.OutDir
	if dir == "" {
		tmp, tErr := os.MkdirTemp("", "toolkit-verify-files-*")
		if tErr != nil {
			return tErr
		}
		defer os.RemoveAll(tmp)
		dir = tmp
	} else if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	for _, asset := range rel.Assets {
		name := filepath.Base(asset.GetName())
		rc, redirectURL, dErr := client.Repositories.DownloadReleaseAsset(rt.Ctx, owner, repo, asset.GetID(), http.DefaultClient)
		if dErr != nil {
			return fmt.Errorf("download asset %s: %w", name, dErr)
		}
		if rc == nil && redirectURL != "" {
			req, rErr := http.NewRequestWithContext(rt.Ctx, http.MethodGet, redirectURL, nil)
			if rErr != nil {
				return rErr
			}
			resp, doErr := http.DefaultClient.Do(req)
			if doErr != nil {
				return doErr
			}
			rc = resp.Body
		}
		if rc == nil {
			return fmt.Errorf("asset %s returned empty body", name)
		}
		dst := filepath.Join(dir, name)
		f, cErr := os.Create(dst)
		if cErr != nil {
			_ = rc.Close()
			return cErr
		}
		_, cpErr := io.Copy(f, rc)
		_ = rc.Close()
		clErr := f.Close()
		if cpErr != nil {
			return cpErr
		}
		if clErr != nil {
			return clErr
		}
	}

	csPath := filepath.Join(dir, "checksums.txt")
	entries, err := verifyChecksumsFile(dir, csPath)
	if err != nil {
		return err
	}
	if len(c.Expect) > 0 {
		if len(entries) < len(c.Expect) {
			return fmt.Errorf("checksums.txt lists %d files, want at least %d", len(entries), len(c.Expect))
		}
		for _, pat := range c.Expect {
			matched := false
			for _, name := range entries {
				if ok, _ := path.Match(pat, name); ok {
					matched = true
					break
				}
			}
			if !matched {
				return fmt.Errorf("checksums.txt is missing expected file matching %q", pat)
			}
		}
	}

	bundlePath := filepath.Join(dir, "checksums.txt.sigstore.json")
	cosignCmd := proc.Command(rt.Ctx, c.Cosign, "verify-blob", csPath,
		"--bundle", bundlePath,
		"--certificate-oidc-issuer", c.Issuer,
		"--certificate-identity", c.Identity,
	)
	if out, err := cosignCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("cosign verify-blob failed for checksums.txt: %w: %s", err, quoteOutput("cosign", out))
	}

	for _, name := range entries {
		filePath := filepath.Join(dir, name)
		ghArgs := []string{
			"attestation", "verify", filePath,
			"--repo", c.Repo,
			"--cert-identity", c.Identity,
			"--cert-oidc-issuer", c.Issuer,
			"--source-ref", c.SourceRef,
			"--source-digest", c.SourceDigest,
		}
		if out, err := proc.Command(rt.Ctx, c.GH, ghArgs...).CombinedOutput(); err != nil {
			return fmt.Errorf("no valid provenance attestation for %s: %w: %s", name, err, quoteOutput("gh", out))
		}
	}

	_, _ = fmt.Fprintf(rt.Stdout, "verified %d release file(s) from release %d\n", len(entries), c.ReleaseID)
	return nil
}

func verifyChecksumsFile(dir, csPath string) ([]string, error) {
	f, err := os.Open(csPath)
	if err != nil {
		return nil, fmt.Errorf("open checksums.txt: %w", err)
	}
	defer f.Close()

	var names []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		want := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		fp := filepath.Join(dir, filepath.Base(name))
		hf, oErr := os.Open(fp)
		if oErr != nil {
			return nil, fmt.Errorf("missing checksummed file %s: %w", name, oErr)
		}
		h := sha256.New()
		_, cpErr := io.Copy(h, hf)
		_ = hf.Close()
		if cpErr != nil {
			return nil, cpErr
		}
		got := hex.EncodeToString(h.Sum(nil))
		if got != want {
			return nil, fmt.Errorf("checksum mismatch for %s (want %s, got %s)", name, want, got)
		}
		names = append(names, name)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, errors.New("checksums.txt lists no files")
	}
	return names, nil
}

// VerifyImagesCmd verifies cosign signatures, provenance attestations, and platform manifests
// for every image in a release images JSON array.
type VerifyImagesCmd struct {
	Repo         string   `env:"REPO,GITHUB_REPOSITORY" help:"Repository in owner/name format." name:"repo" required:""`
	Input        string   `help:"Path to images.json (default: stdin)." name:"input"`
	Identity     string   `env:"IDENTITY" help:"Expected OIDC certificate identity." name:"identity" required:""`
	Issuer       string   `env:"ISSUER" help:"Expected OIDC certificate issuer." name:"issuer" required:""`
	SourceRef    string   `default:"refs/heads/main" help:"Expected provenance source ref." name:"source-ref"`
	SourceDigest string   `env:"COMMIT" help:"Expected provenance source commit digest." name:"source-digest" required:""`
	Platforms    []string `default:"linux/amd64,linux/arm64" help:"Required platforms in each image index." name:"platform"`
	MinGHVersion string   `help:"Require installed gh CLI to be at least this semver version." name:"min-gh-version"`
	Cosign       string   `default:"cosign" env:"TOOLKIT_COSIGN" help:"Path to cosign binary." name:"cosign"`
	GH           string   `default:"gh" env:"TOOLKIT_GH" help:"Path to gh binary." name:"gh"`
	Docker       string   `default:"docker" env:"TOOLKIT_DOCKER" help:"Path to docker binary." name:"docker"`
}

// Run verifies all images before returning an error if any failed.
func (c *VerifyImagesCmd) Run(rt *runtime.Runtime) error {
	if c.MinGHVersion != "" {
		if err := checkMinGHVersion(rt, c.GH, c.MinGHVersion); err != nil {
			return err
		}
	}
	raw, err := readInput(rt.Stdin, c.Input)
	if err != nil {
		return err
	}
	var images []ImageRef
	if err := json.Unmarshal(raw, &images); err != nil {
		return fmt.Errorf("parse images JSON: %w", err)
	}
	if len(images) == 0 {
		return errors.New("no published image to verify")
	}

	failed := false
	for _, img := range images {
		ref := img.Name + "@" + img.Digest
		_, _ = fmt.Fprintf(rt.Stdout, "== %s\n", ref)

		if err := runReporting(rt, "cosign", proc.Command(rt.Ctx, c.Cosign, "verify", ref,
			"--certificate-oidc-issuer", c.Issuer,
			"--certificate-identity", c.Identity,
		)); err != nil {
			gha.ErrorAnnotation(rt.Stderr, "", fmt.Sprintf("no valid cosign signature for %s", ref))
			failed = true
		}

		if err := runReporting(rt, "gh", proc.Command(rt.Ctx, c.GH, "attestation", "verify", "oci://"+ref,
			"--repo", c.Repo,
			"--cert-identity", c.Identity,
			"--cert-oidc-issuer", c.Issuer,
			"--source-ref", c.SourceRef,
			"--source-digest", c.SourceDigest,
		)); err != nil {
			gha.ErrorAnnotation(rt.Stderr, "", fmt.Sprintf("no valid provenance attestation for %s", ref))
			failed = true
		}

		var inspOut bytes.Buffer
		inspect := proc.Command(rt.Ctx, c.Docker, "buildx", "imagetools", "inspect", ref, "--raw")
		inspect.Stdout = &inspOut
		if inspErr := runReporting(rt, "docker", inspect); inspErr != nil {
			gha.ErrorAnnotation(rt.Stderr, "", fmt.Sprintf("could not inspect image index %s", ref))
			failed = true
			continue
		}
		if err := verifyIndexPlatforms(inspOut.Bytes(), c.Platforms); err != nil {
			gha.ErrorAnnotation(rt.Stderr, "", fmt.Sprintf("%s: %v", ref, err))
			failed = true
		}
	}

	if failed {
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New("image verification failed"), Printed: true}
	}
	_, _ = fmt.Fprintf(rt.Stdout, "verified %d image(s)\n", len(images))
	return nil
}

// maxToolOutput bounds how much of a failed tool's output is repeated; the end holds the reason.
const maxToolOutput = 4096

// quoteOutput returns the end of a tool's output, safe to write to a workflow log: every line carries the
// tool name, so none starts a "::" command, and the legacy "##[" form, read anywhere in a line, is broken up.
func quoteOutput(tool string, out []byte) string {
	out = bytes.TrimSpace(out)
	if len(out) > maxToolOutput {
		out = out[len(out)-maxToolOutput:]
	}
	text := strings.ReplaceAll(string(out), "##[", "## [")
	lines := strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' })
	for i, line := range lines {
		lines[i] = tool + ": " + line
	}
	return strings.Join(lines, "\n")
}

// runReporting runs cmd and, when it fails, writes the end of its stderr to the log.
func runReporting(rt *runtime.Runtime, tool string, cmd *proc.Cmd) error {
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return nil
	}
	msg := stderr.Bytes()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		msg = []byte(runtime.RedactToolPath(err))
	}
	if quoted := quoteOutput(tool, msg); quoted != "" {
		_, _ = fmt.Fprintln(rt.Stderr, quoted)
	}
	return err
}

func verifyIndexPlatforms(raw []byte, want []string) error {
	var idx struct {
		Manifests []struct {
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(raw, &idx); err != nil {
		return fmt.Errorf("parse image index JSON: %w", err)
	}
	have := make(map[string]bool, len(idx.Manifests))
	for _, m := range idx.Manifests {
		if m.Platform.OS != "" && m.Platform.Architecture != "" {
			have[m.Platform.OS+"/"+m.Platform.Architecture] = true
		}
	}
	var missing []string
	for _, p := range want {
		if !have[p] {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing platform(s): %s", strings.Join(missing, ", "))
	}
	return nil
}

func checkMinGHVersion(rt *runtime.Runtime, ghBin, minVer string) error {
	out, err := proc.Command(rt.Ctx, ghBin, "--version").Output()
	if err != nil {
		return fmt.Errorf("run gh --version: %w", err)
	}
	got, ok := parseVersionTuple(string(out))
	if !ok {
		return fmt.Errorf("could not parse gh version from %q", strings.TrimSpace(string(out)))
	}
	want, ok := parseSimpleTuple(minVer)
	if !ok {
		return fmt.Errorf("invalid --min-gh-version %q", minVer)
	}
	if compareTuples(got, want) < 0 {
		return fmt.Errorf("gh %d.%d.%d is older than %s", got[0], got[1], got[2], minVer)
	}
	return nil
}

func parseVersionTuple(s string) ([3]int, bool) {
	m := ghVersionRe.FindStringSubmatch(s)
	if m == nil {
		return [3]int{}, false
	}
	maj, _ := strconv.Atoi(m[1])
	minV, _ := strconv.Atoi(m[2])
	pat := 0
	if m[3] != "" {
		pat, _ = strconv.Atoi(m[3])
	}
	return [3]int{maj, minV, pat}, true
}

func parseSimpleTuple(s string) ([3]int, bool) {
	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(s), "v"), ".")
	if len(parts) < 2 || len(parts) > 3 {
		return [3]int{}, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	minV, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return [3]int{}, false
	}
	pat := 0
	if len(parts) == 3 {
		var err3 error
		pat, err3 = strconv.Atoi(parts[2])
		if err3 != nil {
			return [3]int{}, false
		}
	}
	return [3]int{maj, minV, pat}, true
}

func compareTuples(a, b [3]int) int {
	for i := range 3 {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}
