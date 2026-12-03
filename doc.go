// Package mclock provides a fast monotonic clock with millisecond and
// microsecond resolution.
//
// On darwin/arm64 (Apple Silicon), mclock reads the CNTVCT_EL0 counter
// register directly via a single MRS instruction (~5-8 ns), bypassing
// Go's runtime and libSystem. On linux/amd64 with an invariant TSC, it reads
// the TSC, whose rate it measures once per process. On other platforms, it
// falls back to [time.Since]. [Wall] follows the system's wall clock instead.
//
// Usage:
//
//	clk := mclock.New(epoch)
//	ms := clk.Now()      // milliseconds since epoch
//	us := clk.NowMicro() // microseconds since epoch
//
//	w := mclock.NewWall(time.Unix(0, 0), time.Second)
//	ms = w.Now() // Unix milliseconds, re-read from the system clock every second
package mclock
