//go:build windows

package cache

func freeDiskBytes(_ string) (uint64, bool) {
	return 0, false
}
