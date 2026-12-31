package cache_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/blackbirdworks/toolkit/internal/cache"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func seedCacheTree(b *testing.B, dir string) {
	b.Helper()
	oldTime := time.Now().Add(-6 * time.Hour)
	freshTime := time.Now().Add(-5 * time.Minute)
	payload := []byte("0123456789abcdef0123456789abcdef")
	for shard := range 256 {
		sub := filepath.Join(dir, fmt.Sprintf("%02x", shard))
		if err := os.MkdirAll(sub, 0o750); err != nil {
			b.Fatal(err)
		}
		for i := range 8 {
			p := filepath.Join(sub, fmt.Sprintf("%02x%02x-a", shard, i))
			if err := os.WriteFile(p, payload, 0o600); err != nil {
				b.Fatal(err)
			}
			mt := freshTime
			if i%2 == 0 {
				mt = oldTime
			}
			if err := os.Chtimes(p, mt, mt); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func BenchmarkTrimDir(b *testing.B) {
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdout: io.Discard,
		Stderr: io.Discard,
	}
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		dir := b.TempDir()
		seedCacheTree(b, dir)
		b.StartTimer()

		cmd := &cache.TrimCmd{Dir: dir, Minutes: 180}
		if err := cmd.Run(rt); err != nil {
			b.Fatal(err)
		}
	}
}
