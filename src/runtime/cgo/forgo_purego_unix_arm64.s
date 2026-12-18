// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.runtimecgopurego && ((linux && !android) || darwin) && arm64

// C-callable entry points for forgo_purego_unix.go.

#include "textflag.h"
#include "abi_arm64.h"
#include "forgo_purego_arm64.h"

FORGO_C_TO_GO(·x_cgo_forgo_lib_init, ·forgoLibInit)
FORGO_C_TO_GO(·x_cgo_forgo_join, ·forgoJoin)
FORGO_C_TO_GO(·x_cgo_forgo_sigstub_init, ·forgoSigStubInit)
FORGO_C_TO_GO(·x_cgo_forgo_fini, ·forgoFini)

// x_cgo_forgo_m0_main(fn) runs the runtime's first thread: it calls fn(0),
// which never returns. x_cgo_forgo_m0_exit returns from forgoM0Call<>
// instead, on that thread's stack, and the thread then leaves the library
// like any other runtime thread.
TEXT ·x_cgo_forgo_m0_main(SB),NOSPLIT|NOFRAME,$0-0
	FORGO_PROLOGUE
	MOVD	R0, R9
	BL	forgoM0Call<>(SB)
	MOVD	ZR, g
	MOVD	$·forgoThreadDone(SB), R9
	BL	(R9)
	FORGO_EPILOGUE
	MOVD	$0, R0
	RET

// forgoM0Call<> saves its return address and records where
// x_cgo_forgo_m0_exit returns from, then calls fn (R9) with 0.
TEXT forgoM0Call<>(SB),NOSPLIT|NOFRAME,$0-0
	MOVD.W	R30, -16(RSP)
	MOVD	RSP, R11
	MOVD	$·forgoM0SP(SB), R10
	MOVD	R11, (R10)
	MOVD	$0, R0
	BL	(R9)
	MOVD.P	16(RSP), R30
	RET

// x_cgo_forgo_m0_exit returns the runtime's first thread to
// x_cgo_forgo_m0_main. It runs on that thread's system stack, below
// forgoM0Call<>'s frame.
TEXT ·x_cgo_forgo_m0_exit(SB),NOSPLIT|NOFRAME,$0-0
	MOVD	$·forgoM0SP(SB), R10
	MOVD	(R10), R11
	MOVD	R11, RSP
	MOVD.P	16(RSP), R30
	RET

// func forgoClearCache(start, end uintptr)
// Cleans the data cache and invalidates the instruction cache for the
// range, line by line (4 bytes at a time, which is never more than a line),
// as __builtin___clear_cache does.
TEXT ·forgoClearCache(SB),NOSPLIT,$0-16
	MOVD	start+0(FP), R0
	MOVD	end+8(FP), R1
	MOVD	R0, R2
dloop:
	CMP	R1, R2
	BHS	ddone
	WORD	$0xd50b7b22	// DC CVAU, R2
	ADD	$4, R2
	B	dloop
ddone:
	WORD	$0xd5033b9f	// DSB ISH
	MOVD	R0, R2
iloop:
	CMP	R1, R2
	BHS	idone
	WORD	$0xd50b7522	// IC IVAU, R2
	ADD	$4, R2
	B	iloop
idone:
	WORD	$0xd5033b9f	// DSB ISH
	WORD	$0xd5033fdf	// ISB
	RET
