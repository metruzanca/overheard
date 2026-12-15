//go:build linux

package overheard

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// processRSSBytes reads VmRSS for pid from /proc. A missing process reports 0.
func processRSSBytes(pid int) int64 {
	f, err := os.Open(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "VmRSS:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kib, err := strconv.ParseInt(fields[1], 10, 64)
				if err == nil {
					return kib << 10
				}
			}
		}
	}
	return 0
}

// setChildMemoryLimit applies a hard address-space backstop before the helper
// execs the decoder. The parent watchdog enforces the RSS limit itself; this
// catches a single runaway allocation between samples. The address-space
// limit leaves room for virtual mappings that are not resident.
func setChildMemoryLimit(limit uint64) error {
	as := limit * 2
	if as < limit {
		as = limit
	}
	rl := syscall.Rlimit{Cur: as, Max: as}
	if err := syscall.Setrlimit(syscall.RLIMIT_AS, &rl); err != nil {
		return fmt.Errorf("set memory limit: %w", err)
	}
	data := syscall.Rlimit{Cur: limit, Max: limit}
	_ = syscall.Setrlimit(syscall.RLIMIT_DATA, &data)
	_ = os.WriteFile("/proc/self/oom_score_adj", []byte("1000"), 0)
	return nil
}

// execLimited is the hidden helper command. It applies rlimits and replaces
// itself with the real program.
func execLimited(program string, args []string, limit uint64) error {
	path, err := exec.LookPath(program)
	if err != nil {
		return err
	}
	if err := setChildMemoryLimit(limit); err != nil {
		return err
	}
	argv := append([]string{path}, args...)
	return syscall.Exec(path, argv, os.Environ())
}
