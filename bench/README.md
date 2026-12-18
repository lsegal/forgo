# forgo vs Rust benchmarks

This directory compares forgo with Rust on seven allocation-heavy
workloads, each written for speed in both languages, on one machine. There
are three sides: the forgo program built as nogc code (`forgo-nogc`), the
same program garbage collected (`forgo-gc`), and Rust (`rust`).

- `forgo/` is the forgo program: one file per workload, compiled both
  ways into one binary (see [The forgo side](#the-forgo-side)).
- `rust/` is a Cargo workspace whose `nogcbench` crate has one module per
  workload, and a binary that takes the same `-scale` and `-w` flags as the
  forgo program and prints lines of the same shape.
- `harness/` is the command that builds both programs, runs the three
  sides and writes the results as JSON.
- `gcshape/` checks how the garbage collector's workers and assists
  behave in serial and many-goroutine programs, with the results of #195:
  see [gcshape/README.md](gcshape/README.md).
- `alloc/` runs general allocation-heavy workloads to measure the
  runtime allocator's slow paths, with the results of #194:
  see [alloc/README.md](alloc/README.md).

```bash
cd bench
forgo run ./harness                        # scale 4, median of 5 runs, writes results.json
forgo run ./harness -scale 8 -runs 9 -out /tmp/results.json
forgo run ./harness -w trie,chunks -impl forgo-nogc,rust
forgo run ./forgo -w trie -gc              # one workload of the forgo program, garbage collected
forgo run ./harness -check                 # scale 1, one run: checksums only (what CI runs)

cd rust && cargo test --release            # the Rust checksums alone, against forgo's at scale 1
```

You need `forgo` (or pass `-forgo /path/to/forgo`) and `rustup` on `PATH`.
`rust-toolchain.toml` makes rustup install the pinned Rust toolchain the
first time.

## Same work on both sides

Each Rust workload uses the same inputs, sizes and iteration counts as its
`.fgo` file in `forgo/`: the same `-scale` semantics, and the same xorshift generator
(`main.fgo`'s `rng`) with the same seeds, drawn in the same order. Each
returns the same checksum, and both sides print it. The harness fails if
the checksums of any workload differ, and `cargo test` checks the Rust
checksums against forgo's at scale 1.

Neither side is a port of the other: each is written the way a competent
programmer in that language would write it for speed (#162, #167). The
Rust versions are as fast as stable Rust and a few widely used crates
(`bumpalo`, `rustc-hash`, `libc`) allow, and own their structures and
change them in place. The only `unsafe` is the `getrusage` call that
reads CPU time and peak RSS, outside the timed code.

Both sides run on one thread.

## The forgo side

`forgo/` holds forgo to the same rule as Rust: one implementation per
workload, written for speed, built once and run both ways. `forgo-nogc`
runs its `//fgo:nogc` build and `forgo-gc` the same binary with `-gc`.

The workloads come from [`examples/nogcbench`](../examples/nogcbench),
which is not part of the comparison. It was written to show off nogc's
memory reuse, not to be fast: most of its workloads build persistent
structures on purpose, so that every insert drops an old version and nogc
can reuse its memory, and the docs' nogc-vs-gc numbers come from it.
Timed against Rust, it would compare different algorithms as much as
different compilers. `forgo/` uses the same inputs and checksums, and
changes the algorithm where a forgo programmer writing for speed would.

Both builds run the in-place rewrites. Editing a structure in place
means assigning a pointer field through which a node can reach its own
type again, which nogc code hands to the garbage collector (that is how
nogc leaves reference cycles to the collector; see `fgo/nogc`). Since
#175, nogc code allocates such types on the garbage collected heap from
the start instead of counting them until the hand-off, so the in-place
`rbtree` and `chunks` run in nogc code at close to the gc build's speed,
and about twice as fast as `examples/nogcbench`'s persistent versions.

| workload | what `forgo/` does, in both builds | why |
|---|---|---|
| `binarytrees` | A slab: nodes live in one reused `[]node` and refer to their children by `int32` index; dropping a tree truncates the slab. This is the forgo form of Rust's bump arena. | No allocation per node in either build. nogc code still counts references to the slab on every call, which makes the nogc build several times slower than the gc one (#171). |
| `rbtree` | Okasaki's insert and balance done in place: the rotation moves the existing nodes, so an insert allocates only its new leaf, as Rust's does. | nogc code allocates the node type on the garbage collected heap, since editing it in place would hand it off anyway (#175). That runs about 2× faster than `examples/nogcbench`'s persistent tree, and within about 1.6× of the gc build; what remains is nogc's inline count checks (#177). |
| `deriv` | `examples/nogcbench`'s code | Already the same work as Rust: shared immutable subtrees, freed on last use (Rust's `Rc`). No rewrite needed. What remains between nogc and Rust is mostly nogc's out-of-line reference counting calls (#177). |
| `wordfreq` | A `map[string]int` sized for the vocabulary up front; the words built by appending to one reused byte buffer with `strconv.AppendInt` instead of `fmt`; the top ten from one pass over the map that keeps the best ten in order (a partial selection). | The original's string-keyed binary search tree does about 30 pointer-chasing string compares per word and copies the path on each new word. |
| `mandeltree` | Rust's layout: a split node's four children in one `quads` struct, one allocation per split. The escape loop, nearly all the time, is unchanged. | Struct values count the nogc pointers they hold (#179), so each frame's tree is freed as soon as it has been measured, as Rust drops its `Box`es. |
| `chunks` | The tree is edited in place: an insert walks to its leaf and shifts the keys above it; a leaf's keys are a fixed `[65]int32` array, allocated once, so leaves never reallocate; the range count is branch-free. | As with `rbtree`, the chunk tree's nodes, and the leaves they point to, are garbage collected from the start (#175): about 2.4× faster than the persistent chunk tree, and within about 1.25× of the gc build. |
| `trie` | Inserts in place: walk the existing nodes, increment the last one's count, and change a parent's children only for a new child. Children are stored inline in a `[]Trie` and placed with `slices.Insert`, Rust's `Vec<Trie>` layout, and found by binary search, in lookups too. | The inline layout needs no allocation per child. It also avoids storing into a `[]*Trie` field, which nogc code gets wrong today (#169). The binary search reads the children without counting their array (#201), and the walk down borrows its pointer into each children array instead of handing the array to the GC and releasing the pointer at every step (#211). |

If a compiler bug blocks a rewrite in nogc code again, the rewrite is
not bent around the bug: the nogc build falls back to nogc's own idiom
(`examples/nogcbench`'s code) for that workload until the issue is
fixed. The remaining gaps that come from forgo itself, rather than from the algorithm, are filed as their own
issues and linked from #167.

## The workloads

| workload | what it measures | how the Rust version does it, and why |
|---|---|---|
| `binarytrees` | The Benchmarks Game's GC benchmark: a long-lived tree, and many short-lived trees built, walked and dropped. Pure allocation and deallocation of small nodes. | Each tree is allocated in a `bumpalo` arena, as the Benchmarks Game's Rust programs do: a node is a pointer bump, nodes borrow their children from the arena, and dropping a tree is one `reset` that keeps the memory for the next one. |
| `rbtree` | Inserts keys into a red-black tree map (the Perceus paper's benchmark), then overwrites every key, and sums the values. | Okasaki's insert and balance over `Box`ed nodes taken by value: the rebalance moves the same boxes into their new places, so an insert allocates only its new leaf. Nothing else refers to old versions, so in-place is the same tree. |
| `deriv` | Differentiates large random expressions four times each, folding constants as it goes, and sizes and evaluates each result: a compiler rewriting syntax trees. | An enum with `Rc` children. The product rule puts its operands into the result, so derivatives share subtrees with their input; `Rc` is how Rust shares immutable trees, and it frees each tree when its last owner drops it, as nogc does. Integers wrap, as Go's `int` does. |
| `wordfreq` | Counts the words of a generated text with a skewed distribution, then lists the ten most frequent. | A hash map (`FxHashMap`, rustc's fast hasher; the keys are not attacker controlled) from `&str` borrowed from the vocabulary to a count, so counting allocates nothing once the map has grown. The top ten come from `select_nth_unstable_by` and a sort of those ten, by count and then word, the order forgo's in-order scan keeps. |
| `mandeltree` | Renders a zoom into the Mandelbrot set adaptively: each frame builds a quadtree that subdivides only where the image has detail, measures it, then drops it. Mostly floating point. | A quadtree enum whose split nodes own their four children in one `Box<[Quad; 4]>`: one allocation per split rather than per child. |
| `chunks` | A sorted multiset of keys kept as a binary tree of chunks of up to 64 sorted keys, with range counts between inserts and a periodic pass that shifts every key in place. | The tree is owned and edited in place: an insert walks `&mut` references to its leaf and `Vec::insert`s the key, and a full leaf moves its upper half into a new `Vec`. Leaves reserve their full capacity up front so they never reallocate. The range count over a leaf is a branch-free filter over a contiguous `i32` slice, which LLVM vectorizes. |
| `trie` | Word counts in a trie whose nodes keep their children sorted by letter, with lookups between inserts. | An owned trie that inserts in place. Children are stored inline in a `Vec<Trie>` (no box per child), found by binary search. The 50,000 words are a static table generated by `build.rs`, as forgo makes them at compile time with `//fgo:comptime`, so neither side allocates them while timed. |

`mandeltree`'s forgo escape loop rounds each product with an explicit
`float64(...)` conversion. Without it the Go compiler fuses multiplies and
adds into FMA instructions where the CPU has them (arm64, and amd64 at
`GOAMD64=v3`), so the escape counts, and the checksum, would depend on the
architecture. Rust never fuses unless asked to.

## Build flags and the target-cpu policy

Both sides target a fixed, widely available ISA level per architecture,
never the build machine's own CPU (`target-cpu=native`), so that results
from different machines of one architecture come from the same code:

| architecture | forgo | Rust |
|---|---|---|
| amd64 | `GOAMD64=v3` (AVX2, BMI2, FMA) | `-C target-cpu=x86-64-v3` |
| arm64 | `GOARM64=v8.0` | `-C target-cpu=generic` (ARMv8.0) |

The harness sets the `GO*` variable when it builds the forgo side, and
`rust/.cargo/config.toml` sets the Rust flags. Rust builds with the release
profile in `rust/Cargo.toml`: `opt-level = 3`, `lto = "fat"`,
`codegen-units = 1` and `panic = "abort"`. forgo has no LTO or
codegen-unit switches; it builds with its default optimizations and
`-trimpath`. The Rust toolchain is pinned in `rust/rust-toolchain.toml`.

## The results file

`results.json` (or `-out`) holds:

- `commit`: the checkout's commit SHA, and whether the tree was dirty;
- `host`: OS, architecture, kernel, CPU model and CPU count;
- `toolchains`: `forgo version`, `rustc --version` and `cargo --version`;
- `build`: the command, environment and flags each side was built with;
- `scale` and `runs`;
- `results`: one entry per workload and implementation (`forgo-nogc`,
  `forgo-gc` or `rust`) with its median run's wall time (`wall_ns`), CPU
  time (`cpu_ns`) and peak RSS (`peak_rss_bytes`), the number of runs
  (`iterations`), the checksum (a decimal string, since it is a `uint64`)
  and whether it matched, and every run in `samples`. `allocations` is
  `null`: neither side counts allocations yet.
- `checksums_match`: whether every checksum matched.

Each run is its own process, so peak RSS is per workload, and the
implementations take turns run by run, so a slow spell on the machine
falls on all of them. CPU time and peak RSS come from `getrusage` and are
0 on Windows. The harness also prints a Markdown table of the medians.

## The daily CI comparison

[`.github/workflows/bench-vs-rust.yml`](../.github/workflows/bench-vs-rust.yml)
runs the timed comparison on a GitHub-hosted runner and publishes it to the
docs site: the [benchmarks page](https://lsegal.github.io/forgo/benchmarks.html),
the front page's [Performance section](https://lsegal.github.io/forgo/#performance)
and the docs page
[Benchmarks — forgo against Rust](https://lsegal.github.io/forgo/docs/runtime/benchmarks.html). It has no schedule of its own: an Aviary scheduled task
dispatches it once a day. In one job on one runner it:

1. builds the forgo toolchain, the Rust workspace and the report tool;
2. runs the harness once at full scale and throws the results away, as a
   warm-up;
3. runs the harness again for the timed results: `forgo/`'s nogc build,
   the same code garbage collected (gc), and Rust, at `-scale 4` with
   `-runs 100` by default (at least 5), the three sides taking turns run by
   run. 100 runs give each side a meaningful p99 (see "Reading the
   report"); they take about 55 minutes on a GitHub-hosted runner;
4. turns `results.json` into the report with [`report/`](report), and
   uploads it as the `bench-vs-rust-report` artifact, also when the run
   fails;
5. only if every step passed and the run is on the default branch, stores
   the run in [`site/bench/runs`](../site/bench/runs) as
   `<date>-<sha>.json`, regenerates the results in `site/benchmarks.html`
   and the front page's Performance section in `site/index.html` (one
   rendering, written to both) from every stored run, commits that, and
   dispatches `pages.yml` to deploy the site. The docs page
   `site/docs/runtime/benchmarks.html` has no copy of its own: the site
   build takes it from `benchmarks.html`'s results and methodology
   sections, so all three always match. A failed run, or a run of
   another branch, commits and deploys nothing.

### Running it by hand

Dispatch the workflow, optionally with another scale or number of runs:

```bash
gh workflow run bench-vs-rust.yml --ref release-branch.go1.28
gh workflow run bench-vs-rust.yml --ref release-branch.go1.28 -f scale=8 -f runs=9
```

A dispatch on another branch runs everything and uploads the report, but
publishes nothing. To do the same locally:

```bash
cd bench
forgo run ./harness -runs 1 -out ""    # warm-up
mkdir -p /tmp/bench
forgo run ./harness -runs 100 -out /tmp/bench/results.json   # about an hour; fewer runs give no p99
forgo run ./report -in /tmp/bench/results.json -out /tmp/bench -warmups 1
cat /tmp/bench/report.md
```

`forgo run ./report -publish /tmp/bench/report.json -site ../site` would
add that run to the site's history; leave that to CI, so the history only
holds runs from the same kind of runner. `forgo run ./report -site ../site`
re-renders the pages from the stored runs, for example after changing the
charts.

### Reading the report

`report.md` (also the workflow run's summary) lists the runner's CPU model
and OS, the forgo, `rustc` and `cargo` versions, and the commit, then a
table with a row per benchmark:

| column | meaning |
|---|---|
| nogc median, gc median, Rust median | the median wall time of each side's timed runs: the reference counted build of `forgo/`, the same code garbage collected, and Rust |
| nogc p99, gc p99, Rust p99 | the 99th percentile of each side's timed runs: the tail, what a bad run looks like. Only in runs with at least 100 timed runs per side; see below. |
| nogc min–max, gc min–max, Rust min–max | the fastest and slowest timed run: the spread. A wide spread means the runner was noisy, so trust that row less. |
| nogc/Rust, gc/Rust | that forgo build's median divided by Rust's. Below 1 forgo was faster; above 1 Rust was, so 1.25× means forgo took 25% longer. |
| nogc/Rust p99, gc/Rust p99 | that forgo build's p99 divided by Rust's: the tails compared the way the medians are |
| nogc vs Rust, gc vs Rust | the faster of that forgo build and Rust, or `tie` when the medians are within 2% of each other |

The headline numbers are the geometric means of each build's ratios, so a
2× win and a 2× loss cancel out. A run without the gc build (`-impl
forgo-nogc,rust`) has no columns for it. `report.json` holds the same numbers plus every timed
run (`samples_ns`) and the standard deviation; the artifact also has the
harness's raw `results.json`.

The p99 is the nearest-rank 99th percentile of a side's timed runs, each
its own process: sort the `samples_ns` of that side and take the one at
position ⌈0.99·n⌉ (1-based), which is always a measured time. Every side
of every benchmark uses the same method and the same number of runs,
interleaved. The report computes a p99 (`p99_ns` in `report.json`) only
from at least 100 runs: from fewer it is the slowest run, or nearly, and
says nothing a max does not. With 100 runs it is the second slowest, so
one stray run does not set it. Runs with fewer repetitions, which includes
every run stored before #213 (7 each), have no `p99_ns` and the report says
so instead of showing one; their samples are kept as they were.

The site's table sets the p99 under each median and each ratio, in
smaller type, so the table gets no wider, and moves the ±% spread into
the median's hover title.

The site's history stores one `report.json` per date and commit under
`site/bench/runs`. Runs are ordered by date, then by `time`, when the
report was written. Older runs without `time` are ordered by the workflow
run ID in `run_url`. The last run is the one the pages headline.

Every stored run has the three sides, nogc, gc and Rust, and the report
refuses to render a stored run with any other side. Until #205
(2026-12-15) the job timed five sides: `examples/nogcbench` as nogc and
gc, the best-effort versions (then in `bench/nogcopt`, now `forgo/`)
built both ways, and Rust. Those runs were rewritten to keep only the
best-effort results, under the nogc and gc names, since that is the code
the nogc and gc sides run now; the history therefore follows the same
code throughout. The one earlier run, which timed only
`examples/nogcbench`, was removed. The original files are in the git
history.
