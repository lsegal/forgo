---
title: SIMD Mandelbrot benchmark
nav: SIMD Mandelbrot
description: An allocation-free Mandelbrot benchmark with matching scalar and SIMD kernels, built on `simd/archsimd`.
include: ../../../examples/mandelbrot/README.md
---
[`examples/mandelbrot`](https://github.com/lsegal/forgo/tree/release-branch.go1.28/examples/mandelbrot) is an allocation-free Mandelbrot benchmark with matching scalar and SIMD kernels. It validates the two checksums (with a tight ARM64 boundary-rounding tolerance), then reports calibrated frame time, pixel throughput, and speedup.

Forgo enables Go 1.28's experimental `simd/archsimd` package by default as a language feature: the example uses eight-lane AVX2 on AMD64 and four-lane Neon on ARM64 without requiring callers to set `GOEXPERIMENT`.
