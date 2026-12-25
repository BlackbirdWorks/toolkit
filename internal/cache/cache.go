// Package cache implements Go build cache trimming and stale GitHub Actions cache cleanup.
package cache

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/go-github/v83/github"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/ghapi"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

const bytesPerGB = 1024 * 1024 * 1024

var (
	rollingOSSuffixRe = regexp.MustCompile(`-(Linux|Windows|macOS)-.*$`)
	codeqlSuffixRe    = regexp.MustCompile(`-(?:[0-9a-f]{40}|[0-9a-f]{64})-[0-9]+-[0-9]+$`)
)

// Cmd groups cache subcommands.
type Cmd struct {
	Trim    TrimCmd    `cmd:"" help:"Delete aged files from GOCACHE without running go clean -cache."`
	Cleanup CleanupCmd `cmd:"" help:"Delete superseded rolling Go caches and CodeQL overlay databases via GitHub API."`
}

// TrimCmd removes old files from a Go build cache directory.
type TrimCmd struct {
	Dir         string `env:"GOCACHE" help:"Cache directory to trim (default: go env GOCACHE)." name:"dir"`
	IfLow       bool   `help:"Only trim when free space is below --min-free-gb or size exceeds --max-gb." name:"if-low"`
	Minutes     int    `default:"180" env:"GOCACHE_TRIM_MINUTES" help:"Delete files older than this many minutes." name:"minutes"`
	MinFreeGB   int    `default:"60" env:"GOCACHE_MIN_FREE_GB" help:"Minimum free GB threshold for --if-low." name:"min-free-gb"`
	MaxGB       int    `default:"150" env:"GOCACHE_MAX_GB" help:"Maximum cache size GB threshold for --if-low." name:"max-gb"`
	AgedMinutes int    `default:"720" env:"GOCACHE_AGED_MINUTES" help:"Age threshold used when trimming due to --max-gb." name:"aged-minutes"`
}

// Run trims aged cache entries.
func (c *TrimCmd) Run(rt *runtime.Runtime) error {
	cacheDir := c.Dir
	if cacheDir == "" {
		cmd := proc.Command(rt.Ctx, "go", "env", "GOCACHE")
		out, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("resolve GOCACHE: %w", err)
		}
		cacheDir = strings.TrimSpace(string(out))
	}
	info, err := os.Stat(cacheDir)
	if err != nil || !info.IsDir() {
		_, _ = fmt.Fprintf(rt.Stdout, "cache-trim: %s does not exist\n", cacheDir)
		return nil
	}

	trimMinutes := c.Minutes
	if c.IfLow {
		freeBytes, hasFree := freeDiskBytes(cacheDir)
		freeGB := int(freeBytes / bytesPerGB)
		if !hasFree || freeGB >= c.MinFreeGB {
			sizeBytes, err := dirSizeBytes(cacheDir)
			if err != nil {
				return err
			}
			if sizeBytes <= int64(c.MaxGB)*bytesPerGB {
				return nil
			}
			trimMinutes = c.AgedMinutes
			_, _ = fmt.Fprintf(rt.Stdout, "cache-trim: %s is over %dGB -- deleting entries older than %dm\n", cacheDir, c.MaxGB, trimMinutes)
		} else {
			_, _ = fmt.Fprintf(rt.Stdout, "cache-trim: only %dGB free (< %dGB) -- trimming %s\n", freeGB, c.MinFreeGB, cacheDir)
		}
	}

	before, err := dirSizeBytes(cacheDir)
	if err != nil {
		return err
	}
	cutoff := time.Now().Add(-time.Duration(trimMinutes) * time.Minute)
	removed, err := deleteOlderThan(cacheDir, cutoff)
	if err != nil {
		return err
	}
	after, err := dirSizeBytes(cacheDir)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(
		rt.Stdout,
		"cache-trim: %.1fGB -> %.1fGB (freed %.1fGB, %d files)\n",
		float64(before)/bytesPerGB, float64(after)/bytesPerGB, float64(before-after)/bytesPerGB, removed,
	)
	if c.IfLow {
		if freeBytes, ok := freeDiskBytes(cacheDir); ok && int(freeBytes/bytesPerGB) < c.MinFreeGB {
			gha.WarningAnnotation(rt.Stderr, fmt.Sprintf("cache-trim: still below %dGB free after trimming", c.MinFreeGB))
		}
	}
	return nil
}

func dirSizeBytes(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, wErr error) error {
		if wErr != nil || d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		total += info.Size()
		return nil
	})
	return total, err
}

func deleteOlderThan(root string, cutoff time.Time) (int, error) {
	removed := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil || d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if info.ModTime().Before(cutoff) {
			if err := os.Remove(p); err == nil {
				removed++
			}
		}
		return nil
	})
	return removed, err
}

// CleanupCmd deletes superseded GitHub Actions cache entries.
type CleanupCmd struct {
	Repo       string `env:"REPO,GITHUB_REPOSITORY" help:"Repository in owner/name format." name:"repo" required:""`
	Ref        string `default:"refs/heads/main" help:"Git ref whose caches are cleaned." name:"ref"`
	KeepGo     int    `default:"1" help:"Newest entries to keep per rolling Go cache group." name:"keep-go"`
	KeepCodeQL int    `default:"3" help:"Newest entries to keep per CodeQL overlay group." name:"keep-codeql"`
	DryRun     bool   `help:"Print stale cache entries without deleting them." name:"dry-run"`
	Token      string `env:"GH_TOKEN,GITHUB_TOKEN" help:"GitHub API token." name:"token"`
	APIURL     string `env:"GITHUB_API_URL" help:"Override GitHub API base URL." name:"api-url"`
}

// Run lists and deletes stale cache entries via go-github, warning rather than failing on API errors.
func (c *CleanupCmd) Run(rt *runtime.Runtime) error {
	owner, repo, err := ghapi.SplitRepo(c.Repo)
	if err != nil {
		return err
	}
	client, err := ghapi.NewClient(c.APIURL, c.Token, rt.LookupEnv)
	if err != nil {
		return err
	}
	entries, err := listCaches(rt, client, owner, repo, c.Ref)
	if err != nil {
		gha.WarningAnnotation(rt.Stdout, fmt.Sprintf("could not list caches: %v", err))
		return nil
	}

	stale := SelectStaleCaches(entries, c.KeepGo, c.KeepCodeQL)
	_, _ = fmt.Fprintf(rt.Stdout, "stale entries: %d\n", len(stale))
	for _, entry := range stale {
		id := entry.GetID()
		key := entry.GetKey()
		if c.DryRun {
			_, _ = fmt.Fprintf(rt.Stdout, "would delete %d %s\n", id, key)
			continue
		}
		if _, err := client.Actions.DeleteCachesByID(rt.Ctx, owner, repo, id); err != nil {
			gha.WarningAnnotation(rt.Stdout, fmt.Sprintf("could not delete %s: %v", key, err))
			continue
		}
		_, _ = fmt.Fprintf(rt.Stdout, "deleted %s\n", key)
	}
	return nil
}

func listCaches(rt *runtime.Runtime, client *github.Client, owner, repo, ref string) ([]*github.ActionsCache, error) {
	opts := &github.ActionsCacheListOptions{
		ListOptions: github.ListOptions{PerPage: 100},
	}
	if ref != "" {
		opts.Ref = github.Ptr(ref)
	}
	var all []*github.ActionsCache
	for pageNum := 1; pageNum <= 20; pageNum++ {
		opts.Page = pageNum
		list, resp, err := client.Actions.ListCaches(rt.Ctx, owner, repo, opts)
		if err != nil {
			return nil, err
		}
		if list != nil {
			all = append(all, list.ActionsCaches...)
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
	}
	return all, nil
}

// SelectStaleCaches groups rolling go-* and codeql-overlay-base-database-* entries
// and returns entries beyond keepGo / keepCodeQL sorted newest-first per group.
func SelectStaleCaches(entries []*github.ActionsCache, keepGo, keepCodeQL int) []*github.ActionsCache {
	groups := make(map[string][]*github.ActionsCache)
	isGoGroup := make(map[string]bool)

	for _, e := range entries {
		key := e.GetKey()
		var group string
		switch {
		case strings.HasPrefix(key, "go-"):
			group = rollingOSSuffixRe.ReplaceAllString(key, "")
			isGoGroup[group] = true
		case strings.HasPrefix(key, "codeql-overlay-base-database-"):
			group = codeqlSuffixRe.ReplaceAllString(key, "")
		default:
			continue
		}
		groups[group] = append(groups[group], e)
	}

	groupNames := make([]string, 0, len(groups))
	for g := range groups {
		groupNames = append(groupNames, g)
	}
	sort.Strings(groupNames)

	var stale []*github.ActionsCache
	for _, g := range groupNames {
		items := groups[g]
		sort.Slice(items, func(i, j int) bool {
			return items[i].GetCreatedAt().Time.After(items[j].GetCreatedAt().Time)
		})
		keep := keepCodeQL
		if isGoGroup[g] {
			keep = keepGo
		}
		if keep < len(items) {
			stale = append(stale, items[keep:]...)
		}
	}
	return stale
}
