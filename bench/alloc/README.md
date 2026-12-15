# Allocator slow paths on general workloads

`alloc` runs ordinary allocation-heavy programs and prints what an allocator
change has to be judged on: user and system CPU, minor page faults, mean and
peak RSS, and GC counts. It is the harness behind the investigation in
[#194](https://github.com/lsegal/forgo/issues/194), which asked how often
code leaves the size-specialized malloc fast path and what the slow paths
cost, without tuning anything for the nogc/gc benchmarks.

```bash
cd bench
forgo build -o /tmp/alloc ./alloc
/tmp/alloc -w json -n 6                       # json, typecheck or text
/tmp/alloc -w typecheck -n 2 -cpuprofile /tmp/tc.prof
GOEXPERIMENT=runtimefreegc forgo build -o /tmp/alloc-freegc ./alloc
```

Mean RSS is sampled from `/proc/self/statm`, so it is only printed on Linux;
elsewhere use `maxrss`.

| Workload    | What it does                                                         | Heap shape                                     |
| ----------- | -------------------------------------------------------------------- | ---------------------------------------------- |
| `typecheck` | parses and type-checks seven std packages from source with go/types  | compiler-like, steady, ~90 MiB peak             |
| `json`      | builds a 20k-node record tree, marshals it, unmarshals it twice      | swings between ~4 and ~40 MiB every GC cycle    |
| `text`      | word-counts the std sources into a map, rewriting each line          | short strings and map growth, ~100 MiB peak     |

None of them are the nogc benchmarks, and none of the conclusions below rely
on benchmark node sizes or process lifetime.

## Method

- Linux numbers come from linux/arm64 in Docker (8 CPUs, 4 KiB pages), the
  OS the published benchmark runs on. macOS numbers come from darwin/arm64.
  Both hosts were shared with other heavy jobs, so wall and CPU times are
  noisy; decisions rest on fault counts, byte counts, instruction counts
  (`/usr/bin/time -l` on macOS) and repeated interleaved runs, not on single
  timings.
- CPU profiles were split by runtime function: `(*mcache).refill` and what
  it calls for refill, `memclrNoHeapPointers` by caller for zeroing,
  `bgscavenge`, `madvise` and the page faults taken on first touch of a span
  for scavenging.
- Scavenger and size-class questions needed numbers the runtime does not
  export, so a throwaway diagnostic patch (not committed) added counters
  for: every `sysUsed` in `(*mheap).allocSpan` (calls, span bytes,
  previously-released bytes), the requested size of every `mallocgc` call
  (to compute rounding waste per size class), an environment switch that
  disables the gcPercent scavenging goal, and one that holds the retained
  goal at its maximum over a recent time window.

## Findings

### 1. Span refill: small, and mostly page faults from scavenging

Linux CPU profile, share of all samples:

| Workload  | `refill` (cum) | of which `mcentral.grow` | `lock2` | malloc fast path (flat) |
| --------- | -------------- | ------------------------ | ------- | ----------------------- |
| json      | 5.5%           | 4.2%                     | 0.2%    | 7.4%                    |
| text      | 2.4%           | 1.6%                     | 0.1%    | 4.8%                    |
| typecheck | 3.2%           | 1.7%                     | 0.2%    | 4.7%                    |

Most of `refill` is `mcentral.grow` getting a fresh span from the heap and
`initHeapBits` touching it, and that touch is where the page faults on
previously released memory land (see 3). With the gcPercent scavenging goal
disabled, `refill` in json falls from 5.2% to 3.6% and `initHeapBits` from
2.1% to 0.2%. The mcentral lock is not contended (`lock2` ≤ 0.2%).

**Dropped: more than one cached span per class, or batched refill.** Each
span still has to be swept and initialized whichever P caches it, so caching
more spans per P moves the same work earlier and adds up to one span per
size class per P of footprint (68 classes × 2 noscan/scan × GOMAXPROCS × at
least 8 KiB, so ≥ 8.5 MiB at GOMAXPROCS=8) without removing work. The part
of refill that is avoidable is the page faults, which come from the
scavenger, not from refill frequency.

### 2. Zeroing: small; RuntimeFreegc shows no general win

`memclrNoHeapPointers` is 0.9–3.1% of Linux CPU. By caller:

- json: 76% `initHeapBits` (first touch of a fresh span, i.e. page faults
  again), 18% `growslice`.
- typecheck: 27% `growslice` (clearing the new tail, which the language
  requires), 38% small mallocs re-zeroing reused spans, 18% `initHeapBits`.

Re-zeroing reused spans is therefore about 1% of CPU at most.

`GOEXPERIMENT=runtimefreegc` A/B on macOS, instructions retired for the whole
process (two interleaved rounds, `-n 2`):

| Workload  | baseline       | runtimefreegc  | RSS baseline → freegc  |
| --------- | -------------- | -------------- | ---------------------- |
| json      | 13.59G, 14.42G | 14.48G, 14.28G | 54, 59 → 55, 55 MiB    |
| text      | 12.76G, 12.78G | 12.32G, 13.14G | 106, 97 → 101, 95 MiB  |
| typecheck | 60.15G, 58.88G | 58.37G, 60.34G | 97, 91 → 91, 93 MiB    |

On Linux it lowered GC counts in text (50–55 → 40–43 per 3 iterations) but
raised peak RSS there (104–110 → 110–117 MiB), and CPU differences stayed inside run-to-run
noise. The experiment only frees the old backing array of noscan `append`
growth the compiler proves unaliased, and it is still disabled for pointer
types under SizeSpecializedMalloc.

**Dropped: making RuntimeFreegc baseline.** No workload shows a consistent
gain.

### 3. Scavenger: real churn, but the fix is a memory-for-CPU trade

The background scavenger keeps releasing memory that the allocator faults
back in within a GC cycle or two:

| json on Linux                          | released, then reused | minor faults     | system CPU | mean RSS       | peak RSS       |
| -------------------------------------- | --------------------- | ---------------- | ---------- | -------------- | -------------- |
| `-n 6`, default (2 runs)               | 611, 698 MiB          | 158,979, 181,861 | 4.1, 4.6 s | 37.4, 35.3 MiB | 57.2, 55.8 MiB |
| `-n 6`, goal held at its 2 s maximum   | 167, 153 MiB          | 44,068, 40,098   | 2.2, 2.0 s | 46.9, 48.3 MiB | 54.6, 57.9 MiB |
| `-n 6`, gcPercent goal disabled        | 51, 48 MiB            | 14,323, 13,384   | 2.3, 2.0 s | 55.1, 53.2 MiB | 59.1, 55.6 MiB |
| `-n 24` (87 s, 632 GCs), default       | 2563 MiB              | 661,549          | 15.3 s     | 39.2 MiB       | 57.7 MiB       |
| `-n 24`, goal held at its 2 s maximum  | 411 MiB               | 105,602          | 6.0 s      | 52.6 MiB       | 60.9 MiB       |

With a ~58 MiB peak heap, the default policy released and refaulted 43×
the heap over 87 s, and the rate was the same at 6 iterations and at
24 (87 s), about 4 MiB per GC cycle in both, so this is steady-state behaviour of a long-running process, not a
start-up or exit effect.

The cause is in `gcPaceScavenger`. The retained goal is
`1.1 × lastHeapInUse × heapGoal/lastHeapGoal`, recomputed from that one
cycle. When the live heap swings between phases, a GC that lands in a low
phase sets a small heap goal (4–11 MiB against 27–40 MiB in the cycles
around it), and the scavenger, plus eager scavenging when the heap grows,
releases 10–20 MiB that the next phase allocates again. Clamping the ratio
at 1 (one cycle of memory) did not help, because GCs land at arbitrary
points in the phase. Only holding the goal at its recent maximum did.

On macOS the same churn shows up as `madvise(MADV_FREE_REUSE)` in
`sysUsedOS`, ~50,000 calls per 1.5 GiB allocated, but costs only about
0.08 s of system time per 4–5 s run. The CPU profiler pins far more on
`madvise` (up to 25% of samples) because macOS delivers the profiling signal
on return from the system call, so the profile overstates it. Instructions
retired were unchanged with the goal disabled.

Holding the goal at its 2 s maximum on the steady workloads:

| Workload, Linux | minor faults  | mean RSS          | peak RSS          | CPU            |
| --------------- | ------------- | ----------------- | ----------------- | -------------- |
| text            | −2% to −11%   | +3% to +20%       | +0.4% to +1.1%    | within noise   |
| typecheck       | −29% to −40%  | +9% to +12%       | +6% to +11%       | within noise   |

**Not implemented.** Holding memory between phases saves up to ~10% of CPU
on a phase-swinging heap on Linux (system CPU 15.3 s → 6.0 s of 89 s in the
long json run), but it raises mean RSS by 3–34% on every workload measured, and peak RSS by up to 11% on typecheck. A process that
shrinks and goes idle would also keep the memory until a later GC (up to the
2-minute forced GC) unless a timer were added. This is a policy choice
trading memory for CPU, not a change that is better in general, so it is
recorded here with the numbers instead of changing the runtime.
`GODEBUG=madvdontneed=1` is not a fix: it only changes how released memory
is returned, not how often.

### 4. Size-class rounding: low waste, no general case for new classes

Requested size versus size-class size for every small allocation (tiny
combined allocations under 16 B excluded; scan objects over 512 B include
their 8-byte malloc header):

| Workload  | small objects | requested | after rounding | waste | largest single contributor                  |
| --------- | ------------- | --------- | -------------- | ----- | ------------------------------------------- |
| json      | 3.65 M        | 166 MiB   | 175 MiB        | 5.1%  | 288 B class: 81% of the waste               |
| text      | 2.22 M        | 184 MiB   | 189 MiB        | 2.6%  | 27264 B class: 38%                          |
| typecheck | 4.01 M        | 561 MiB   | 574 MiB        | 2.1%  | 96 B, 64 B, 80 B classes: 50% between them  |

Waste stays well under the 12.5% per-class bound the size classes are
generated for. Where it is concentrated, it comes from one program's own
object sizes (json's records landing in the 288 B class), and a different
program concentrates on different classes. Adding a class for either would
be tuning for that program.

**Dropped: size-class changes.**

## Summary

| Cost              | Measured on general workloads                                                        | Decision                                       |
| ----------------- | ------------------------------------------------------------------------------------ | ---------------------------------------------- |
| Span refill       | 2.4–5.5% of CPU, mostly faults on scavenged pages; no lock contention               | dropped: extra cached spans add footprint, not savings |
| Zeroing           | ≤ 1% re-zeroing reused spans; RuntimeFreegc A/B within noise                         | dropped: RuntimeFreegc stays an experiment     |
| Scavenger refaults | 43× the heap refaulted in 87 s on a phase-swinging heap, ~10% of CPU on Linux | not implemented: the fix costs 3–34% mean RSS; recorded above |
| Rounding          | 2.1–5.1% of small-object bytes                                                       | dropped: within design bound, program-specific peaks |
