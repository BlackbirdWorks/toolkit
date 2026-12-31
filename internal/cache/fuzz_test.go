package cache_test

import (
	"testing"
	"time"

	"github.com/google/go-github/v83/github"

	"github.com/blackbirdworks/toolkit/internal/cache"
)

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
	})
}
