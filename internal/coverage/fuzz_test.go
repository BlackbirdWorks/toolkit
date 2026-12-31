package coverage_test

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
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

func refToRepoPath(importFile string, mods map[string]string) (string, bool) {
	if strings.HasPrefix(importFile, "./") {
		return strings.TrimPrefix(importFile, "./"), true
	}
	keys := make([]string, 0, len(mods))
	for mp := range mods {
		if mp != "" {
			keys = append(keys, mp)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	for _, mp := range keys {
		if importFile == mp || strings.HasPrefix(importFile, mp+"/") {
			rel := strings.TrimPrefix(strings.TrimPrefix(importFile, mp), "/")
			dir := mods[mp]
			if dir == "." || dir == "" {
				return rel, true
			}
			return dir + "/" + rel, true
		}
	}
	return "", false
}

func FuzzToRepoPath(f *testing.F) {
	f.Add("example.com/mod/sub/pkg/file.go", "example.com/mod", ".", "example.com/mod/sub", "nested")
	f.Add("example.com/mod/sub/pkg/file.go", "example.com/mod/sub", "nested", "example.com/mod", ".")
	f.Add("example.com/mod/pkg/file.go", "example.com/mod", "sub", "", "")
	f.Add("example.com/mod2/file.go", "example.com/mod", ".", "example.com/other", "other")
	f.Add("./local/file.go", "example.com/mod", ".", "", "")
	f.Add("example.com/mod", "example.com/mod", "sub", "", "")
	f.Add("", "", "", "", "")

	f.Fuzz(func(t *testing.T, importFile, mod1, dir1, mod2, dir2 string) {
		mods := map[string]string{mod1: dir1}
		if mod2 != mod1 {
			mods[mod2] = dir2
		}
		got, ok := coverage.ToRepoPath(importFile, mods)
		want, wantOK := refToRepoPath(importFile, mods)
		if got != want || ok != wantOK {
			t.Fatalf("ToRepoPath(%q, %v) = (%q, %v), want (%q, %v)", importFile, mods, got, ok, want, wantOK)
		}
	})
}
