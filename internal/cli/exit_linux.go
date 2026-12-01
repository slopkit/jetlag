//go:build linux

package cli

import (
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// waitForExit blocks until the child with the given pid has exited and is
// waiting to be reaped. It never reaps it, and it is unaffected by ptrace.
//
// That matters: while Jetlag injects into the child through ptrace, a
// wait4/waitid on that child from any thread of this process can consume the
// ptrace stop epochd is waiting for, and Go reports the child as exited when it
// is merely stopped. Jetlag would then exit and leave the child half-patched.
// A pidfd becomes readable only when the process terminates.
func waitForExit(pid int) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		waitForExitByPolling(pid)
		return
	}
	defer unix.Close(fd)
	for {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		_, err := unix.Poll(fds, -1)
		if err == unix.EINTR {
			continue
		}
		return
	}
}

// waitForExitByPolling is the fallback for kernels without pidfd_open
// (before Linux 5.3): it reads the process state until it is a zombie or gone.
func waitForExitByPolling(pid int) {
	path := "/proc/" + strconv.Itoa(pid) + "/stat"
	for {
		raw, err := os.ReadFile(path)
		if err != nil {
			return
		}
		s := string(raw)
		if i := strings.LastIndexByte(s, ')'); i >= 0 && len(s) > i+2 && (s[i+2] == 'Z' || s[i+2] == 'X') {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}
