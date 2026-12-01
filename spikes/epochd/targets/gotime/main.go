// Command gotime is the J1 spike target: a tiny static Go binary that prints
// the wall clock and a monotonic reading in a loop, so a Clock Shift (and the
// lack of a Monotonic Shift) can be seen from outside.
//
// Output: "<pid> go <wall unix ms> <monotonic ms since start>".
package main

import (
	"fmt"
	"os"
	"time"
)

func main() {
	start := time.Now()
	for {
		fmt.Printf("%d go %d %d\n", os.Getpid(), time.Now().UnixMilli(), time.Since(start).Milliseconds())
		time.Sleep(100 * time.Millisecond)
	}
}
