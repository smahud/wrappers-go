package soak

import (
	"os"
	"runtime"
)

// countFDs attempts to count open file descriptors
func countFDs() int {
	// Try to read from /proc/self/fd
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return 0
	}
	return len(entries)
}

// readMemStats reads current memory stats
func readMemStats() runtime.MemStats {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m
}