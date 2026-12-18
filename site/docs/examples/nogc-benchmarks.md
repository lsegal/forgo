---
title: nogc vs GC benchmarks
nav: nogc vs GC benchmarks
description: Seven allocation-heavy workloads compiled both as reference-counted nogc code and as garbage-collected code.
include: ../../../examples/nogcbench/README.md
---
This is the README of [`examples/nogcbench`](https://github.com/lsegal/forgo/tree/release-branch.go1.28/examples/nogcbench). For the rules of nogc code, see [`//fgo:nogc`](../runtime/nogc.html); this program is a demonstration and is not part of the comparison with Rust, which times versions of the same workloads written for speed ([`bench/forgo`](https://github.com/lsegal/forgo/tree/release-branch.go1.28/bench/forgo)); for those results, see [Benchmarks — forgo against Rust](../runtime/benchmarks.html).
