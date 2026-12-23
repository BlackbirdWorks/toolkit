// Package dependabot validates Dependabot update metadata for safe auto-merge.
package dependabot

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// Cmd groups Dependabot helper subcommands.
type Cmd struct {
	Safe SafeCmd `cmd:"" help:"Check whether every dependency update in DEPENDENCIES_JSON is an allowed semver update (fails closed)."`
}

// SafeCmd checks whether all updates in DEPENDENCIES_JSON are safe for auto-merge.
type SafeCmd struct {
	DependenciesJSON string   `env:"DEPENDENCIES_JSON" help:"JSON array of updated dependencies; use '-' for stdin." name:"dependencies-json"`
	Allowed          []string `default:"version-update:semver-patch,version-update:semver-minor" help:"Allowed updateType values." name:"allowed"`
}

// Run prints true or false (exit 0) and writes safe=true|false to GITHUB_OUTPUT.
func (c *SafeCmd) Run(rt *runtime.Runtime) error {
	raw := c.DependenciesJSON
	if raw == "-" {
		data, err := io.ReadAll(rt.Stdin)
		if err != nil {
			return fmt.Errorf("read dependencies JSON from stdin: %w", err)
		}
		raw = string(data)
	}

	ok := IsSafe(raw, c.Allowed)
	val := "false"
	if ok {
		val = "true"
	}
	_, _ = fmt.Fprintln(rt.Stdout, val)
	return gha.WriteOutput(rt.OutputPath(), "safe", val)
}

// IsSafe returns true only when raw is a non-empty JSON array of objects whose
// updateType is strictly in allowed. Any parse error or unknown entry returns false.
func IsSafe(raw string, allowed []string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	var entries []json.RawMessage
	if err := json.Unmarshal([]byte(raw), &entries); err != nil || len(entries) == 0 {
		return false
	}
	for _, item := range entries {
		var obj map[string]any
		if err := json.Unmarshal(item, &obj); err != nil || obj == nil {
			return false
		}
		updateType, ok := obj["updateType"].(string)
		if !ok || !slices.Contains(allowed, updateType) {
			return false
		}
	}
	return true
}
