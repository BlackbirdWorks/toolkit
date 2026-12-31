package golden

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func FuzzMatchSingleStar(f *testing.F) {
	f.Add("fixtures/g00/*.json", "fixtures/g00/case1.json")
	f.Add("fixtures/*/*.json", "fixtures/a/b.json")
	f.Add("a*b*c", "axbyc")
	f.Add("a*b", "a/b")
	f.Add("*", "abc")
	f.Add("*", "a/b")
	f.Add("", "")
	f.Add("literal.txt", "literal.txt")

	f.Fuzz(func(t *testing.T, glob, name string) {
		if strings.Contains(glob, "**") || !utf8.ValidString(glob) || !utf8.ValidString(name) {
			return
		}
		got := matchSingleStar(glob, name)
		want := pattern(glob).MatchString(name)
		if got != want {
			t.Fatalf("matchSingleStar(%q, %q) = %v, regexp = %v", glob, name, got, want)
		}
	})
}
