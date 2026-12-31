package coverage

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
)

func BenchmarkReadProfiles(b *testing.B) {
	dir := b.TempDir()
	paths := make([]string, 8)
	for f := range 8 {
		var sb strings.Builder
		sb.WriteString("mode: atomic\n")
		for i := range 400 {
			fmt.Fprintf(
				&sb,
				"github.com/example/repo/pkg%d/file%d.go:%d.1,%d.20 3 %d\n",
				f, i%20, i+1, i+2, i%5,
			)
		}
		p := filepath.Join(dir, fmt.Sprintf("p%d.out", f))
		if err := os.WriteFile(p, []byte(sb.String()), 0o600); err != nil {
			b.Fatal(err)
		}
		paths[f] = p
	}
	mods := map[string]string{"github.com/example/repo": "."}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		bc, err := readProfiles(paths, mods, true)
		if err != nil {
			b.Fatal(err)
		}
		if err := writeMergedProfile(io.Discard, bc.mode, bc, false, nil); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReadAndWriteLCOV(b *testing.B) {
	dir := b.TempDir()
	paths := make([]string, 8)
	for f := range 8 {
		var sb strings.Builder
		for s := range 10 {
			fmt.Fprintf(&sb, "SF:crates/c%d/src/f%d.rs\n", f, s)
			for ln := 1; ln <= 100; ln++ {
				fmt.Fprintf(&sb, "DA:%d,%d\n", ln, (ln+f)%4)
			}
			sb.WriteString("end_of_record\n")
		}
		p := filepath.Join(dir, fmt.Sprintf("c%d.info", f))
		if err := os.WriteFile(p, []byte(sb.String()), 0o600); err != nil {
			b.Fatal(err)
		}
		paths[f] = p
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		files, err := ReadLCOVFiles(paths)
		if err != nil {
			b.Fatal(err)
		}
		if err := WriteLCOV(io.Discard, files); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkToRepoPath(b *testing.B) {
	mods := map[string]string{
		"github.com/example/repo":             ".",
		"github.com/example/repo/modules/a":   "modules/a",
		"github.com/example/repo/modules/b":   "modules/b",
		"github.com/example/repo/modules/c/d": "modules/c/d",
	}
	target := "github.com/example/repo/modules/c/d/pkg/eval.go"
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, ok := ToRepoPath(target, mods); !ok {
			b.Fatal("expected match")
		}
	}
}

func BenchmarkCollectFileStats(b *testing.B) {
	dir := b.TempDir()
	blocksByFile := make(map[string][]blockWithCount, 64)
	var srcBuf strings.Builder
	srcBuf.WriteString("package p\n\n")
	for fn := range 40 {
		fmt.Fprintf(&srcBuf, "func F%d(x int) int {\n\tif x > 0 {\n\t\treturn x + %d\n\t}\n\treturn 0\n}\n\n", fn, fn)
	}
	srcBytes := []byte(srcBuf.String())
	for i := range 64 {
		rel := fmt.Sprintf("pkg%d/file%d.go", i/8, i)
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(full, srcBytes, 0o600); err != nil {
			b.Fatal(err)
		}
		blks := make([]blockWithCount, 40)
		for fn := range 40 {
			start := 3 + fn*7
			blks[fn] = blockWithCount{
				blk:   Block{File: rel, StartLine: start, EndLine: start + 5, NumStmts: 3},
				count: int64(fn % 3),
			}
		}
		blocksByFile[rel] = blks
	}

	b.Run("Sequential", func(b *testing.B) {
		prev := goruntime.GOMAXPROCS(1)
		defer goruntime.GOMAXPROCS(prev)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, _, _, _, err := collectFileStats(blocksByFile, dir, nil, false, true); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, _, _, _, err := collectFileStats(blocksByFile, dir, nil, false, true); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkCodeLines(b *testing.B) {
	dir := b.TempDir()
	var sb strings.Builder
	sb.WriteString("package p\n\n")
	for fn := range 80 {
		fmt.Fprintf(&sb, "// comment %d\nfunc F%d(x int) int {\n\treturn x + %d\n}\n\n", fn, fn, fn)
	}
	p := filepath.Join(dir, "sample.go")
	if err := os.WriteFile(p, []byte(sb.String()), 0o600); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := CodeLines(p); err != nil {
			b.Fatal(err)
		}
	}
}
