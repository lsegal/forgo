# forgo vs Rust: the nogc benchmarks

This directory puts forgo's nogc benchmarks
([`examples/nogcbench`](../examples/nogcbench)) next to Rust versions
that solve the same problems, so the two languages can be compared on one
machine:

- `rust/` is a Cargo workspace whose `nogcbench` crate has one module per
  workload, and a binary that takes the same `-scale` and `-w` flags as the
  forgo program and prints lines of the same shape.
- `harness/` is the command that builds both sides, runs every pair and
  writes the results as JSON.

```bash
cd bench
forgo run ./harness                        # scale 4, median of 5 runs, writes results.json
forgo run ./harness -scale 8 -runs 9 -out /tmp/results.json
forgo run ./harness -w trie,chunks -impl forgo-nogc,rust
forgo run ./harness -check                 # scale 1, one run: checksums only (what CI runs)

cd rust && cargo test --release            # the Rust checksums alone, against forgo's at scale 1
```

You need `forgo` (or pass `-forgo /path/to/forgo`) and `rustup` on `PATH`.
`rust-toolchain.toml` makes rustup install the pinned Rust toolchain the
first time.

## Same work on both sides

Each Rust workload uses the same inputs, sizes and iteration counts as its
`.fgo` file: the same `-scale` semantics, and the same xorshift generator
(`main.fgo`'s `rng`) with the same seeds, drawn in the same order. Each
returns the same checksum, and both sides print it. The harness fails if
the checksums of any workload differ, and `cargo test` checks the Rust
checksums against forgo's at scale 1.

The Rust versions are not ports. Each is written the way a Rust programmer
would solve the problem, as fast as stable Rust and a few widely used crates
(`bumpalo`, `rustc-hash`, `libc`) allow. Where the forgo code builds a
persistent structure only to drop the old version at once, Rust owns the
structure and changes it in place: that is the point of ownership, and it
does what forgo's nogc build aims for when it reuses a dying node's memory.
The only `unsafe` is the `getrusage` call that reads CPU time and peak RSS,
outside the timed code.

Both sides run on one thread.

## The workloads

| workload | what it measures | how the Rust version does it, and why |
|---|---|---|
| `binarytrees` | The Benchmarks Game's GC benchmark: a long-lived tree, and many short-lived trees built, walked and dropped. Pure allocation and deallocation of small nodes. | Each tree is allocated in a `bumpalo` arena, as the Benchmarks Game's Rust programs do: a node is a pointer bump, nodes borrow their children from the arena, and dropping a tree is one `reset` that keeps the memory for the next one. |
| `rbtree` | Inserts keys into a red-black tree map (the Perceus paper's benchmark), then overwrites every key, and sums the values. forgo rebuilds each insert's path. | Okasaki's insert and balance over `Box`ed nodes taken by value: the rebalance moves the same boxes into their new places, so an insert allocates only its new leaf. Nothing else refers to old versions, so in-place is the same tree. |
| `deriv` | Differentiates large random expressions four times each, folding constants as it goes, and sizes and evaluates each result: a compiler rewriting syntax trees. | An enum with `Rc` children. The product rule puts its operands into the result, so derivatives share subtrees with their input; `Rc` is how Rust shares immutable trees, and it frees each tree when its last owner drops it, as nogc does. Integers wrap, as Go's `int` does. |
| `wordfreq` | Counts the words of a generated text with a skewed distribution, then lists the ten most frequent. | A hash map (`FxHashMap`, rustc's fast hasher; the keys are not attacker controlled) from `&str` borrowed from the vocabulary to a count, so counting allocates nothing once the map has grown. The top ten come from `select_nth_unstable_by` and a sort of those ten, by count and then word, the order forgo's in-order scan keeps. |
| `mandeltree` | Renders a zoom into the Mandelbrot set adaptively: each frame builds a quadtree that subdivides only where the image has detail, measures it, then drops it. Mostly floating point. | A quadtree enum whose split nodes own their four children in one `Box<[Quad; 4]>`: one allocation per split rather than per child. |
| `chunks` | A sorted multiset of keys kept as a binary tree of chunks of up to 64 sorted keys, with range counts between inserts and a periodic pass that shifts every key in place. | The tree is owned and edited in place: an insert walks `&mut` references to its leaf and `Vec::insert`s the key, and a full leaf moves its upper half into a new `Vec`. Leaves reserve their full capacity up front so they never reallocate. The range count over a leaf is a branch-free filter over a contiguous `i32` slice, which LLVM vectorizes. |
| `trie` | Word counts in a trie whose nodes keep their children sorted by letter, with lookups between inserts. forgo rebuilds each insert's path and splices it into a copy of its parent's children. | An owned trie that inserts in place. Children are stored inline in a `Vec<Trie>` (no box per child), found by binary search. The 50,000 words are a static table generated by `build.rs`, as forgo makes them at compile time with `//fgo:comptime`, so neither side allocates them while timed. |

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
docs site's [benchmarks page](https://lsegal.github.io/forgo/benchmarks.html)
and front page. It has no schedule of its own: an Aviary scheduled task
dispatches it once a day. In one job on one runner it:

1. builds the forgo toolchain, the Rust workspace and the report tool;
2. runs the harness once at full scale and throws the results away, as a
   warm-up;
3. runs the harness again for the timed results: forgo's nogc build, the
   same code garbage collected (gc), and Rust, at `-scale 4` with
   `-runs 7` by default (at least 5), the three sides taking turns run by
   run;
4. turns `results.json` into the report with [`report/`](report), and
   uploads it as the `bench-vs-rust-report` artifact, also when the run
   fails;
5. only if every step passed and the run is on the default branch, stores
   the run in [`site/bench/runs`](../site/bench/runs) as
   `<date>-<sha>.json`, regenerates the charts in `site/benchmarks.html`
   and `site/index.html` from every stored run, commits that, and
   dispatches `pages.yml` to deploy the site. A failed run, or a run of
   another branch, commits and deploys nothing.

### Running it by hand

Dispatch the workflow, optionally with another scale or number of runs:

```bash
gh workflow run bench-vs-rust.yml --ref release-branch.go1.27
gh workflow run bench-vs-rust.yml --ref release-branch.go1.27 -f scale=8 -f runs=9
```

A dispatch on another branch runs everything and uploads the report, but
publishes nothing. To do the same locally:

```bash
cd bench
forgo run ./harness -impl forgo-nogc,forgo-gc,rust -runs 1 -out ""    # warm-up
mkdir -p /tmp/bench
forgo run ./harness -impl forgo-nogc,forgo-gc,rust -runs 7 -out /tmp/bench/results.json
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
| nogc median, gc median, Rust median | the median wall time of each side's timed runs: forgo's reference counted build, the same code garbage collected, and Rust |
| nogc min–max, gc min–max, Rust min–max | the fastest and slowest timed run: the spread. A wide spread means the runner was noisy, so trust that row less. |
| nogc/Rust, gc/Rust | that forgo build's median divided by Rust's. Below 1 forgo was faster; above 1 Rust was, so 1.25× means forgo took 25% longer. |
| nogc vs Rust, gc vs Rust | the faster of that forgo build and Rust, or `tie` when the medians are within 2% of each other |

The headline numbers are the geometric means of each build's ratios, so a
2× win and a 2× loss cancel out. Without the gc side (`-impl
forgo-nogc,rust`), the report has only the nogc columns. `report.json` holds the same numbers plus every timed
run (`samples_ns`) and the standard deviation; the artifact also has the
harness's raw `results.json`.
