package lint

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// ModImpactCmd prints repo-relative package dirs that directly import any module
// whose require or replace directive changed between Base and the working tree.
type ModImpactCmd struct {
	Base string `help:"Git base revision to compare go.mod against." name:"base" required:""`
	Dir  string `default:"." help:"Repository directory." name:"dir"`
}

// Run executes module-impact discovery.
func (c *ModImpactCmd) Run(rt *runtime.Runtime) error {
	dirs, err := FindModImpact(rt, c.Dir, c.Base)
	if err != nil {
		return err
	}
	for _, d := range dirs {
		_, _ = fmt.Fprintln(rt.Stdout, d)
	}
	return nil
}

// FindModImpact returns sorted repo-relative package directories directly importing
// any module whose require or replace entries changed between base and HEAD/working tree.
func FindModImpact(rt *runtime.Runtime, dir, base string) ([]string, error) {
	root, err := gitToplevel(rt, dir)
	if err != nil {
		return nil, err
	}

	diffCmd := proc.Command(rt.Ctx, "git", "-C", root, "diff", "--quiet", base, "--", "go.mod")
	if err := diffCmd.Run(); err == nil {
		return nil, nil
	} else {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			// Continue only if base might not have go.mod (treat old as empty).
			if !strings.Contains(err.Error(), "exit status") {
				return nil, fmt.Errorf("git diff go.mod: %w", err)
			}
		}
	}

	oldBytes, err := gitShow(rt, root, base+":go.mod")
	if err != nil {
		oldBytes = nil
	}
	newBytes, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read go.mod: %w", err)
	}

	changedMods, err := diffGoMods(oldBytes, newBytes)
	if err != nil {
		return nil, err
	}
	if len(changedMods) == 0 {
		return nil, nil
	}

	return findDirectImporters(rt, root, changedMods)
}

func diffGoMods(oldBytes, newBytes []byte) (map[string]struct{}, error) {
	oldEntries, err := modEntries(oldBytes, "old.mod")
	if err != nil {
		return nil, err
	}
	newEntries, err := modEntries(newBytes, "go.mod")
	if err != nil {
		return nil, err
	}

	changed := make(map[string]struct{})
	for line, modPath := range oldEntries {
		if _, ok := newEntries[line]; !ok {
			changed[modPath] = struct{}{}
		}
	}
	for line, modPath := range newEntries {
		if _, ok := oldEntries[line]; !ok {
			changed[modPath] = struct{}{}
		}
	}
	return changed, nil
}

func modEntries(data []byte, filename string) (map[string]string, error) {
	entries := make(map[string]string)
	if len(bytes.TrimSpace(data)) == 0 {
		return entries, nil
	}
	parsed, err := modfile.Parse(filename, data, nil)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", filename, err)
	}
	for _, r := range parsed.Require {
		key := fmt.Sprintf("r %s %s", r.Mod.Path, r.Mod.Version)
		entries[key] = r.Mod.Path
	}
	for _, rep := range parsed.Replace {
		key := fmt.Sprintf("p %s %s %s %s", rep.Old.Path, rep.Old.Version, rep.New.Path, rep.New.Version)
		entries[key] = rep.Old.Path
	}
	return entries, nil
}

type goListPkg struct {
	Dir          string   `json:"Dir"`
	Imports      []string `json:"Imports"`
	TestImports  []string `json:"TestImports"`
	XTestImports []string `json:"XTestImports"`
}

func findDirectImporters(rt *runtime.Runtime, root string, changedMods map[string]struct{}) ([]string, error) {
	cmd := proc.Command(rt.Ctx, "go", "list", "-e", "-json", "./...")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list -json ./...: %w", err)
	}

	dirSet := make(map[string]struct{})
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var pkg goListPkg
		if err := dec.Decode(&pkg); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("decode go list json: %w", err)
		}
		if importsAnyChanged(pkg, changedMods) {
			rel, err := filepath.Rel(root, pkg.Dir)
			if err != nil {
				rel = "."
			}
			rel = filepath.ToSlash(rel)
			if rel == "" {
				rel = "."
			}
			dirSet[rel] = struct{}{}
		}
	}

	dirs := make([]string, 0, len(dirSet))
	for d := range dirSet {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	return dirs, nil
}

func importsAnyChanged(pkg goListPkg, changedMods map[string]struct{}) bool {
	check := func(imports []string) bool {
		for _, imp := range imports {
			p := imp
			for p != "" {
				if _, ok := changedMods[p]; ok {
					return true
				}
				idx := strings.LastIndexByte(p, '/')
				if idx < 0 {
					break
				}
				p = p[:idx]
			}
		}
		return false
	}
	return check(pkg.Imports) || check(pkg.TestImports) || check(pkg.XTestImports)
}

func gitToplevel(rt *runtime.Runtime, dir string) (string, error) {
	cmd := proc.Command(rt.Ctx, "git", "-C", dir, "rev-parse", "--show-toplevel")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git rev-parse --show-toplevel: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func gitShow(rt *runtime.Runtime, root, spec string) ([]byte, error) {
	cmd := proc.Command(rt.Ctx, "git", "-C", root, "show", spec)
	return cmd.Output()
}
