package release

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/mod/semver"
)

var (
	stableSemverRe = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	preSemverRe    = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-(alpha|beta|rc)\.([0-9]+)$`)
	anyPreRe       = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-[0-9A-Za-z.-]+$`)
	shaDigestRe    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	gitSHARe       = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

// Semver holds a parsed vMAJOR.MINOR.PATCH[-alpha|beta|rc.N] version.
type Semver struct {
	Major    int
	Minor    int
	Patch    int
	PreLabel string
	PreNum   int
	HasPre   bool
}

// ParseStable parses a strict vMAJOR.MINOR.PATCH tag (no leading zeros).
func ParseStable(tag string) (Semver, bool) {
	m := stableSemverRe.FindStringSubmatch(tag)
	if m == nil {
		return Semver{}, false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	patch, _ := strconv.Atoi(m[3])
	return Semver{Major: major, Minor: minor, Patch: patch}, true
}

// ParseRelease parses a strict vMAJOR.MINOR.PATCH or -(alpha|beta|rc).N tag.
func ParseRelease(tag string) (Semver, bool) {
	if sv, ok := ParseStable(tag); ok {
		return sv, true
	}
	m := preSemverRe.FindStringSubmatch(tag)
	if m == nil {
		return Semver{}, false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	patch, _ := strconv.Atoi(m[3])
	preNum, _ := strconv.Atoi(m[5])
	return Semver{
		Major:    major,
		Minor:    minor,
		Patch:    patch,
		PreLabel: m[4],
		PreNum:   preNum,
		HasPre:   true,
	}, true
}

// String formats the version with a leading v.
func (s Semver) String() string {
	base := fmt.Sprintf("v%d.%d.%d", s.Major, s.Minor, s.Patch)
	if !s.HasPre {
		return base
	}
	return fmt.Sprintf("%s-%s.%d", base, s.PreLabel, s.PreNum)
}

// Compare compares two versions numerically using golang.org/x/mod/semver.Compare.
func Compare(a, b Semver) int {
	return semver.Compare(a.String(), b.String())
}

// Bump returns the next stable version for bump ("patch", "minor", or "major").
func (s Semver) Bump(bump string) (Semver, error) {
	switch bump {
	case "major":
		return Semver{Major: s.Major + 1, Minor: 0, Patch: 0}, nil
	case "minor":
		return Semver{Major: s.Major, Minor: s.Minor + 1, Patch: 0}, nil
	case "patch":
		return Semver{Major: s.Major, Minor: s.Minor, Patch: s.Patch + 1}, nil
	default:
		return Semver{}, fmt.Errorf("unknown bump %q", bump)
	}
}

func parseAnyPrereleaseBase(tag string) (Semver, bool) {
	m := anyPreRe.FindStringSubmatch(tag)
	if m == nil {
		return Semver{}, false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	patch, _ := strconv.Atoi(m[3])
	return Semver{Major: major, Minor: minor, Patch: patch}, true
}

// BumpMapped returns the next stable version using an explicit bump-name to segment mapping.
func (s Semver) BumpMapped(bump string, mapping map[string]string) (Semver, error) {
	seg := bump
	if mapped, ok := mapping[bump]; ok {
		seg = mapped
	}
	return s.Bump(seg)
}

// ReserveRange matches a single version, a wildcard minor/patch pattern (e.g. v1.0.x or v1.0.*),
// or an inclusive version range (e.g. v1.0.0-v1.0.18).
type ReserveRange struct {
	raw        string
	exact      *Semver
	hasMin     bool
	min        Semver
	hasMax     bool
	max        Semver
	majorOnly  *int
	majorMinor *[2]int
}

// ParseReserveRange parses a reserved version range specification.
func ParseReserveRange(spec string) (ReserveRange, error) {
	s := strings.TrimSpace(spec)
	if s == "" {
		return ReserveRange{}, errors.New("empty reserve range")
	}
	rr := ReserveRange{raw: s}

	if left, right, ok := strings.Cut(s, "-"); ok {
		lo, okLo := ParseStable(strings.TrimSpace(left))
		hi, okHi := ParseStable(strings.TrimSpace(right))
		if !okLo || !okHi || Compare(lo, hi) > 0 {
			return ReserveRange{}, fmt.Errorf("invalid reserve range %q", spec)
		}
		rr.hasMin, rr.min = true, lo
		rr.hasMax, rr.max = true, hi
		return rr, nil
	}

	if sv, ok := ParseStable(s); ok {
		rr.exact = &sv
		return rr, nil
	}

	trimmed := strings.TrimPrefix(s, "v")
	parts := strings.Split(trimmed, ".")
	if len(parts) == 3 && (parts[2] == "x" || parts[2] == "*") {
		maj, errMaj := strconv.Atoi(parts[0])
		minV, errMin := strconv.Atoi(parts[1])
		if errMaj == nil && errMin == nil && maj >= 0 && minV >= 0 {
			pair := [2]int{maj, minV}
			rr.majorMinor = &pair
			return rr, nil
		}
	}
	if len(parts) == 3 && (parts[1] == "x" || parts[1] == "*") && (parts[2] == "x" || parts[2] == "*") {
		maj, errMaj := strconv.Atoi(parts[0])
		if errMaj == nil && maj >= 0 {
			rr.majorOnly = &maj
			return rr, nil
		}
	}
	return ReserveRange{}, fmt.Errorf("invalid reserve range %q (want v1.0.x, v1.0.0, or v1.0.0-v1.0.18)", spec)
}

// Matches reports whether sv falls inside the reserved range.
func (r ReserveRange) Matches(sv Semver) bool {
	base := Semver{Major: sv.Major, Minor: sv.Minor, Patch: sv.Patch}
	if r.exact != nil {
		return Compare(base, *r.exact) == 0
	}
	if r.majorMinor != nil {
		return base.Major == r.majorMinor[0] && base.Minor == r.majorMinor[1]
	}
	if r.majorOnly != nil {
		return base.Major == *r.majorOnly
	}
	if r.hasMin && Compare(base, r.min) < 0 {
		return false
	}
	if r.hasMax && Compare(base, r.max) > 0 {
		return false
	}
	return r.hasMin || r.hasMax
}
