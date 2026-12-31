package coverage_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blackbirdworks/toolkit/internal/coverage"
)

func FuzzParseAndWriteLCOV(f *testing.F) {
	f.Add("TN:\nSF:a.rs\nDA:1,2\nDA:2,0\nDA:+5,1\nDA:-0,3\nend_of_record\n")
	f.Add("SF:b.rs\nDA:10,18446744073709551615\nDA:10,5\nend_of_record\n")
	f.Add("SF:c.rs\nDA:-1,1\nend_of_record\n")
	f.Add("SF:\nDA:1,1\n")
	f.Add("")

	f.Fuzz(func(t *testing.T, content string) {
		dir := t.TempDir()
		p := filepath.Join(dir, "in.info")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		parsed, err := coverage.ReadLCOVFiles([]string{p})
		if err != nil {
			return
		}
		var buf bytes.Buffer
		if wErr := coverage.WriteLCOV(&buf, parsed); wErr != nil {
			t.Fatalf("WriteLCOV failed: %v", wErr)
		}
		if buf.Len() == 0 {
			return
		}
		p2 := filepath.Join(dir, "out.info")
		if wfErr := os.WriteFile(p2, buf.Bytes(), 0o600); wfErr != nil {
			t.Fatal(wfErr)
		}
		reparsed, err := coverage.ReadLCOVFiles([]string{p2})
		if err != nil {
			t.Fatalf("round-trip ReadLCOVFiles failed: %v", err)
		}
		for sf, lines := range parsed {
			if len(lines) == 0 {
				continue
			}
			gotLines, ok := reparsed[sf]
			if !ok {
				t.Fatalf("missing file %q after round-trip", sf)
			}
			for ln, hits := range lines {
				if gotLines[ln] != hits {
					t.Fatalf("%s:%d hits changed: got %d want %d", sf, ln, gotLines[ln], hits)
				}
			}
		}
	})
}

func FuzzToRepoPath(f *testing.F) {
	f.Add("example.com/mod/pkg/file.go", "example.com/mod", "sub")
	f.Add("./local/file.go", "example.com/mod", ".")
	f.Add("example.com/other/file.go", "example.com/mod", "")
	f.Add("", "", "")

	f.Fuzz(func(t *testing.T, importFile, modPath, dir string) {
		mods := map[string]string{modPath: dir}
		got, ok := coverage.ToRepoPath(importFile, mods)
		if ok && strings.HasPrefix(importFile, "./") {
			if got != strings.TrimPrefix(importFile, "./") {
				t.Fatalf("unexpected relative path %q for %q", got, importFile)
			}
		}
	})
}
