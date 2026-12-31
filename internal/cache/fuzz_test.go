package cache_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/go-github/v83/github"

	"github.com/blackbirdworks/toolkit/internal/cache"
)

func goRollingGroup(key string) string {
	if strings.ContainsRune(key, '\n') {
		return key
	}
	for pos := len(key) - 1; pos >= 0; pos-- {
		if key[pos] != '-' {
			continue
		}
		rest := key[pos+1:]
		var osName string
		switch {
		case strings.HasPrefix(rest, "Linux"):
			osName = "Linux"
		case strings.HasPrefix(rest, "Windows"):
			osName = "Windows"
		case strings.HasPrefix(rest, "macOS"):
			osName = "macOS"
		default:
			continue
		}
		osEnd := pos + 1 + len(osName)
		tail := key[osEnd:]
		for _, arch := range []string{"-X86-", "-X64-", "-ARM-", "-ARM64-"} {
			if strings.HasPrefix(tail, arch) {
				return key[:osEnd+len(arch)-1]
			}
		}
		if osEnd < len(key) && key[osEnd] == '-' {
			return key[:osEnd]
		}
	}
	return key
}

func FuzzSelectStaleCaches(f *testing.F) {
	f.Add("go-build-test-Linux-X64-main-1", "go-build-test-Linux-ARM64-main-2", int8(1), int8(1))
	f.Add("codeql-overlay-base-database-go-1111111111111111111111111111111111111111-1-1", "other", int8(0), int8(2))
	f.Add("go-lint-macOS-ARM64-pr-10", "go-lint-macOS-ARM64-pr-11", int8(1), int8(0))
	f.Add("", "", int8(-1), int8(-1))

	f.Fuzz(func(t *testing.T, k1, k2 string, keepGo, keepCodeQL int8) {
		kg := int(keepGo)
		kc := int(keepCodeQL)
		if kg < 0 {
			kg = 0
		}
		if kc < 0 {
			kc = 0
		}
		base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		entries := []*github.ActionsCache{
			{ID: github.Ptr(int64(1)), Key: github.Ptr(k1), CreatedAt: &github.Timestamp{Time: base}},
			{ID: github.Ptr(int64(2)), Key: github.Ptr(k2), CreatedAt: &github.Timestamp{Time: base.Add(time.Hour)}},
			{
				ID:        github.Ptr(int64(3)),
				Key:       github.Ptr(k1),
				CreatedAt: &github.Timestamp{Time: base.Add(2 * time.Hour)},
			},
		}
		stale := cache.SelectStaleCaches(entries, kg, kc)
		if len(stale) > len(entries) {
			t.Fatalf("stale count %d exceeds entries %d", len(stale), len(entries))
		}
		if kg >= len(entries) && kc >= len(entries) && len(stale) != 0 {
			t.Fatalf("expected no stale entries when keep >= len(entries), got %d", len(stale))
		}

		staleIDs := make(map[int64]bool, len(stale))
		for _, e := range stale {
			id := e.GetID()
			if staleIDs[id] {
				t.Fatalf("duplicate stale entry ID %d", id)
			}
			staleIDs[id] = true
		}

		for _, e := range entries {
			k := e.GetKey()
			if !strings.HasPrefix(k, "go-") && !strings.HasPrefix(k, "codeql-overlay-base-database-") {
				if staleIDs[e.GetID()] {
					t.Fatalf("unmanaged entry %d (%q) marked stale", e.GetID(), k)
				}
			}
		}

		if strings.HasPrefix(k1, "go-") {
			if kg >= 1 && staleIDs[3] {
				t.Fatalf("newest go entry 3 (%q) marked stale with keepGo=%d", k1, kg)
			}
			if kg <= 1 && !staleIDs[1] {
				t.Fatalf("older go entry 1 (%q) not marked stale with keepGo=%d", k1, kg)
			}
			if kg == 0 && !staleIDs[3] {
				t.Fatalf("go entry 3 (%q) not marked stale with keepGo=0", k1)
			}
		} else if strings.HasPrefix(k1, "codeql-overlay-base-database-") {
			if kc >= 1 && staleIDs[3] {
				t.Fatalf("newest codeql entry 3 (%q) marked stale with keepCodeQL=%d", k1, kc)
			}
			if kc <= 1 && !staleIDs[1] {
				t.Fatalf("older codeql entry 1 (%q) not marked stale with keepCodeQL=%d", k1, kc)
			}
		}

		if strings.HasPrefix(k2, "go-") && kg >= 1 {
			if !strings.HasPrefix(k1, "go-") || goRollingGroup(k1) != goRollingGroup(k2) {
				if staleIDs[2] {
					t.Fatalf("newest entry 2 (%q) in distinct group from %q marked stale with keepGo=%d", k2, k1, kg)
				}
			}
		}
	})
}
