// Package tool installs pinned, SHA-256-verified release binaries from a YAML manifest.
package tool

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sort"
	"strings"
	"time"

	"github.com/ulikunitz/xz"
	"go.yaml.in/yaml/v3"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// Cmd groups tool management subcommands.
type Cmd struct {
	Install InstallCmd `cmd:"" help:"Download, verify SHA-256, and install pinned release binaries from a manifest."`
}

// InstallCmd installs one or more named tools or groups from a manifest YAML file.
type InstallCmd struct {
	Names    []string `arg:"" optional:"" help:"Tool names to install."`
	Manifest string   `help:"Path to YAML tool manifest." name:"manifest" required:""`
	Groups   []string `help:"Install all tools in the named manifest group(s)." name:"group"`
	Dest     string   `help:"Destination directory (defaults to a per-job directory added to GITHUB_PATH)." name:"dest"`
	TreeDir  string   `help:"Base directory for tree installs (defaults to <dest>/.trees)." name:"tree-dir"`
	Retries  int      `default:"3" help:"Download retry attempts per archive." name:"retries"`
}

// Manifest describes pinned tools and named groups.
type Manifest struct {
	Tools  map[string]Entry    `yaml:"tools"`
	Groups map[string][]string `yaml:"groups"`
}

// Entry describes one pinned downloadable release binary or tree archive.
type Entry struct {
	Version         string `yaml:"version"`
	VersionFile     string `yaml:"version_file"`
	VersionRegex    string `yaml:"version_regex"`
	URL             string `yaml:"url"`
	SHA256          string `yaml:"sha256"`
	ChecksumsURL    string `yaml:"checksums_url"`
	Binary          string `yaml:"binary"`
	Tree            bool   `yaml:"tree"`
	StripComponents int    `yaml:"strip_components"`
}

// Run resolves the manifest, verifies checksums before extraction, and installs requested tools.
func (c *InstallCmd) Run(rt *runtime.Runtime) error {
	manifest, err := LoadManifest(c.Manifest)
	if err != nil {
		return err
	}
	selected, err := resolveNames(manifest, c.Names, c.Groups)
	if err != nil {
		return err
	}
	if len(selected) == 0 {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("specify at least one tool name or --group")}
	}

	dest := c.Dest
	if dest == "" {
		base := gha.Lookup(rt.LookupEnv, "RUNNER_TEMP")
		if base == "" {
			base = os.TempDir()
		}
		dest = filepath.Join(base, "toolkit-tools-bin")
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return fmt.Errorf("create --dest %s: %w", dest, err)
	}
	treeBase := c.TreeDir
	if treeBase == "" {
		treeBase = filepath.Join(dest, ".trees")
	}

	retries := max(1, c.Retries)
	httpClient := &http.Client{Timeout: 2 * time.Minute}
	baseDir := filepath.Dir(c.Manifest)

	for _, name := range selected {
		entry := manifest.Tools[name]
		if err := installOne(rt, httpClient, baseDir, name, entry, dest, treeBase, retries); err != nil {
			return err
		}
	}
	return gha.WritePath(rt.PathFile(), dest)
}

// LoadManifest reads and parses a YAML tool manifest.
func LoadManifest(p string) (Manifest, error) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return Manifest{}, fmt.Errorf("read manifest %s: %w", p, err)
	}
	var m Manifest
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return Manifest{}, fmt.Errorf("parse manifest %s: %w", p, err)
	}
	return m, nil
}

func resolveNames(m Manifest, names, groups []string) ([]string, error) {
	var out []string
	seen := make(map[string]bool)
	add := func(name string) error {
		if _, ok := m.Tools[name]; !ok {
			return fmt.Errorf("unknown tool %q (known tools: %s)", name, strings.Join(sortedKeys(m.Tools), ", "))
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
		return nil
	}
	for _, g := range groups {
		items, ok := m.Groups[g]
		if !ok {
			return nil, fmt.Errorf("unknown group %q (known groups: %s)", g, strings.Join(sortedKeys(m.Groups), ", "))
		}
		for _, n := range items {
			if err := add(n); err != nil {
				return nil, err
			}
		}
	}
	for _, n := range names {
		if err := add(n); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func installOne(
	rt *runtime.Runtime,
	client *http.Client,
	manifestDir, name string,
	entry Entry,
	dest, treeBase string,
	retries int,
) error {
	version, err := resolveVersion(manifestDir, name, entry)
	if err != nil {
		return err
	}
	if entry.URL == "" {
		return fmt.Errorf("tool %s: missing url", name)
	}
	if strings.TrimSpace(entry.SHA256) == "" && strings.TrimSpace(entry.ChecksumsURL) == "" {
		return fmt.Errorf("tool %s: refusing to install without sha256 or checksums_url", name)
	}
	binName := entry.Binary
	if binName == "" {
		binName = name
	}

	urlStr := expandTemplate(entry.URL, version)
	checksumsURL := expandTemplate(entry.ChecksumsURL, version)

	tmpDir, err := os.MkdirTemp("", "toolkit-tool-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	archiveName := path.Base(strings.SplitN(urlStr, "?", 2)[0])
	archivePath := filepath.Join(tmpDir, archiveName)
	if err := downloadWithRetry(rt, client, urlStr, archivePath, retries); err != nil {
		return fmt.Errorf("tool %s: download failed: %w", name, err)
	}

	wantHash := strings.ToLower(strings.TrimSpace(entry.SHA256))
	if wantHash == "" {
		csPath := filepath.Join(tmpDir, "checksums.txt")
		if err := downloadWithRetry(rt, client, checksumsURL, csPath, retries); err != nil {
			return fmt.Errorf("tool %s: download checksums failed: %w", name, err)
		}
		h, hErr := lookupChecksum(csPath, archiveName)
		if hErr != nil {
			return fmt.Errorf("tool %s: %w", name, hErr)
		}
		wantHash = h
	}

	gotHash, err := fileSHA256(archivePath)
	if err != nil {
		return err
	}
	if gotHash != wantHash {
		return fmt.Errorf("tool %s: sha256 mismatch for %s (want %s, got %s)", name, archiveName, wantHash, gotHash)
	}

	destPath := filepath.Join(dest, binName)
	if entry.Tree {
		targetDir := filepath.Join(treeBase, name)
		if err := os.RemoveAll(targetDir); err != nil {
			return err
		}
		if err := os.MkdirAll(targetDir, 0o755); err != nil {
			return err
		}
		if err := extractArchive(archivePath, targetDir, entry.StripComponents); err != nil {
			return fmt.Errorf("tool %s: extract tree: %w", name, err)
		}
		binInTree, err := findFileByName(targetDir, binName)
		if err != nil {
			return fmt.Errorf("tool %s: %w", name, err)
		}
		if err := os.Chmod(binInTree, 0o755); err != nil {
			return err
		}
		_ = os.Remove(destPath)
		if err := os.Symlink(binInTree, destPath); err != nil {
			return fmt.Errorf("tool %s: symlink %s -> %s: %w", name, destPath, binInTree, err)
		}
	} else {
		switch {
		case strings.HasSuffix(archiveName, ".tar.gz"),
			strings.HasSuffix(archiveName, ".tgz"),
			strings.HasSuffix(archiveName, ".tar.xz"),
			strings.HasSuffix(archiveName, ".txz"),
			strings.HasSuffix(archiveName, ".zip"):
			extractDir := filepath.Join(tmpDir, "extract")
			if err := os.MkdirAll(extractDir, 0o755); err != nil {
				return err
			}
			if err := extractArchive(archivePath, extractDir, entry.StripComponents); err != nil {
				return fmt.Errorf("tool %s: extract archive: %w", name, err)
			}
			found, err := findFileByName(extractDir, binName)
			if err != nil {
				return fmt.Errorf("tool %s: %w", name, err)
			}
			if err := installExecutable(found, destPath); err != nil {
				return err
			}
		default:
			if err := installExecutable(archivePath, destPath); err != nil {
				return err
			}
		}
	}

	_, _ = fmt.Fprintf(rt.Stdout, "%s %s: verified, installed to %s\n", name, version, destPath)
	return nil
}

func resolveVersion(manifestDir, name string, entry Entry) (string, error) {
	if strings.TrimSpace(entry.Version) != "" {
		return strings.TrimSpace(entry.Version), nil
	}
	if strings.TrimSpace(entry.VersionFile) == "" {
		return "", fmt.Errorf("tool %s: missing version or version_file", name)
	}
	vf := entry.VersionFile
	if !filepath.IsAbs(vf) {
		vf = filepath.Join(manifestDir, vf)
	}
	data, err := os.ReadFile(vf)
	if err != nil {
		return "", fmt.Errorf("tool %s: read version_file %s: %w", name, vf, err)
	}
	if strings.TrimSpace(entry.VersionRegex) == "" {
		v := strings.TrimSpace(string(data))
		if v == "" {
			return "", fmt.Errorf("tool %s: empty version_file %s", name, vf)
		}
		return v, nil
	}
	re, err := regexp.Compile(entry.VersionRegex)
	if err != nil {
		return "", fmt.Errorf("tool %s: compile version_regex: %w", name, err)
	}
	m := re.FindStringSubmatch(string(data))
	if len(m) < 2 || strings.TrimSpace(m[1]) == "" {
		return "", fmt.Errorf("tool %s: version_regex did not match %s", name, vf)
	}
	return strings.TrimSpace(m[1]), nil
}

func expandTemplate(tmpl, version string) string {
	r := strings.NewReplacer(
		"{version}", version,
		"{version_no_v}", strings.TrimPrefix(version, "v"),
		"{os}", goruntime.GOOS,
		"{arch}", goruntime.GOARCH,
	)
	return r.Replace(tmpl)
}

func downloadWithRetry(rt *runtime.Runtime, client *http.Client, rawURL, dst string, retries int) error {
	var lastErr error
	for attempt := 1; attempt <= retries; attempt++ {
		if err := downloadOnce(rt, client, rawURL, dst); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	return lastErr
}

func downloadOnce(rt *runtime.Runtime, client *http.Client, rawURL, dst string) error {
	req, err := http.NewRequestWithContext(rt.Ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func lookupChecksum(checksumsPath, fileName string) (string, error) {
	f, err := os.Open(checksumsPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		candidate := strings.TrimPrefix(fields[1], "*")
		if candidate == fileName || path.Base(candidate) == fileName {
			return strings.ToLower(fields[0]), nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("checksum for %s not found in checksums file", fileName)
}

func extractArchive(archivePath, destDir string, strip int) error {
	lower := strings.ToLower(archivePath)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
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
		return extractTar(tar.NewReader(gzr), destDir, strip)
	case strings.HasSuffix(lower, ".tar.xz"), strings.HasSuffix(lower, ".txz"):
		f, err := os.Open(archivePath)
		if err != nil {
			return err
		}
		defer f.Close()
		xzr, err := xz.NewReader(f)
		if err != nil {
			return err
		}
		return extractTar(tar.NewReader(xzr), destDir, strip)
	case strings.HasSuffix(lower, ".zip"):
		return extractZip(archivePath, destDir, strip)
	default:
		return fmt.Errorf("unsupported archive format: %s", archivePath)
	}
}

func safeJoin(destDir, name string, strip int) (string, bool, error) {
	clean := path.Clean(strings.ReplaceAll(name, "\\", "/"))
	if strings.HasPrefix(clean, "/") || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false, fmt.Errorf("unsafe archive path %q", name)
	}
	if strip > 0 {
		parts := strings.Split(clean, "/")
		if len(parts) <= strip {
			return "", true, nil
		}
		clean = strings.Join(parts[strip:], "/")
	}
	if clean == "" || clean == "." {
		return "", true, nil
	}
	target := filepath.Join(destDir, filepath.FromSlash(clean))
	rel, err := filepath.Rel(destDir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false, fmt.Errorf("archive path escapes destination: %q", name)
	}
	return target, false, nil
}

func extractTar(tr *tar.Reader, destDir string, strip int) error {
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		target, skip, err := safeJoin(destDir, hdr.Name, strip)
		if err != nil {
			return err
		}
		if skip {
			continue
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
			mode := os.FileMode(hdr.Mode) & 0o777
			if mode == 0 {
				mode = 0o644
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				_ = out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
		case tar.TypeSymlink:
			linkDest := filepath.Join(filepath.Dir(target), hdr.Linkname)
			if filepath.IsAbs(hdr.Linkname) {
				return fmt.Errorf("unsafe absolute symlink in archive: %s -> %s", hdr.Name, hdr.Linkname)
			}
			rel, rErr := filepath.Rel(destDir, linkDest)
			if rErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("symlink escapes destination: %s -> %s", hdr.Name, hdr.Linkname)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		}
	}
}

func extractZip(archivePath, destDir string, strip int) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, zf := range zr.File {
		target, skip, err := safeJoin(destDir, zf.Name, strip)
		if err != nil {
			return err
		}
		if skip {
			continue
		}
		if zf.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
		if err != nil {
			_ = rc.Close()
			return err
		}
		_, cpErr := io.Copy(out, rc)
		_ = rc.Close()
		clErr := out.Close()
		if cpErr != nil {
			return cpErr
		}
		if clErr != nil {
			return clErr
		}
	}
	return nil
}

func findFileByName(root, name string) (string, error) {
	found := ""
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil || d.IsDir() {
			return wErr
		}
		if d.Name() == name {
			found = p
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if found == "" {
		return "", fmt.Errorf("binary %q not found in archive", name)
	}
	return found, nil
}

func installExecutable(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Chmod(0o755); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
