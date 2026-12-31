package secretscan_test

import (
	"regexp"
	"testing"

	"github.com/blackbirdworks/toolkit/internal/secretscan"
)

func FuzzValidGoSumLine(f *testing.F) {
	f.Add([]byte("golang.org/x/text v0.3.0 h1:g61tztE5qeGQ89tm6NTjjM9VPIm088od1l6aSorWRWg="))
	f.Add([]byte("example.com/a v1.0.0/go.mod h1:AAAA"))
	f.Add([]byte("bad line"))
	f.Add([]byte("a v1 h1:"))
	f.Add([]byte("a\vv1 h1:AA"))
	f.Add([]byte{})

	wantRe := regexp.MustCompile(`^[^\s]+ v[^\s]+ h1:[A-Za-z0-9+/=]+$`)
	f.Fuzz(func(t *testing.T, line []byte) {
		// Go regexp matches invalid UTF-8 differently from byte scanning on `\s`.
		got := secretscan.ValidGoSumLine(line)
		want := wantRe.Match(line)
		if got != want {
			t.Fatalf("ValidGoSumLine(%q) = %v, regexp = %v", line, got, want)
		}
	})
}
