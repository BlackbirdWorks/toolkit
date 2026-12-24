//go:build windows

package runner

func freeDiskBytes(string) (uint64, bool) {
	return 0, false
}
