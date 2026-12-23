package release

import (
	"fmt"
	"regexp"
	"strconv"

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
