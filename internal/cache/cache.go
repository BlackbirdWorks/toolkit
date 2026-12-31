// Package cache implements Go build cache trimming and stale GitHub Actions cache cleanup.
package cache

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/go-github/v83/github"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/ghapi"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

const bytesPerGB = 1024 * 1024 * 1024

var (
	rollingOSGroupRe = regexp.MustCompile(`^(.*-(?:Linux|Windows|macOS)(?:-(?:X86|X64|ARM|ARM64))?)-.*$`)
	codeqlSuffixRe   = regexp.MustCompile(`-(?:[0-9a-f]{40}|[0-9a-f]{64})-[0-9]+-[0-9]+$`)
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
			_, _ = fmt.Fprintf(
				rt.Stdout,
				"cache-trim: %s is over %dGB -- deleting entries older than %dm\n",
				cacheDir,
				c.MaxGB,
				trimMinutes,
			)
		} else {
			_, _ = fmt.Fprintf(
				rt.Stdout,
				"cache-trim: only %dGB free (< %dGB) -- trimming %s\n",
				freeGB,
				c.MinFreeGB,
				cacheDir,
			)
		}
	}

	cutoff := time.Now().Add(-time.Duration(trimMinutes) * time.Minute)
	before, after, removed, err := walkTrim(cacheDir, cutoff)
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
			gha.WarningAnnotation(
				rt.Stderr,
				fmt.Sprintf("cache-trim: still below %dGB free after trimming", c.MinFreeGB),
			)
		}
	}
	return nil
}

func walkSubdirs(root string, fn func(path string, entry fs.DirEntry) error) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	var dirs []fs.DirEntry
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e)
			continue
		}
		if err := fn(filepath.Join(root, e.Name()), e); err != nil {
			return err
		}
	}
	if len(dirs) <= 1 {
		for _, d := range dirs {
			if err := fn(filepath.Join(root, d.Name()), d); err != nil {
				return err
			}
		}
		return nil
	}
	workers := min(len(dirs), max(1, goruntime.GOMAXPROCS(0)))
	ch := make(chan fs.DirEntry, len(dirs))
	var (
		wg       sync.WaitGroup
		firstErr atomic.Pointer[error]
	)
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for d := range ch {
				if firstErr.Load() != nil {
					continue
				}
				if wErr := fn(filepath.Join(root, d.Name()), d); wErr != nil {
					firstErr.CompareAndSwap(nil, &wErr)
				}
			}
		}()
	}
	for _, d := range dirs {
		ch <- d
	}
	close(ch)
	wg.Wait()
	if errPtr := firstErr.Load(); errPtr != nil {
		return *errPtr
	}
	return nil
}

func dirSizeBytes(root string) (int64, error) {
	var total atomic.Int64
	err := walkSubdirs(root, func(target string, entry fs.DirEntry) error {
		if !entry.IsDir() {
			if info, sErr := entry.Info(); sErr == nil {
				total.Add(info.Size())
			}
			return nil
		}
		var local int64
		wErr := filepath.WalkDir(target, func(_ string, d fs.DirEntry, e error) error {
			if e == nil && !d.IsDir() {
				if fi, fiErr := d.Info(); fiErr == nil {
					local += fi.Size()
				}
			}
			return nil
		})
		total.Add(local)
		return wErr
	})
	return total.Load(), err
}

func walkTrim(root string, cutoff time.Time) (int64, int64, int64, error) {
	var before, after, removed atomic.Int64
	trimFile := func(p string, info fs.FileInfo, b, a, r *int64) {
		sz := info.Size()
		*b += sz
		if info.ModTime().Before(cutoff) {
			if os.Remove(p) == nil {
				*r++
				return
			}
		}
		*a += sz
	}
	err := walkSubdirs(root, func(target string, entry fs.DirEntry) error {
		var b, a, r int64
		if !entry.IsDir() {
			if info, sErr := entry.Info(); sErr == nil {
				trimFile(target, info, &b, &a, &r)
			}
			before.Add(b)
			after.Add(a)
			removed.Add(r)
			return nil
		}
		wErr := filepath.WalkDir(target, func(p string, d fs.DirEntry, e error) error {
			if e == nil && !d.IsDir() {
				if fi, fiErr := d.Info(); fiErr == nil {
					trimFile(p, fi, &b, &a, &r)
				}
			}
			return nil
		})
		before.Add(b)
		after.Add(a)
		removed.Add(r)
		return wErr
	})
	return before.Load(), after.Load(), removed.Load(), err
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
	if c.DryRun {
		for _, entry := range stale {
			_, _ = fmt.Fprintf(rt.Stdout, "would delete %d %s\n", entry.GetID(), entry.GetKey())
		}
		return nil
	}
	errs := make([]error, len(stale))
	workers := min(len(stale), 8)
	if workers > 0 {
		jobs := make(chan int, len(stale))
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for i := range jobs {
					entry := stale[i]
					_, delErr := client.Actions.DeleteCachesByID(rt.Ctx, owner, repo, entry.GetID())
					errs[i] = delErr
				}
			}()
		}
		for i := range stale {
			jobs <- i
		}
		close(jobs)
		wg.Wait()
	}
	for i, entry := range stale {
		key := entry.GetKey()
		if errs[i] != nil {
			gha.WarningAnnotation(rt.Stdout, fmt.Sprintf("could not delete %s: %v", key, errs[i]))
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
			group = rollingOSGroupRe.ReplaceAllString(key, "$1")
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
