//go:build linux && amd64

package mclock

import (
	"math"
	"math/bits"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// fallbackEnv names the environment variable that, set to 1, keeps every clock of the process on the system clock.
const fallbackEnv = "MCLOCK_FALLBACK"

var (
	calOnce  sync.Once
	freq     uint64        // counter ticks a second; 0 means the fallback
	calBound float64       // relative error bound the calibration reached
	calTook  time.Duration // time the calibration took

	mono      atomic.Pointer[monoAnchor] // the current segment of the map from counter to kernel time
	monoBusy  atomic.Bool                // a goroutine is starting the next segment
	monoBase  time.Time                  // the kernel monotonic time the map counts from
	monoNow   = func() int64 { return int64(time.Since(monoBase)) }
	monoEvery = time.Second // how often the map is corrected against the kernel's clock
)

// monoCap bounds a segment's rate change against the measured rate, as the kernel bounds its own slewing.
const monoCap = 500e-6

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
	monoBase = start
	t0, ns0, w0 := sample(16)
	for {
		time.Sleep(time.Millisecond)
		t1, ns1, w1 := sample(16)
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
			startMono(t0, ns0, t1, ns1, float64(ns1-ns0)/float64(t1-t0))
		}
		return
	}
}

// sample brackets a kernel monotonic clock read with two counter reads, n times, and keeps the narrowest bracket.
func sample(n int) (ticks uint64, ns int64, width uint64) {
	width = math.MaxUint64
	for range n {
		a := counterValue()
		d := monoNow()
		b := counterValue()
		if b-a < width {
			ticks, ns, width = a+(b-a)/2, d, b-a
		}
	}
	return ticks, ns, width
}

// monoAnchor is one segment of the process's map from counter ticks to kernel monotonic nanoseconds.
type monoAnchor struct {
	ticks uint64  // counter at the segment's start
	next  uint64  // counter at which the next correction is due
	ns    int64   // mapped nanoseconds at the segment's start
	mult  uint64  // nanoseconds per tick in this segment, times 2^32
	rate  float64 // measured kernel nanoseconds per tick
	t0    uint64  // counter at the first kernel sample
	k0    int64   // kernel nanoseconds at the first kernel sample
}

// startMono starts the map at (t1, k1) with the given rate, measuring later rates from (t0, k0).
func startMono(t0 uint64, k0 int64, t1 uint64, k1 int64, rate float64) {
	mono.Store(&monoAnchor{ticks: t1, next: t1 + uint64(float64(monoEvery)/rate), ns: k1,
		mult: uint64(rate * (1 << 32)), rate: rate, t0: t0, k0: k0})
}

// at returns the map's reading at counter t: the segment's rate up to its end, the measured rate after it.
func (a *monoAnchor) at(t uint64) int64 {
	if t <= a.ticks {
		return a.ns
	}
	end := min(t, a.next)
	hi, lo := bits.Mul64(end-a.ticks, a.mult)
	ns := a.ns + int64(hi<<32|lo>>32) // #nosec G115 — below 2^63 ns for any delta under 290 years
	if t > end {
		ns += int64(float64(t-end) * a.rate)
	}
	return ns
}

// successor starts a segment at a fresh kernel sample, from this segment's reading there, with a rate that
// meets the kernel's time one interval later, changed by at most monoCap against the measured rate.
func (a *monoAnchor) successor() *monoAnchor {
	tk, kk, _ := sample(4)
	cur := a.at(tk)
	rate := a.rate
	if tk > a.t0 && kk > a.k0 {
		rate = float64(kk-a.k0) / float64(tk-a.t0)
	}
	tilt := max(-monoCap, min(monoCap, float64(kk-cur)/float64(monoEvery)))
	return &monoAnchor{ticks: max(tk, a.ticks), next: max(tk, a.ticks) + uint64(float64(monoEvery)/rate), ns: cur,
		mult: uint64(rate * (1 + tilt) * (1 << 32)), rate: rate, t0: a.t0, k0: a.k0}
}

// monoNanos returns the map's reading now; the first reader after a segment's end starts the next one.
func monoNanos() int64 {
	a := mono.Load()
	if a == nil {
		return 0
	}
	t := counterValue()
	if t >= a.next {
		if monoBusy.CompareAndSwap(false, true) {
			if mono.Load() == a {
				mono.Store(a.successor())
			}
			monoBusy.Store(false)
		}
		if n := mono.Load(); n != a {
			a, t = n, counterValue()
		} else {
			t = a.next // another goroutine is starting the next segment: read at this one's end
		}
	}
	t = max(t, a.ticks)
	hi, lo := bits.Mul64(t-a.ticks, a.mult)
	return a.ns + int64(hi<<32|lo>>32) // #nosec G115 — below 2^63 ns for any delta under 290 years
}

// New creates a Clock anchored to the given epoch.
//
// It reads the CPU's counter when the CPU reports an invariant TSC and the counter's rate was measured
// to within 100 ppm at the first New or NewWall of the process; else, or with MCLOCK_FALLBACK=1, it
// falls back to [time.Since] using a re-anchored epoch with a monotonic reading.
//
// The counter is read through one map per process to the kernel's monotonic clock, which the first
// reader after each second corrects by changing the rate, never by a step, so the clock stays within
// ε·1s + w/2 of [time.Since] for any uptime: ε is the rate estimate's error (at most the calibration's
// bound), w the width of the counter bracket around a kernel read. A second without reads adds ε per
// second of it to the first reading after, which corrections then remove at up to 500 µs a second.
func New(epoch time.Time) Clock {
	if wallFreq() == 0 {
		now := time.Now()
		return Clock{
			epoch: now.Add(epoch.Sub(now)),
		}
	}
	a := monoNanos()
	elapsed := time.Since(epoch)
	b := monoNanos()
	return Clock{offset: int64(elapsed) - a - (b-a)/2}
}

// Now returns milliseconds elapsed since the epoch.
func (c Clock) Now() int64 {
	if !c.epoch.IsZero() {
		return time.Since(c.epoch).Milliseconds()
	}
	return (c.offset + monoNanos()) / 1e6
}

// NowMicro returns microseconds elapsed since the epoch.
func (c Clock) NowMicro() int64 {
	if !c.epoch.IsZero() {
		return time.Since(c.epoch).Microseconds()
	}
	return (c.offset + monoNanos()) / 1e3
}
