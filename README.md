# mclock

Fast monotonic clock for Go with millisecond and microsecond resolution.

On darwin/arm64 (Apple Silicon), reads the `CNTVCT_EL0` counter register directly via a single `MRS` instruction (~1.8 ns), bypassing Go's runtime and libSystem. On linux/amd64 with an invariant TSC, reads the TSC (~15 ns), where the system clock can cost microseconds. Falls back to `time.Since` on all other platforms.

`Wall` is a clock that follows the system's wall clock, for instants compared with other hosts' clocks: it reads the counter and re-reads the system clock at an interval the caller gives.

## Install

```sh
go get github.com/bds421/rho-mclock
```

## Quick Start

```go
import "github.com/bds421/rho-mclock"

epoch := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
clk := mclock.New(epoch)
ms := clk.Now()      // milliseconds since epoch
us := clk.NowMicro() // microseconds since epoch

w := mclock.NewWall(time.Unix(0, 0), time.Second)
unixMs := w.Now() // follows the system clock, re-read every second
```

## How It Works

**darwin/arm64 fast path:**
1. `New()`: reads `CNTVCT_EL0`, stores as base ticks. Samples `time.Since(epoch)` once for base milliseconds and microseconds.
2. `Now()`: reads `CNTVCT_EL0`, subtracts base ticks, converts to milliseconds using exact quotient+remainder arithmetic, adds base milliseconds.
3. `NowMicro()`: same as `Now()` but converts to microseconds.
4. The counter frequency is read once at init from `CNTFRQ_EL0` (24 MHz on Apple Silicon). Conversion uses `delta/freq*scale + delta%freq*scale/freq` to avoid the drift that integer-truncated divisors introduce on frequencies that are not exact multiples of 1000.

**linux/amd64 fast path:**
1. Taken only when the CPU reports an invariant TSC (CPUID leaf `0x80000007`, EDX bit 8), which runs at one rate in every power state and on every core.
2. The TSC's rate is not reported by every CPU (AMD does not), so it is measured once per process, at the first `New` or `NewWall`: TSC reads bracket a read of the kernel's monotonic clock, the narrowest of 16 brackets is kept at each end, and the window grows by 1 ms steps until the rate's error bound is at most 10 ppm or 250 ms have passed. A bound still above 100 ppm then keeps the fallback. On a host whose kernel clock source is TSC this took 3 ms and reached 9.3 ppm; on one whose clock source is HPET, where one clock read costs about 1 µs, the window is expected to grow to about 100 ms (an estimate from that cost, not yet measured).
3. `New()` reads the TSC on both sides of `time.Since(epoch)`; `Now()` and `NowMicro()` convert the TSC delta as on darwin. The read is `LFENCE; RDTSC`, ordered after earlier loads as the kernel orders its own reads, so a clock never steps back, also across goroutines and cores.
4. A process that never makes a clock pays nothing.

**Forced fallback:** `MCLOCK_FALLBACK=1` in the environment keeps every clock of the process on the system clock. A virtual machine may emulate the TSC or change its rate on migration; set it there. The variable is read once, at the first clock.

**Wall:**
- `NewWall(epoch, every)` reads the system clock once and pairs it with a TSC reading. `Now()` and `NowMicro()` add the TSC delta since that pair. The first read after `every` has passed re-reads the system clock; concurrent readers keep the old pair meanwhile.
- It stays within a few microseconds of the system clock and follows a correction of the system clock (an NTP step, a manual set) at the next re-reading, so it may step, also back. A caller that needs order keeps its own floor.
- On the fallback, on platforms other than linux/amd64, and with `every <= 0`, it reads `time.Now()` on every call.
- It holds one pointer to a 24-byte pair, replaced once per interval; it is safe for concurrent use and must not be copied.

**Fallback path:**
- Used on all platforms other than darwin/arm64 and linux/amd64, on darwin/arm64 if `CNTFRQ_EL0` returns 0, and on linux/amd64 without an invariant TSC, after a failed calibration or with `MCLOCK_FALLBACK=1`.
- `New()` re-anchors the epoch with a monotonic reading from `time.Now()`.
- `Now()` uses `time.Since(epoch).Milliseconds()` directly.
- `NowMicro()` uses `time.Since(epoch).Microseconds()` directly.

## Performance

Results are environment-specific. MacBook Pro M4 Max, Go 1.26.1, darwin/arm64:

| Benchmark | ns/op | vs stdlib |
|---|---|---|
| `mclock.Now()` | 1.76 | **6.7x faster** |
| `time.Since().Milliseconds()` | 11.94 | baseline |

Zero allocations for both.

linux/amd64, Go 1.26, a 16-core desktop CPU with an invariant TSC, kernel clock source TSC (ns a call):

| Benchmark | fast path | `MCLOCK_FALLBACK=1` |
|---|---|---|
| `mclock.Now()` | 17.0 | 19.2 |
| `Wall.Now()` | 15.3 | 34.1 |
| `time.Since().Milliseconds()` | 18.7 | |
| `time.Now().UnixMilli()` | 33.8 | |

On a host of the same CPU whose kernel clock source is HPET, `time.Now` costs about 2,080 ns and `time.Since` about 1,070 ns a call, while one TSC read costs about 7 ns: there the fast path is what the counter read costs.

## Requirements

- Go 1.26.1+
- Fast path requires darwin/arm64 (Apple Silicon) or linux/amd64 with an invariant TSC. Linux arm64 is not built (it waits for an ARM host to run it on); it and all other platforms use the fallback path. `Wall` reads the counter on linux/amd64 only.
- The fast path reads `CNTVCT_EL0` directly; VMs or environments that trap this register will get the fallback path automatically.

## Testing

```sh
make all          # vet + race tests + benchmarks
make test-race    # tests with race detector
make bench        # benchmarks only
```

## Contributing

See [CONTRIBUTORS](CONTRIBUTORS) for the list of contributors.

## License

Apache-2.0 -- see [LICENSE](LICENSE).
