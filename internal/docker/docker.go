// Package docker implements parallel image pulls and multi-platform image/archive verification.
package docker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

var shaDigestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Cmd groups Docker CI subcommands.
type Cmd struct {
	Pull           PullCmd           `cmd:"" help:"Pull container images in parallel with retries."`
	PlatformDigest PlatformDigestCmd `cmd:"" help:"Resolve the manifest digest for one platform of a multi-arch image index." name:"platform-digest"`
	VerifyImage    VerifyImageCmd    `cmd:"" help:"Verify a published image index lists expected platforms and prints expected --version." name:"verify-image"`
	VerifyArchives VerifyArchivesCmd `cmd:"" help:"Verify Linux release archives run inside their platform container and print expected --version." name:"verify-archives"`
}

// PullCmd pulls container images concurrently with retries.
type PullCmd struct {
	Images      []string      `arg:"" optional:"" help:"Container images to pull."`
	ExtractFrom string        `help:"Extract an image name from file:regex (capture group 1)." name:"extract-from"`
	Attempts    int           `default:"3" help:"Pull attempts per image." name:"attempts"`
	Pause       time.Duration `default:"5s" help:"Linear retry pause base." name:"pause"`
	Concurrency int           `default:"4" help:"Maximum concurrent pulls." name:"concurrency"`
	FailOnError bool          `help:"Fail instead of warning when an image cannot be pulled." name:"fail-on-error"`
	Docker      string        `default:"docker" env:"TOOLKIT_DOCKER" help:"Docker CLI binary." name:"docker"`
}

// Run executes parallel image pulls.
func (c *PullCmd) Run(rt *runtime.Runtime) error {
	images := append([]string(nil), c.Images...)
	if c.ExtractFrom != "" {
		extracted, err := extractImageFromFile(c.ExtractFrom)
		if err != nil {
			gha.ErrorAnnotation(rt.Stderr, "", err.Error())
			return &runtime.ExitError{Code: runtime.ExitFailure, Err: err, Printed: true}
		}
		images = append(images, extracted)
	}
	if len(images) == 0 {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("no images specified")}
	}

	conc := c.Concurrency
	if conc < 1 {
		conc = 1
	}
	sem := make(chan struct{}, conc)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failed []string

	for _, img := range images {
		wg.Add(1)
		go func(image string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			ok := false
			for attempt := 1; attempt <= max(1, c.Attempts); attempt++ {
				cmd := proc.Command(rt.Ctx, c.Docker, "pull", "-q", image)
				if err := cmd.Run(); err == nil {
					ok = true
					break
				}
				if attempt < c.Attempts && c.Pause > 0 {
					select {
					case <-time.After(c.Pause * time.Duration(attempt)):
					case <-rt.Ctx.Done():
						return
					}
				}
			}
			if !ok {
				mu.Lock()
				failed = append(failed, image)
				mu.Unlock()
			}
		}(img)
	}
	wg.Wait()

	sort.Strings(failed)
	if len(failed) > 0 {
		msg := fmt.Sprintf("pre-pull failed for image(s): %s", strings.Join(failed, ", "))
		if c.FailOnError {
			gha.ErrorAnnotation(rt.Stderr, "", msg)
			return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
		}
		gha.WarningAnnotation(rt.Stdout, msg)
	}
	return nil
}

func extractImageFromFile(spec string) (string, error) {
	filePath, pattern, ok := strings.Cut(spec, ":")
	if !ok || filePath == "" || pattern == "" {
		return "", fmt.Errorf("invalid --extract-from %q (want file:regex)", spec)
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return "", err
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", fmt.Errorf("compile extract regex: %w", err)
	}
	m := re.FindSubmatch(data)
	if len(m) < 2 || len(bytes.TrimSpace(m[1])) == 0 {
		return "", fmt.Errorf("regex %q matched no capture group in %s", pattern, filePath)
	}
	return strings.TrimSpace(string(m[1])), nil
}

// PlatformDigestCmd resolves a single platform manifest digest from a multi-arch image index.
type PlatformDigestCmd struct {
	Ref      string `arg:"" help:"Image reference by digest (image@sha256:...)."`
	Platform string `arg:"" help:"Target platform (os/arch)."`
	Docker   string `default:"docker" env:"TOOLKIT_DOCKER" help:"Docker CLI binary." name:"docker"`
}

// Run prints <repo>@<platform-digest>.
func (c *PlatformDigestCmd) Run(rt *runtime.Runtime) error {
	pref, err := ResolvePlatformDigest(rt, c.Docker, c.Ref, c.Platform)
	if err != nil {
		gha.ErrorAnnotation(rt.Stderr, "", runtime.RedactToolPath(err))
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: err, Printed: true}
	}
	_, _ = fmt.Fprintln(rt.Stdout, pref)
	return nil
}

// ResolvePlatformDigest inspects an image index and returns the unique manifest ref for platform.
func ResolvePlatformDigest(rt *runtime.Runtime, dockerBin, ref, platform string) (string, error) {
	if !strings.Contains(ref, "@sha256:") {
		return "", fmt.Errorf("%s is not a reference by digest", ref)
	}
	wantOS, wantArch, ok := strings.Cut(platform, "/")
	if !ok || wantOS == "" || wantArch == "" {
		return "", fmt.Errorf("invalid platform %q (want os/arch)", platform)
	}

	raw, err := inspectIndexRaw(rt, dockerBin, ref)
	if err != nil {
		return "", err
	}

	var index struct {
		Manifests []struct {
			Digest   string `json:"digest"`
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(raw, &index); err != nil {
		return "", fmt.Errorf("the index of %s is not readable: %w", ref, err)
	}

	var matches []string
	for _, m := range index.Manifests {
		if m.Platform.OS == wantOS && m.Platform.Architecture == wantArch {
			matches = append(matches, m.Digest)
		}
	}
	if len(matches) != 1 || !shaDigestRe.MatchString(matches[0]) {
		return "", fmt.Errorf("the index of %s has no single manifest for %s (found: %v)", ref, platform, matches)
	}
	repo := ref[:strings.LastIndexByte(ref, '@')]
	return repo + "@" + matches[0], nil
}

// VerifyImageCmd checks an image index's platform set and runs --version on each platform manifest digest.
type VerifyImageCmd struct {
	Ref       string   `arg:"" help:"Image reference by digest (image@sha256:...)."`
	Version   string   `arg:"" help:"Expected version without leading v."`
	Prefix    string   `default:"semaffore" help:"Expected binary name prefix printed by --version (empty for bare version)." name:"prefix"`
	Platforms []string `default:"linux/amd64,linux/arm64" help:"Exact expected platform list." name:"platforms"`
	Docker    string   `default:"docker" env:"TOOLKIT_DOCKER" help:"Docker CLI binary." name:"docker"`
}

// Run verifies the published image index and each platform container.
func (c *VerifyImageCmd) Run(rt *runtime.Runtime) error {
	raw, err := inspectIndexRaw(rt, c.Docker, c.Ref)
	if err != nil {
		gha.ErrorAnnotation(rt.Stderr, "", runtime.RedactToolPath(err))
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: err, Printed: true}
	}
	var index struct {
		Manifests []struct {
			Digest   string `json:"digest"`
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
				Variant      string `json:"variant"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(raw, &index); err != nil {
		msg := fmt.Sprintf("the index of %s is not readable: %v", c.Ref, err)
		gha.ErrorAnnotation(rt.Stderr, "", msg)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
	}

	var gotPlatforms []string
	for _, m := range index.Manifests {
		if m.Platform.OS == "unknown" && m.Platform.Architecture == "unknown" {
			continue
		}
		p := m.Platform.OS + "/" + m.Platform.Architecture
		if m.Platform.Variant != "" {
			p += "/" + m.Platform.Variant
		}
		gotPlatforms = append(gotPlatforms, p)
	}
	sort.Strings(gotPlatforms)

	wantPlatforms := append([]string(nil), c.Platforms...)
	sort.Strings(wantPlatforms)
	if strings.Join(gotPlatforms, ",") != strings.Join(wantPlatforms, ",") {
		msg := fmt.Sprintf("%s lists '%s', want exactly '%s'", c.Ref, strings.Join(gotPlatforms, " "), strings.Join(wantPlatforms, " "))
		gha.ErrorAnnotation(rt.Stderr, "", msg)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
	}

	wantVer := expectedVersionString(c.Prefix, c.Version)
	for _, plat := range gotPlatforms {
		pref, err := ResolvePlatformDigest(rt, c.Docker, c.Ref, plat)
		if err != nil {
			gha.ErrorAnnotation(rt.Stderr, "", runtime.RedactToolPath(err))
			return &runtime.ExitError{Code: runtime.ExitFailure, Err: err, Printed: true}
		}
		cmd := proc.Command(rt.Ctx, c.Docker, "run", "--rm", "--platform", plat, pref, "--version")
		out, err := cmd.Output()
		if err != nil {
			msg := fmt.Sprintf("the image %s does not run on %s: %s", pref, plat, runtime.RedactToolPath(err))
			gha.ErrorAnnotation(rt.Stderr, "", msg)
			return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
		}
		got := strings.TrimSpace(string(out))
		if got != wantVer {
			msg := fmt.Sprintf("image %s on %s reports %q, want %q", pref, plat, got, wantVer)
			gha.ErrorAnnotation(rt.Stderr, "", msg)
			return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
		}
		_, _ = fmt.Fprintf(rt.Stdout, "%s (image %s on %s)\n", got, pref, plat)
	}
	return nil
}

// VerifyArchivesCmd extracts Linux release tarballs and checks --version inside their platform containers.
type VerifyArchivesCmd struct {
	Dir     string `arg:"" help:"Directory containing *_Linux_x86_64.tar.gz and *_Linux_arm64.tar.gz archives."`
	Ref     string `arg:"" help:"Container image index by digest (image@sha256:...)."`
	Version string `arg:"" help:"Expected version without leading v."`
	Binary  string `default:"semaffore" help:"Binary filename inside each archive." name:"binary"`
	Prefix  string `default:"semaffore" help:"Expected binary name prefix printed by --version." name:"prefix"`
	Docker  string `default:"docker" env:"TOOLKIT_DOCKER" help:"Docker CLI binary." name:"docker"`
}

// Run verifies all expected Linux archives.
func (c *VerifyArchivesCmd) Run(rt *runtime.Runtime) error {
	matches, err := filepath.Glob(filepath.Join(c.Dir, "*.tar.gz"))
	if err != nil {
		return err
	}
	sort.Strings(matches)

	work, err := os.MkdirTemp("", "toolkit-verify-archives-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	seen := make(map[string]bool)
	wantVer := expectedVersionString(c.Prefix, c.Version)

	for _, archive := range matches {
		base := filepath.Base(archive)
		var platform string
		switch {
		case strings.HasSuffix(base, "_Linux_x86_64.tar.gz"):
			platform = "linux/amd64"
		case strings.HasSuffix(base, "_Linux_arm64.tar.gz"):
			platform = "linux/arm64"
		default:
			return failArchive(rt, fmt.Sprintf("unexpected archive %s", base))
		}
		if seen[platform] {
			return failArchive(rt, fmt.Sprintf("two archives for %s", platform))
		}
		seen[platform] = true

		dest := filepath.Join(work, strings.TrimPrefix(platform, "linux/"))
		if err := extractTarGz(archive, dest); err != nil {
			return failArchive(rt, fmt.Sprintf("extract %s: %v", base, err))
		}

		bins, err := findNamedFiles(dest, c.Binary)
		if err != nil {
			return err
		}
		if len(bins) != 1 {
			return failArchive(rt, fmt.Sprintf("%s holds %d files named %s, want 1", base, len(bins), c.Binary))
		}
		_ = os.Chmod(bins[0], 0o755)
		relBin, err := filepath.Rel(dest, bins[0])
		if err != nil {
			return err
		}

		pref, err := ResolvePlatformDigest(rt, c.Docker, c.Ref, platform)
		if err != nil {
			return failArchive(rt, runtime.RedactToolPath(err))
		}
		cmd := proc.Command(
			rt.Ctx,
			c.Docker, "run", "--rm",
			"--platform", platform,
			"--entrypoint", "/archive/"+filepath.ToSlash(relBin),
			"-v", dest+":/archive:ro",
			pref, "--version",
		)
		out, err := cmd.Output()
		if err != nil {
			msg := runtime.RedactToolPath(err)
			return failArchive(rt, fmt.Sprintf("binary of %s does not run on %s: %s", base, platform, msg))
		}
		got := strings.TrimSpace(string(out))
		if got != wantVer {
			return failArchive(rt, fmt.Sprintf("binary of %s on %s reports %q, want %q", base, platform, got, wantVer))
		}
		_, _ = fmt.Fprintf(rt.Stdout, "%s (binary of %s on %s)\n", got, base, platform)
	}

	if !seen["linux/amd64"] || !seen["linux/arm64"] {
		return failArchive(rt, fmt.Sprintf("want archives for linux/amd64 and linux/arm64 (seen: %v)", seen))
	}
	return nil
}

func inspectIndexRaw(rt *runtime.Runtime, dockerBin, ref string) ([]byte, error) {
	cmd := proc.Command(rt.Ctx, dockerBin, "buildx", "imagetools", "inspect", ref, "--raw")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("cannot read the index of %s: %w", ref, err)
	}
	return out, nil
}

func expectedVersionString(prefix, version string) string {
	if prefix == "" {
		return version
	}
	return prefix + " " + version
}

func failArchive(rt *runtime.Runtime, msg string) error {
	gha.ErrorAnnotation(rt.Stderr, "", msg)
	return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
}

func extractTarGz(archivePath, dest string) error {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	cleanDest := filepath.Clean(dest) + string(filepath.Separator)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		target := filepath.Join(dest, filepath.Clean(hdr.Name))
		if !strings.HasPrefix(filepath.Clean(target)+string(filepath.Separator), cleanDest) && filepath.Clean(target) != filepath.Clean(dest) {
			return fmt.Errorf("archive entry escapes destination: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			outFile, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
			if err != nil {
				return err
			}
			if _, err := io.Copy(outFile, tr); err != nil {
				_ = outFile.Close()
				return err
			}
			if err := outFile.Close(); err != nil {
				return err
			}
		}
	}
}

func findNamedFiles(root, name string) ([]string, error) {
	var found []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if !d.IsDir() && d.Name() == name {
			found = append(found, p)
		}
		return nil
	})
	return found, err
}
