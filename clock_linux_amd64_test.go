//go:build linux && amd64

package mclock

import (
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// needFast skips a test that needs the counter, saying why, so a skip is not read as a pass.
func needFast(t *testing.T) {
	t.Helper()
	if wallFreq() == 0 {
		t.Skip("SKIPPED, NOT PASSED: no fast path here (no invariant TSC, failed calibration or " + fallbackEnv + "=1)")
	}
}

func TestCalibration(t *testing.T) {
	needFast(t)
	t.Logf("TSC %.6f MHz, calibrated in %v, error bound %.2f ppm", float64(freq)/1e6, calTook, calBound*1e6)
	if calBound > 10e-6 && calTook < 250*time.Millisecond {
		t.Fatalf("calibration stopped at %.2f ppm after %v, before the 10 ppm target or the 250 ms limit", calBound*1e6, calTook)
	}
}

func TestFastPathFollowsTheKernelClock(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping the 3 s agreement test in short mode")
	}
	needFast(t)
	// The stated bound with the calibration's rate error, plus 5 µs for the time.Since read and truncation.
	bound := int64(calBound*float64(monoEvery.Microseconds())) + 5
	epoch := time.Now().Add(-time.Hour)
	clk := New(epoch)
	worst := int64(0)
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		diff := clk.NowMicro() - time.Since(epoch).Microseconds()
		worst = max(worst, diff, -diff)
		if diff < -bound || diff > bound {
			t.Fatalf("NowMicro is %d µs off time.Since, want within %d", diff, bound)
		}
	}
	t.Logf("worst difference to time.Since over 3 s: %d µs, bound %d µs", worst, bound)
}

// withReference runs f with the kernel's clock replaced by ref of the nanoseconds the counter gives at its
// calibrated rate, and corrections every interval, then restarts the real mapping.
func withReference(t *testing.T, ref func(ns float64) int64, every time.Duration, f func()) {
	t.Helper()
	needFast(t)
	savedNow, savedEvery := monoNow, monoEvery
	defer func() {
		monoNow, monoEvery = savedNow, savedEvery
		tk, kk, _ := sample(16)
		startMono(tk, kk, tk, kk, 1e9/float64(freq))
	}()
	start, nsPerTick := counterValue(), 1e9/float64(freq)
	monoNow = func() int64 { return ref(float64(counterValue()-start) * nsPerTick) }
	monoEvery = every
	tk, kk, _ := sample(16)
	startMono(tk, kk, tk, kk, nsPerTick)
	f()
}

func TestClockMeetsAReferenceOff100ppm(t *testing.T) {
	const every = 10 * time.Millisecond
	withReference(t, func(ns float64) int64 { return int64(ns * (1 + 100e-6)) }, every, func() {
		clk := New(time.Now().Add(-time.Hour))
		c0, r0 := clk.NowMicro(), monoNow()
		for range 30 {
			time.Sleep(every)
			clk.NowMicro()
		}
		off := (clk.NowMicro() - c0) - (monoNow()-r0)/1000
		// The bound: the 100 ppm rate error over one interval, plus 2 µs for the bracket and truncation.
		bound := int64(100e-6*float64(every.Microseconds())) + 2
		if off < -bound || off > bound {
			t.Fatalf("after 30 intervals the clock is %d µs off its reference, want within %d", off, bound)
		}
		t.Logf("after 30 intervals of %v against a reference 100 ppm fast: %d µs off, bound %d µs", every, off, bound)
	})
}

func TestNeverStepsBackAcrossCorrections(t *testing.T) {
	// A reference that jumps 1 ms forward and back every 20 ms: the clock may only follow it at the rate cap.
	jumpy := func(ns float64) int64 { return int64(ns) + int64(ns/20e6)%2*1e6 }
	withReference(t, jumpy, time.Millisecond, func() {
		clk := New(time.Now().Add(-time.Hour))
		var seen atomic.Int64
		var wg sync.WaitGroup
		end := time.Now().Add(200 * time.Millisecond)
		for g := range 32 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c := &clk
				if g%2 == 1 {
					cp := clk
					c = &cp
				}
				for time.Now().Before(end) {
					before := seen.Load()
					v := c.NowMicro()
					if v < before {
						t.Errorf("NowMicro %d is below %d, read earlier by another goroutine", v, before)
						return
					}
					for cur := seen.Load(); v > cur && !seen.CompareAndSwap(cur, v); cur = seen.Load() {
					}
				}
			}()
		}
		wg.Wait()
	})
}

func TestNeverStepsBackAcrossGoroutines(t *testing.T) {
	needFast(t)
	clk := New(time.Now().Add(-time.Hour))
	var seen atomic.Int64
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100_000 {
				before := seen.Load()
				v := clk.NowMicro()
				if v < before {
					t.Errorf("NowMicro %d is below %d, read earlier by another goroutine", v, before)
					return
				}
				for cur := seen.Load(); v > cur && !seen.CompareAndSwap(cur, v); cur = seen.Load() {
				}
			}
		}()
	}
	wg.Wait()
}

func TestNeverStepsBackAcrossCores(t *testing.T) {
	needFast(t)
	clk := New(time.Now().Add(-time.Hour))
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var all [16]uint64
	if _, _, e := syscall.RawSyscall(syscall.SYS_SCHED_GETAFFINITY, 0, unsafe.Sizeof(all), uintptr(unsafe.Pointer(&all))); e != 0 {
		t.Fatalf("sched_getaffinity: %v", e)
	}
	defer syscall.RawSyscall(syscall.SYS_SCHED_SETAFFINITY, 0, unsafe.Sizeof(all), uintptr(unsafe.Pointer(&all)))
	var cores []int
	for c := range len(all) * 64 {
		if all[c/64]&(1<<(c%64)) != 0 {
			cores = append(cores, c)
		}
	}
	var lastTicks uint64
	lastUs := clk.NowMicro()
	reads := 0
	for range 3000 {
		for _, c := range cores {
			var mask [16]uint64
			mask[c/64] = 1 << (c % 64)
			if _, _, e := syscall.RawSyscall(syscall.SYS_SCHED_SETAFFINITY, 0, unsafe.Sizeof(mask), uintptr(unsafe.Pointer(&mask))); e != 0 {
				t.Fatalf("cannot pin to core %d: %v", c, e)
			}
			ticks, us := counterValue(), clk.NowMicro()
			reads++
			if ticks < lastTicks || us < lastUs {
				t.Fatalf("on core %d the counter read %d after %d and the clock %d µs after %d", c, ticks, lastTicks, us, lastUs)
			}
			lastTicks, lastUs = ticks, us
		}
	}
	t.Logf("one thread on %d cores in turn, %d reads, none went back", len(cores), reads)
}

func TestForcedFallback(t *testing.T) {
	saved := wallFreq()
	defer func() {
		calOnce = sync.Once{}
		calOnce.Do(func() {})
		freq = saved
	}()
	t.Setenv(fallbackEnv, "1")
	calOnce, freq = sync.Once{}, 0

	epoch := time.Now().Add(-time.Hour)
	clk := New(epoch)
	w := NewWall(time.Unix(0, 0), time.Second)
	for range 1000 {
		lo := time.Since(epoch).Microseconds()
		us := clk.NowMicro()
		hi := time.Since(epoch).Microseconds()
		if us < lo || us > hi {
			t.Fatalf("forced fallback: NowMicro %d outside the time.Since reads %d..%d around it", us, lo, hi)
		}
		lo = time.Now().UnixMicro()
		us = w.NowMicro()
		hi = time.Now().UnixMicro()
		if us < lo || us > hi {
			t.Fatalf("forced fallback: Wall.NowMicro %d outside the time.Now reads %d..%d around it", us, lo, hi)
		}
	}
}

func BenchmarkCounter(b *testing.B) {
	var s uint64
	for b.Loop() {
		s += counterValue()
	}
	sink = int64(s)
}
