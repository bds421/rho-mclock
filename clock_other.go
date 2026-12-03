//go:build !(darwin && arm64) && !(linux && amd64)

package mclock

import "time"

// New creates a Clock anchored to the given epoch.
func New(epoch time.Time) Clock {
	now := time.Now()
	return Clock{
		epoch: now.Add(epoch.Sub(now)),
	}
}

// Now returns milliseconds elapsed since the epoch.
func (c Clock) Now() int64 {
	return time.Since(c.epoch).Milliseconds()
}

// NowMicro returns microseconds elapsed since the epoch.
func (c Clock) NowMicro() int64 {
	return time.Since(c.epoch).Microseconds()
}

// wallFreq returns 0: a Wall reads the system clock here.
func wallFreq() uint64 { return 0 }

// counterValue is never reached here, as wallFreq returns 0.
func counterValue() uint64 { return 0 }
