//go:build linux && amd64

package mclock

import (
	"math"
	"os"
	"sync"
	"time"
)

// fallbackEnv names the environment variable that, set to 1, keeps every clock of the process on the system clock.
const fallbackEnv = "MCLOCK_FALLBACK"

var (
	calOnce  sync.Once
	freq     uint64        // counter ticks a second; 0 means the fallback
	calBound float64       // relative error bound the calibration reached
	calTook  time.Duration // time the calibration took
)

func counterValue() uint64                          // implemented in clock_linux_amd64.s
func cpuid(leaf uint32) (eax, ebx, ecx, edx uint32) // implemented in clock_linux_amd64.s

// wallFreq returns the counter's rate in ticks a second, measured at the first call, or 0 for the fallback.
func wallFreq() uint64 {
	calOnce.Do(calibrate)
	return freq
}

// invariantTSC reports whether the CPU's counter runs at one rate in every power state.
func invariantTSC() bool {
	if top, _, _, _ := cpuid(0x80000000); top < 0x80000007 {
		return false
	}
	_, _, _, edx := cpuid(0x80000007)
	return edx&(1<<8) != 0
}

// calibrate measures the counter's rate against the kernel's monotonic clock until the error bound is
// at most 10 ppm or 250 ms have passed, and keeps the fallback when the bound is then above 100 ppm.
func calibrate() {
	if os.Getenv(fallbackEnv) == "1" || !invariantTSC() {
		return
	}
	start := time.Now()
	t0, ns0, w0 := sample(start)
	for {
		time.Sleep(time.Millisecond)
		t1, ns1, w1 := sample(start)
		late := time.Duration(ns1) >= 250*time.Millisecond
		if t1 <= t0 || ns1 <= ns0 {
			if late {
				return
			}
			continue
		}
		// Each end is off by at most half its bracket, so the rate is off by at most this share.
		bound := float64(w0+w1) / 2 / float64(t1-t0)
		if bound > 10e-6 && !late {
			continue
		}
		calBound, calTook = bound, time.Since(start)
		if bound <= 100e-6 {
			freq = uint64(math.Round(float64(t1-t0) * 1e9 / float64(ns1-ns0)))
		}
		return
	}
}

// sample brackets a monotonic clock read with two counter reads, 16 times, and keeps the narrowest bracket.
func sample(start time.Time) (ticks uint64, ns int64, width uint64) {
	width = math.MaxUint64
	for range 16 {
		a := counterValue()
		d := time.Since(start)
		b := counterValue()
		if b-a < width {
			ticks, ns, width = a+(b-a)/2, int64(d), b-a
		}
	}
	return ticks, ns, width
}

// New creates a Clock anchored to the given epoch.
//
// It reads the CPU's counter when the CPU reports an invariant TSC and the counter's rate was measured
// to within 100 ppm at the first New or NewWall of the process; else, or with MCLOCK_FALLBACK=1, it
// falls back to [time.Since] using a re-anchored epoch with a monotonic reading.
func New(epoch time.Time) Clock {
	if wallFreq() == 0 {
		now := time.Now()
		return Clock{
			epoch: now.Add(epoch.Sub(now)),
		}
	}
	a := counterValue()
	elapsed := time.Since(epoch)
	b := counterValue()
	return Clock{
		baseTicks: a + (b-a)/2,
		baseMs:    elapsed.Milliseconds(),
		baseUs:    elapsed.Microseconds(),
	}
}

// Now returns milliseconds elapsed since the epoch.
func (c Clock) Now() int64 {
	if !c.epoch.IsZero() {
		return time.Since(c.epoch).Milliseconds()
	}
	return c.baseMs + ticksToMs(counterValue()-c.baseTicks, freq)
}

// NowMicro returns microseconds elapsed since the epoch.
func (c Clock) NowMicro() int64 {
	if !c.epoch.IsZero() {
		return time.Since(c.epoch).Microseconds()
	}
	return c.baseUs + ticksToUs(counterValue()-c.baseTicks, freq)
}
