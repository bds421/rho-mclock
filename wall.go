package mclock

import (
	"math"
	"math/bits"
	"sync/atomic"
	"time"
)

// wallNow is the system clock a Wall follows.
var wallNow = time.Now

// Wall is a clock that follows the system's wall clock, for instants compared with other hosts' clocks.
//
// Where [New] reads the CPU's counter on linux/amd64, Wall reads it too and re-reads the system clock
// once per interval given to [NewWall]: it stays within a few microseconds of the system clock and
// follows a correction of the system clock at the next re-reading. Unlike [Clock] it may therefore
// step, also back, by the correction or by a few microseconds at a re-reading. Elsewhere, and when
// the interval is not positive, it reads the system clock on every call. A Wall is safe for
// concurrent use and must not be copied.
type Wall struct {
	epochNs int64
	every   uint64 // re-reading interval in counter ticks
	mult    uint64 // nanoseconds per counter tick, times 2^32
	cur     atomic.Pointer[anchor]
	busy    atomic.Bool
}

// anchor pairs a counter reading with the system clock read at the same moment.
type anchor struct {
	ticks uint64 // counter at the system clock read
	next  uint64 // counter at which the next re-reading is due
	ns    int64  // system clock in nanoseconds since the epoch
}

// NewWall returns a Wall giving the time since epoch that re-reads the system clock every interval.
func NewWall(epoch time.Time, every time.Duration) *Wall {
	w := &Wall{epochNs: epoch.UnixNano()}
	f := wallFreq()
	if f == 0 || every <= 0 {
		return w
	}
	w.every = uint64(min(every.Seconds()*float64(f), math.MaxInt64))
	w.mult = (1e9 << 32) / f
	w.reanchor(nil)
	return w
}

// Now returns milliseconds since the epoch.
func (w *Wall) Now() int64 { return w.nanos() / 1e6 }

// NowMicro returns microseconds since the epoch.
func (w *Wall) NowMicro() int64 { return w.nanos() / 1e3 }

// nanos returns nanoseconds since the epoch from the counter and the latest anchor.
func (w *Wall) nanos() int64 {
	a := w.cur.Load()
	if a == nil {
		return wallNow().UnixNano() - w.epochNs
	}
	t := counterValue()
	if t >= a.next {
		a = w.reanchor(a)
		t = counterValue()
	}
	t = max(t, a.ticks)
	hi, lo := bits.Mul64(t-a.ticks, w.mult)
	return a.ns + int64(hi<<32|lo>>32) // #nosec G115 — below 2^63 ns for any delta under 290 years
}

// reanchor reads the system clock into a new anchor unless another goroutine is doing so, and
// returns the anchor to use.
func (w *Wall) reanchor(old *anchor) *anchor {
	if !w.busy.CompareAndSwap(false, true) {
		return w.cur.Load()
	}
	defer w.busy.Store(false)
	if cur := w.cur.Load(); cur != old {
		return cur
	}
	b := counterValue()
	ns := wallNow().UnixNano() - w.epochNs
	e := counterValue()
	t := b + (e-b)/2
	a := &anchor{ticks: t, next: t + w.every, ns: ns}
	w.cur.Store(a)
	return a
}
