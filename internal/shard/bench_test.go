package shard

import (
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
)

func BenchmarkShardPackagesLOC(b *testing.B) {
	dir := b.TempDir()
	var body strings.Builder
	for i := range 200 {
		fmt.Fprintf(&body, "// line %d\n", i)
	}
	content := []byte(body.String())

	pkgs := make([]pkgEntry, 32)
	for i := range pkgs {
		pkgDir := filepath.Join(dir, fmt.Sprintf("pkg%02d", i))
		if err := os.MkdirAll(pkgDir, 0o750); err != nil {
			b.Fatal(err)
		}
		for j := range 4 {
			if err := os.WriteFile(filepath.Join(pkgDir, fmt.Sprintf("f%d.go", j)), content, 0o600); err != nil {
				b.Fatal(err)
			}
		}
		pkgs[i] = pkgEntry{importPath: fmt.Sprintf("example.com/pkg%02d", i), dir: pkgDir}
	}

	b.Run("Sequential", func(b *testing.B) {
		prev := goruntime.GOMAXPROCS(1)
		defer goruntime.GOMAXPROCS(prev)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := populatePackageLOC(pkgs); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := populatePackageLOC(pkgs); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkShardTests(b *testing.B) {
	dir := b.TempDir()
	var sb strings.Builder
	sb.WriteString("package p\n\nimport \"testing\"\n\n")
	for fn := range 15 {
		fmt.Fprintf(&sb, "func TestFunc%02d(t *testing.T) {}\n", fn)
	}
	src := []byte(sb.String())

	for i := range 48 {
		pkgDir := filepath.Join(dir, fmt.Sprintf("p%02d", i%8))
		if err := os.MkdirAll(pkgDir, 0o750); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pkgDir, fmt.Sprintf("t%02d_test.go", i)), src, 0o600); err != nil {
			b.Fatal(err)
		}
	}

	b.Run("Sequential", func(b *testing.B) {
		prev := goruntime.GOMAXPROCS(1)
		defer goruntime.GOMAXPROCS(prev)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := discoverTests(dir, []string{"./..."}, nil, nil); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := discoverTests(dir, []string{"./..."}, nil, nil); err != nil {
				b.Fatal(err)
			}
		}
	})
}
