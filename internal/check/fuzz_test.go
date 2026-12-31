package check

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

func FuzzIsHexOfLen(f *testing.F) {
	f.Add(strings.Repeat("a", 40), uint8(0))
	f.Add(strings.Repeat("0123456789abcdefABCDEF", 2)[:40], uint8(0))
	f.Add(strings.Repeat("F", 64), uint8(1))
	f.Add("not-hex", uint8(0))
	f.Add("", uint8(1))

	re40 := regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	re64 := regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	f.Fuzz(func(t *testing.T, s string, mode uint8) {
		wantLen := 40
		re := re40
		if mode&1 == 1 {
			wantLen = 64
			re = re64
		}
		got := isHexOfLen(s, wantLen)
		want := re.MatchString(s)
		if got != want {
			t.Fatalf("isHexOfLen(%q, %d) = %v, regexp = %v", s, wantLen, got, want)
		}
	})
}

func FuzzNormalizeSARIF(f *testing.F) {
	f.Add([]byte(`{"runs":[{"results":[{"ruleId":"GO-1","locations":[]}]}]}`))
	f.Add([]byte(`{"runs":[{"results":[{"ruleId":"GO-1","stacks":[{"frames":[]}]}]}]}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`invalid json`))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, raw []byte) {
		out, err := NormalizeSARIF(raw, "go.mod", 1)
		if err != nil {
			return
		}
		if !json.Valid(out) {
			t.Fatalf("NormalizeSARIF returned invalid JSON: %q", string(out))
		}
	})
}
