package golang

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func FuzzHasNonZeroSamples(f *testing.F) {
	f.Add([]byte("Showing nodes accounting for 1.2s, 100% of 1.2s total\n"))
	f.Add([]byte("Showing nodes accounting for 0, 0% of 0 total\n"))
	f.Add([]byte("Showing nodes accounting for 0s, 0% of 0s total\n"))
	f.Add([]byte("Showing nodes accounting for 0.00ms, 0% of 0.00ms total\n"))
	f.Add([]byte("Showing nodes accounting for 1s, 100% of 1s total\nShowing nodes accounting for 0, 0% of 0 total\n"))
	f.Add([]byte("no samples here\n"))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, out []byte) {
		got := hasNonZeroSamples(out)
		for _, line := range strings.Split(string(out), "\n") {
			if !strings.HasPrefix(line, "Showing nodes accounting for ") {
				continue
			}
			if got && strings.HasPrefix(line, "Showing nodes accounting for 0, ") {
				t.Fatalf("expected zero samples to be rejected for %q", string(out))
			}
			break
		}
	})
}

func FuzzPkgSlug(f *testing.F) {
	f.Add(".")
	f.Add("./root")
	f.Add("./a/b")
	f.Add("./a.b")
	f.Add("")

	f.Fuzz(func(t *testing.T, pkg string) {
		slug := pkgSlug(pkg)
		if slug == "" {
			t.Fatalf("pkgSlug(%q) returned empty string", pkg)
		}
		if strings.Contains(slug, "/") {
			t.Fatalf("pkgSlug(%q) = %q contains slash", pkg, slug)
		}
		if pkgSlug(pkg) != slug {
			t.Fatalf("pkgSlug(%q) not deterministic", pkg)
		}
	})
}

func FuzzStripExactLine(f *testing.F) {
	f.Add("package p\n\tgoto errorExit\n\tif failed { goto errorExit }\n", "goto errorExit")
	f.Add("line1\nline2\n", "missing")
	f.Add("", "x")

	f.Fuzz(func(t *testing.T, content, needle string) {
		if strings.TrimSpace(needle) == "" || strings.ContainsAny(needle, "\r\n") {
			return
		}
		p := filepath.Join(t.TempDir(), "gen.go")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := stripExactLine(p, needle); err != nil {
			return
		}
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		trimmedNeedle := strings.TrimSpace(needle)
		for _, line := range strings.Split(content, "\n") {
			if strings.TrimSpace(line) != trimmedNeedle && strings.Contains(line, trimmedNeedle) {
				if !strings.Contains(string(got), line) {
					t.Fatalf("stripExactLine removed non-exact line %q for needle %q", line, needle)
				}
			}
		}
	})
}
