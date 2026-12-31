package golden

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// CopyCmd copies files from a clean git checkout, applies text replacements,
// and writes (or verifies) a JSON manifest with the source commit and SHA-256 hashes.
type CopyCmd struct {
	Config string `required:"" help:"YAML or JSON config describing files, replacements, and manifest." name:"config"`
	Source string `required:"" help:"Path to the source git checkout." name:"source"`
	Root   string `default:"." help:"Destination repository root that config paths are relative to." name:"root"`
	Check  bool   `help:"Verify destination files and manifest match without writing." name:"check"`
	JSON   bool   `help:"Write the result as JSON on stdout." name:"json"`
	Git    string `default:"git" env:"GIT" help:"Git executable to invoke." name:"git"`
}

type copyConfig struct {
	Repository   string            `yaml:"repository"`
	SourceSubdir string            `yaml:"sourceSubdir"`
	TargetDir    string            `yaml:"targetDir"`
	Manifest     string            `yaml:"manifest"`
	Rewritten    string            `yaml:"rewritten"`
	Replacements []copyReplacement `yaml:"replacements"`
	Files        []copyFileSpec    `yaml:"files"`
}

type copyReplacement struct {
	Find       string `yaml:"find"`
	FindBase64 string `yaml:"findBase64"`
	Replace    string `yaml:"replace"`
	resolved   string
}

type copyFileSpec struct {
	From string `yaml:"from"`
	To   string `yaml:"to"`
}

type sourceManifest struct {
	Repository string            `json:"repository"`
	Commit     string            `json:"commit"`
	Rewritten  string            `json:"rewritten,omitempty"`
	Files      map[string]string `json:"files"`
}

type copyResult struct {
	State  string `json:"state"`
	Path   string `json:"path"`
	Detail string `json:"detail,omitempty"`
}

type copyReport struct {
	Repository string            `json:"repository"`
	Commit     string            `json:"commit"`
	Manifest   string            `json:"manifest"`
	Files      map[string]string `json:"files"`
	Results    []copyResult      `json:"results"`
	Failed     int               `json:"failed"`
}

// Run copies or checks shared fixture files against a clean source git commit.
func (c *CopyCmd) Run(rt *runtime.Runtime) error {
	cfg, err := loadCopyConfig(c.Config)
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: err}
	}
	rootAbs, err := filepath.Abs(c.Root)
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: fmt.Errorf("resolve root: %w", err)}
	}
	srcAbs, err := filepath.Abs(c.Source)
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: fmt.Errorf("resolve source: %w", err)}
	}
	gitBin := c.Git
	if gitBin == "" {
		gitBin = "git"
	}

	commit, err := readCleanCommit(rt.Ctx, gitBin, srcAbs, cfg.SourceSubdir)
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: err}
	}

	rep := copyReport{
		Repository: cfg.Repository,
		Commit:     commit,
		Manifest:   cfg.Manifest,
		Files:      make(map[string]string, len(cfg.Files)),
		Results:    make([]copyResult, 0, len(cfg.Files)+1),
	}

	srcBase := srcAbs
	if cfg.SourceSubdir != "" {
		srcBase = filepath.Join(srcAbs, filepath.FromSlash(cfg.SourceSubdir))
	}
	dstBase := filepath.Join(rootAbs, filepath.FromSlash(cfg.TargetDir))

	for _, f := range cfg.Files {
		srcPath := filepath.Join(srcBase, filepath.FromSlash(f.From))
		raw, rErr := os.ReadFile(srcPath)
		if rErr != nil {
			rep.add(rt, c.JSON, stateFail, f.To, fmt.Sprintf("read source %s: %v", f.From, rErr))
			continue
		}
		data := applyCopyReplacements(raw, cfg.Replacements)
		sum := sha256.Sum256(data)
		digest := hex.EncodeToString(sum[:])
		rep.Files[f.To] = digest

		dstPath := filepath.Join(dstBase, filepath.FromSlash(f.To))
		if c.Check {
			rep.checkFile(rt, c.JSON, f.To, dstPath, data)
			continue
		}
		if mkErr := os.MkdirAll(filepath.Dir(dstPath), 0o750); mkErr != nil {
			rep.add(rt, c.JSON, stateFail, f.To, fmt.Sprintf("mkdir: %v", mkErr))
			continue
		}
		//nolint:gosec // dstPath validated local in loadCopyConfig
		if wErr := os.WriteFile(dstPath, data, 0o600); wErr != nil {
			rep.add(rt, c.JSON, stateFail, f.To, fmt.Sprintf("write: %v", wErr))
			continue
		}
		rep.add(rt, c.JSON, "copied", f.To, digest)
	}

	manifest := sourceManifest{
		Repository: cfg.Repository,
		Commit:     commit,
		Rewritten:  cfg.Rewritten,
		Files:      rep.Files,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}
	manifestBytes = append(manifestBytes, '\n')
	manifestPath := filepath.Join(rootAbs, filepath.FromSlash(cfg.Manifest))

	if c.Check {
		rep.checkFile(rt, c.JSON, cfg.Manifest, manifestPath, manifestBytes)
	} else {
		if mkErr := os.MkdirAll(filepath.Dir(manifestPath), 0o750); mkErr != nil {
			rep.add(rt, c.JSON, stateFail, cfg.Manifest, fmt.Sprintf("mkdir: %v", mkErr))
		} else if wErr := os.WriteFile(manifestPath, manifestBytes, 0o600); wErr != nil {
			rep.add(rt, c.JSON, stateFail, cfg.Manifest, fmt.Sprintf("write: %v", wErr))
		} else {
			rep.add(rt, c.JSON, "manifest", cfg.Manifest, commit)
		}
	}

	if c.JSON {
		enc := json.NewEncoder(rt.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return fmt.Errorf("write report: %w", err)
		}
	}
	if rep.Failed > 0 {
		return &runtime.ExitError{
			Code: runtime.ExitFailure,
			Err:  fmt.Errorf("%d golden copy check(s) failed", rep.Failed),
		}
	}
	return nil
}

func (r *copyReport) checkFile(rt *runtime.Runtime, asJSON bool, label, path string, want []byte) {
	have, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		r.add(rt, asJSON, stateFail, label, "missing destination file")
		return
	}
	if err != nil {
		r.add(rt, asJSON, stateFail, label, fmt.Sprintf("read destination: %v", err))
		return
	}
	if !bytes.Equal(have, want) {
		r.add(rt, asJSON, stateFail, label, "content differs from source")
		return
	}
	r.add(rt, asJSON, stateSame, label, "")
}

func (r *copyReport) add(rt *runtime.Runtime, asJSON bool, state, filePath, detail string) {
	r.Results = append(r.Results, copyResult{State: state, Path: filePath, Detail: detail})
	if state == stateFail {
		r.Failed++
	}
	if asJSON {
		return
	}
	if detail != "" {
		_, _ = fmt.Fprintf(rt.Stdout, "%s %s (%s)\n", state, filePath, detail)
		return
	}
	_, _ = fmt.Fprintf(rt.Stdout, "%s %s\n", state, filePath)
}

func loadCopyConfig(cfgPath string) (copyConfig, error) {
	var cfg copyConfig
	if err := decodeFile(cfgPath, &cfg); err != nil {
		return cfg, err
	}
	if strings.TrimSpace(cfg.Repository) == "" {
		return cfg, fmt.Errorf("%s: repository is not set", cfgPath)
	}
	if cfg.SourceSubdir != "" && !filepath.IsLocal(filepath.FromSlash(cfg.SourceSubdir)) {
		return cfg, fmt.Errorf("%s: sourceSubdir %q must be a local relative path", cfgPath, cfg.SourceSubdir)
	}
	if cfg.TargetDir == "" || !filepath.IsLocal(filepath.FromSlash(cfg.TargetDir)) {
		return cfg, fmt.Errorf("%s: targetDir %q must be a local relative path", cfgPath, cfg.TargetDir)
	}
	if cfg.Manifest == "" || !filepath.IsLocal(filepath.FromSlash(cfg.Manifest)) {
		return cfg, fmt.Errorf("%s: manifest %q must be a local relative path", cfgPath, cfg.Manifest)
	}
	if len(cfg.Files) == 0 {
		return cfg, fmt.Errorf("%s: files lists no entries", cfgPath)
	}
	for i := range cfg.Replacements {
		rep := &cfg.Replacements[i]
		hasFind := rep.Find != ""
		hasB64 := rep.FindBase64 != ""
		if hasFind == hasB64 {
			return cfg, fmt.Errorf("%s: replacement %d must set exactly one of find or findBase64", cfgPath, i+1)
		}
		if hasB64 {
			decoded, err := base64.StdEncoding.DecodeString(rep.FindBase64)
			if err != nil {
				return cfg, fmt.Errorf("%s: replacement %d has invalid base64", cfgPath, i+1)
			}
			rep.resolved = string(decoded)
		} else {
			rep.resolved = rep.Find
		}
	}
	seenTo := make(map[string]bool, len(cfg.Files))
	for i := range cfg.Files {
		f := &cfg.Files[i]
		if f.From == "" || !filepath.IsLocal(filepath.FromSlash(f.From)) {
			return cfg, fmt.Errorf("%s: file %d from %q must be a local relative path", cfgPath, i+1, f.From)
		}
		if f.To == "" {
			f.To = f.From
		}
		if !filepath.IsLocal(filepath.FromSlash(f.To)) {
			return cfg, fmt.Errorf("%s: file %d to %q must be a local relative path", cfgPath, i+1, f.To)
		}
		if seenTo[f.To] {
			return cfg, fmt.Errorf("%s: duplicate destination path %q", cfgPath, f.To)
		}
		seenTo[f.To] = true
	}
	return cfg, nil
}

func readCleanCommit(ctx context.Context, gitBin, srcAbs, subdir string) (string, error) {
	revOut, err := proc.Command(ctx, gitBin, "-C", srcAbs, "rev-parse", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("read source HEAD commit: %w", err)
	}
	commit := strings.TrimSpace(string(revOut))

	statusArgs := []string{"-C", srcAbs, "status", "--porcelain"}
	if subdir != "" {
		statusArgs = append(statusArgs, "--", filepath.FromSlash(subdir))
	}
	statusOut, err := proc.Command(ctx, gitBin, statusArgs...).Output()
	if err != nil {
		return "", fmt.Errorf("check source status: %w", err)
	}
	if len(bytes.TrimSpace(statusOut)) > 0 {
		return "", fmt.Errorf("source files are not those of commit %s", commit)
	}
	return commit, nil
}

func applyCopyReplacements(in []byte, reps []copyReplacement) []byte {
	out := in
	for _, r := range reps {
		out = bytes.ReplaceAll(out, []byte(r.resolved), []byte(r.Replace))
	}
	return out
}
