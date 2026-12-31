package bench

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

func readLoadAvg(procRoot string) (string, error) {
	data, err := os.ReadFile(filepath.Join(procRoot, "loadavg"))
	if err != nil {
		return "", fmt.Errorf("read loadavg: %w", err)
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return "", fmt.Errorf("empty loadavg in %s", procRoot)
	}
	return fields[0], nil
}

func readCPUSeconds(procRoot string, pid int, clkTck float64) (float64, error) {
	path := filepath.Join(procRoot, strconv.Itoa(pid), "stat")
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", path, err)
	}
	text := string(data)
	idx := strings.LastIndex(text, ")")
	if idx < 0 {
		return 0, fmt.Errorf("malformed stat file %s", path)
	}
	fields := strings.Fields(text[idx+1:])
	if len(fields) < 13 {
		return 0, fmt.Errorf("short stat file %s", path)
	}
	utime, err := strconv.ParseInt(fields[11], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse utime in %s: %w", path, err)
	}
	stime, err := strconv.ParseInt(fields[12], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse stime in %s: %w", path, err)
	}
	return float64(utime+stime) / clkTck, nil
}

func readRSSMiB(procRoot string, pid int) (vmRSS, vmHWM float64, err error) {
	path := filepath.Join(procRoot, strconv.Itoa(pid), "status")
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, fmt.Errorf("read %s: %w", path, err)
	}
	text := string(data)
	vmRSS, err = parseStatusKiB(text, "VmRSS", path)
	if err != nil {
		return 0, 0, err
	}
	vmHWM, err = parseStatusKiB(text, "VmHWM", path)
	if err != nil {
		return 0, 0, err
	}
	return vmRSS, vmHWM, nil
}

func parseStatusKiB(text, key, path string) (float64, error) {
	re := regexp.MustCompile(key + `:\s+(\d+)`)
	m := re.FindStringSubmatch(text)
	if len(m) < 2 {
		return 0, fmt.Errorf("missing %s in %s", key, path)
	}
	kb, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse %s in %s: %w", key, path, err)
	}
	return float64(kb) / 1024.0, nil
}
