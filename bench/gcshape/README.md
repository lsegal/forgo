# GC workers and assists in low-parallelism programs (#195)

This directory holds the workloads, scripts and results of the
investigation in #195: on a machine with several cores, does a program
that runs only one or a few goroutines lose time to the garbage
collector's background mark workers or to mark assists, and should the
runtime start fewer workers, or change its assist quantum, for such
programs?

**Answer: no.** No candidate change helped either workload shape, so none
was made to the runtime. The data follows.

## What was measured

Two workload shapes, each on a GitHub-hosted runner with 4 CPUs
(`ubuntu-latest`, amd64, and `ubuntu-24.04-arm`):

- **Low parallelism.** `bench/forgo`'s gc build (`-gc`, scale 4), the
  `forgo-gc` side of the Rust comparison, and three ordinary serial
  programs from `gcshape` (`-g 1`): `parse` runs `go/parser` over
  `$GOROOT/src/go` and keeps the last 64 ASTs live; `json` marshals and
  unmarshals small record trees; `maps` churns a string-keyed cache of
  byte slices.
- **Many goroutines.** The same three programs split over 16 goroutines
  (`-g 16`), and `http`: a loopback `net/http` JSON server with 32
  concurrent clients, which also reports the 99th percentile latency.

Each run was one process under one variant:

| variant | what changes |
|---|---|
| `base` | nothing (4 Ps) |
| `P1`, `P2` | `GOMAXPROCS=1`, `2`: a diagnostic only, not a candidate |
| `noidle` | no idle mark workers in a GC cycle that has a dedicated worker, as the runtime already does for periodic GCs |
| `idle1` | at most one idle mark worker |
| `assist16k`, `assist256k` | the minimum assist (`gcOverAssistWork`, 64 KiB of scan work) set to 16 KiB or 256 KiB |

The runtime variants come from [`experiments.patch`](experiments.patch),
which reads `FORGOGCEXP` at start-up. It is an experiment, not a proposed
change. Five rounds ran, each running every workload under every variant
in turn, so drift on the runner hits all variants alike; the tables show
medians. The GC CPU split comes from `GODEBUG=gctrace=1` (for `bench/forgo`)
and from `runtime/metrics` (for `gcshape`), which agree.

The noise floor: `binarytrees` and `wordfreq` never collect, so their
spread across variants, up to ±6% on arm64 and ±1.5% on amd64, is noise.
Differences of a few percent elsewhere are not evidence either way.

## Results

Wall time is the base median; the variant columns are wall-time changes
against it (negative is faster). The GC split is the base run's CPU time
in assists, in dedicated and fractional workers, and in idle workers.

#### amd64 (`ubuntu-latest`)

| workload | wall ms | CPU ms | GCs | assist / dedicated+fractional / idle ms | P1 | P2 | noidle | idle1 | assist16k | assist256k |
|---|---:|---:|---:|---|---:|---:|---:|---:|---:|---:|
| forgo-binarytrees | 48 | 48 | 0 | 0.0 / 0 / 0 | -1.3% | -0.2% | -1.5% | +0.2% | +0.8% | -0.6% |
| forgo-wordfreq | 33 | 34 | 0 | 0.0 / 0 / 0 | -1.2% | -1.5% | +0.3% | -0.6% | +0.3% | -0.6% |
| forgo-trie | 134 | 138 | 1 | 0.0 / 1 / 2 | +3.5% | -1.0% | +3.4% | +4.2% | +2.0% | +1.1% |
| forgo-chunks | 218 | 222 | 2 | 0.1 / 1 / 2 | -0.6% | -0.8% | +3.2% | -0.3% | -0.3% | +0.0% |
| forgo-rbtree | 294 | 324 | 3 | 0.7 / 10 / 18 | +13.6% | -2.1% | +1.9% | -2.8% | -4.4% | -4.3% |
| forgo-mandeltree | 4619 | 4676 | 34 | 1.4 / 10 / 15 | -1.6% | -0.5% | -0.3% | +0.0% | -0.0% | -0.3% |
| forgo-deriv | 5688 | 8927 | 89 | 20.3 / 1019 / 2007 | +38.8% | +11.3% | +13.1% | +4.6% | +3.7% | +4.1% |
| parse-g1 | 308 | 354 | 66 | 2.2 / 11 / 14 | +22.1% | -1.1% | +2.7% | +0.5% | +1.8% | -0.3% |
| json-g1 | 535 | 590 | 90 | 2.7 / 10 / 13 | +21.9% | -0.7% | +2.0% | -0.1% | -0.7% | -0.9% |
| maps-g1 | 713 | 766 | 8 | 0.4 / 14 / 27 | +3.0% | -4.3% | -0.1% | -2.3% | -0.3% | -5.8% |
| parse-g16 | 180 | 689 | 41 | 12.1 / 69 / 0 | +121.7% | +21.1% | +3.7% | +2.4% | +1.7% | +3.5% |
| json-g16 | 303 | 1126 | 129 | 28.9 / 42 / 0 | +117.8% | +19.1% | +2.3% | -1.9% | -1.2% | -6.3% |
| maps-g16 | 281 | 1078 | 8 | 2.8 / 66 / 0 | +169.0% | +40.8% | +3.0% | +3.8% | +1.0% | +1.8% |
| http-g32 | 15204 | 59534 | 464 | 219.4 / 935 / 0 | +153.6% | +29.6% | -0.4% | -0.2% | -0.3% | -1.8% |

http-g32 p99 latency (ms): base 323, P1 452, P2 273, noidle 313, idle1 308, assist16k 306, assist256k 374.

#### arm64 (`ubuntu-24.04-arm`)

| workload | wall ms | CPU ms | GCs | assist / dedicated+fractional / idle ms | P1 | P2 | noidle | idle1 | assist16k | assist256k |
|---|---:|---:|---:|---|---:|---:|---:|---:|---:|---:|
| forgo-binarytrees | 53 | 53 | 0 | 0.0 / 0 / 0 | -0.2% | -0.4% | -0.2% | +0.0% | +0.0% | +0.0% |
| forgo-wordfreq | 54 | 54 | 0 | 0.0 / 0 / 0 | -6.0% | +2.6% | +1.9% | +2.0% | -1.5% | +0.0% |
| forgo-trie | 177 | 181 | 1 | 0.0 / 1 / 2 | -2.5% | -2.5% | -2.0% | -4.9% | -1.6% | -1.0% |
| forgo-chunks | 270 | 275 | 2 | 0.1 / 2 / 2 | +4.9% | -0.4% | +2.1% | +2.1% | -0.6% | +1.8% |
| forgo-rbtree | 207 | 240 | 3 | 1.0 / 11 / 20 | +16.1% | -1.3% | +2.5% | +1.3% | +1.3% | +1.2% |
| forgo-mandeltree | 4366 | 4411 | 34 | 1.1 / 10 / 14 | +0.8% | -0.1% | +0.0% | -0.0% | -0.0% | +0.0% |
| forgo-deriv | 3842 | 6384 | 84 | 30.5 / 789 / 1535 | +52.2% | +19.0% | +16.2% | +3.5% | +0.6% | +0.5% |
| parse-g1 | 386 | 432 | 65 | 1.7 / 9 / 13 | +3.9% | -5.9% | +1.4% | -0.6% | +0.2% | -2.8% |
| json-g1 | 679 | 732 | 90 | 2.1 / 8 / 11 | +10.1% | -2.0% | +2.4% | +0.2% | +0.0% | -2.2% |
| maps-g1 | 576 | 697 | 9 | 0.3 / 36 / 69 | +0.1% | -1.1% | +2.2% | -2.6% | -0.9% | -1.4% |
| parse-g16 | 161 | 584 | 40 | 10.4 / 54 / 1 | +165.0% | +60.6% | +1.6% | +0.4% | +2.4% | +3.0% |
| json-g16 | 266 | 913 | 129 | 25.7 / 34 / 0 | +186.9% | +69.5% | -1.8% | -4.8% | -1.5% | -7.8% |
| maps-g16 | 228 | 867 | 8 | 2.8 / 74 / 0 | +245.1% | +84.1% | -0.1% | -1.4% | -0.9% | -1.6% |
| http-g32 | 10792 | 42296 | 470 | 165.8 / 643 / 0 | +313.2% | +113.2% | +0.1% | +0.1% | -0.7% | -0.5% |

http-g32 p99 latency (ms): base 240, P1 501, P2 309, noidle 237, idle1 235, assist16k 219, assist256k 277.

## Findings

**GOMAXPROCS sweep.** Fewer Ps never made a single-goroutine program
meaningfully faster. One P made every program that collects often
slower (`deriv` +39% and +52%, `rbtree` +14% and +16%, `parse` and
`json` up to +22%), because the mark work that spare Ps would have done
lands on the mutator's own thread as assists and fractional marking. Two
Ps is within noise for most serial programs and slower for `deriv`. So
the background workers do not contend with the mutator in any way these
measurements can see; they take work off it.

**Assists.** With 4 Ps, assists cost serial programs almost nothing:
under 1 ms per collection, and 20–30 ms of `deriv`'s 3.8–5.7 s.
Background marking keeps up, so the trigger is not too late. Assists
only grow when the workers are taken away: 1.4 s for `deriv` at one P,
0.6–0.7 s with `noidle`. Changing the assist quantum moved assist time
the expected way (16 KiB: fewer, smaller assists; 256 KiB: up to 3× more
assist time in `parse-g16`), but wall time stayed within noise in both
shapes, except a 3–4% slowdown on amd64's `deriv` with either setting,
and the 256 KiB quantum raised the HTTP server's p99 latency by 16%.

**Workers.** At 4 Ps a cycle has one dedicated worker, and idle workers
on any P with nothing else to run. In serial programs the idle workers
do most of the marking (`deriv`: 2.0 s idle against 1.0 s dedicated on
amd64), which is why a serial program's CPU time exceeds its wall time
(`deriv`: 8.9 s CPU in 5.7 s). In the many-goroutine programs the Ps are
busy, idle workers find no idle P and do almost nothing (under 1 ms), and
neither worker variant changed wall time or latency beyond noise.

**Candidates.** Capping idle workers trades wall time for CPU time in
serial programs and does nothing for parallel ones. `noidle` slowed
`deriv` by 13–16% and the other serial programs by up to about 3%, while
saving 1–9% of their CPU time; `idle1` sat in between (`deriv` +3.5% and
+4.6%). Neither is a general benefit, so neither was made. The runtime
already runs no idle workers in periodic (2-minute) GCs, where saving CPU
in a mostly idle program is the point. Neither assist quantum was a
general benefit either. A program that would rather spend less CPU than
finish sooner can lower `GOMAXPROCS` or raise `GOGC` itself.

**The Rust comparison.** The `forgo-gc` workloads collect little: 0–3
times each except `mandeltree` (34) and `deriv` (84–89), and assists and
pauses on the mutator's thread are well under 1% of wall time. The
remaining gap to Rust is not the collector's workers or assists, and the
harness should keep its default `GOMAXPROCS`; one P would make `deriv` and
`rbtree` slower, not faster.

## Rerunning

```bash
cd bench
gcshape/sweep.sh                                  # base, P1, P2; 5 rounds
python3 gcshape/summarize.py /tmp/gcshape-sweep.txt

# The runtime variants need the experiment applied to the toolchain:
(cd .. && git apply bench/gcshape/experiments.patch)
VARIANTS="base noidle idle1 assist16k assist256k" gcshape/sweep.sh
(cd .. && git apply -R bench/gcshape/experiments.patch)
```

The published tables came from Actions run
[49659875256](https://github.com/lsegal/forgo/actions/runs/49659875256).
The `P1` and `P2` rows say what fewer Ps would do; the harness itself
sets no `GOMAXPROCS`, and #195 does not change that.
