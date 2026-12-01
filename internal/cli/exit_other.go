//go:build !linux

package cli

import "time"

// waitForExit is only meaningful on Linux, where Jetlag works at all. Elsewhere
// it just waits a moment so the package builds.
func waitForExit(pid int) { time.Sleep(time.Hour) }
