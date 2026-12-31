package drivercheck

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	goModLineRe  = regexp.MustCompile(`(?m)^\s*(?:require )?(\S+/\S+) v(\S+)`)
	pipReqLineRe = regexp.MustCompile(`(?m)^([A-Za-z0-9_.-]+)==([0-9][^ ;\\\r\n]*)`)
)

func defaultLockPath(root, driver string) (string, error) {
	switch driver {
	case "go":
		return filepath.Join(root, "go", "go.mod"), nil
	case "js":
		return filepath.Join(root, "js", "package-lock.json"), nil
	case "python":
		return filepath.Join(root, "python", "requirements.txt"), nil
	case "java":
		return filepath.Join(root, "java", "pom.xml"), nil
	case "dotnet":
		return filepath.Join(root, "dotnet", "packages.lock.json"), nil
	default:
		return "", fmt.Errorf("unknown driver %q", driver)
	}
}

// ParseLockfile reads the pinned dependency versions for driver from lockPath.
func ParseLockfile(driver, lockPath string) (map[string]string, error) {
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return nil, fmt.Errorf("read lockfile %s: %w", lockPath, err)
	}
	switch driver {
	case "go":
		return parseGoMod(string(data)), nil
	case "js":
		return parsePackageLock(data)
	case "python":
		return parseRequirements(string(data)), nil
	case "java":
		return parseMavenPOM(data)
	case "dotnet":
		return parsePackagesLock(data)
	default:
		return nil, fmt.Errorf("unknown driver %q", driver)
	}
}

func parseGoMod(text string) map[string]string {
	matches := goModLineRe.FindAllStringSubmatch(text, -1)
	pins := make(map[string]string, len(matches))
	for _, m := range matches {
		pins[m[1]] = m[2]
	}
	return pins
}

func parsePackageLock(data []byte) (map[string]string, error) {
	var lock struct {
		Packages map[string]struct {
			Version string `json:"version"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, fmt.Errorf("parse package-lock.json: %w", err)
	}
	pins := make(map[string]string, len(lock.Packages))
	for pkgPath, item := range lock.Packages {
		if pkgPath == "" {
			continue
		}
		pins[strings.TrimPrefix(pkgPath, "node_modules/")] = item.Version
	}
	return pins, nil
}

func parseRequirements(text string) map[string]string {
	matches := pipReqLineRe.FindAllStringSubmatch(text, -1)
	pins := make(map[string]string, len(matches))
	for _, m := range matches {
		pins[m[1]] = m[2]
	}
	return pins
}

func parseMavenPOM(data []byte) (map[string]string, error) {
	var pom struct {
		Dependencies []struct {
			GroupID    string `xml:"groupId"`
			ArtifactID string `xml:"artifactId"`
			Version    string `xml:"version"`
		} `xml:"dependencies>dependency"`
	}
	if err := xml.Unmarshal(data, &pom); err != nil {
		return nil, fmt.Errorf("parse pom.xml: %w", err)
	}
	pins := make(map[string]string, len(pom.Dependencies))
	for _, d := range pom.Dependencies {
		pins[d.GroupID+":"+d.ArtifactID] = d.Version
	}
	return pins, nil
}

func parsePackagesLock(data []byte) (map[string]string, error) {
	var lock struct {
		Dependencies map[string]map[string]struct {
			Resolved string `json:"resolved"`
		} `json:"dependencies"`
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, fmt.Errorf("parse packages.lock.json: %w", err)
	}
	if len(lock.Dependencies) != 1 {
		keys := make([]string, 0, len(lock.Dependencies))
		for k := range lock.Dependencies {
			keys = append(keys, k)
		}
		return nil, fmt.Errorf("expected one target framework in packages.lock.json, got %v", keys)
	}
	for _, pkgs := range lock.Dependencies {
		pins := make(map[string]string, len(pkgs))
		for name, item := range pkgs {
			pins[name] = item.Resolved
		}
		return pins, nil
	}
	return nil, nil
}
