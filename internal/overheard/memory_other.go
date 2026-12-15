//go:build !linux

package overheard

import "fmt"

// processRSSBytes is unavailable outside Linux. The memory watchdog is a
// no-op there; Overheard only captures audio on Linux.
func processRSSBytes(pid int) int64 { return 0 }

func execLimited(program string, args []string, limit uint64) error {
	return fmt.Errorf("memory limits are only supported on Linux")
}
