// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.runtimecgopurego && ((linux && !android) || darwin) && amd64

// C-callable entry points for forgo_purego_unix.go.

#include "textflag.h"
#include "abi_amd64.h"
#include "forgo_purego_amd64.h"

FORGO_C_TO_GO(·x_cgo_forgo_lib_init, ·forgoLibInit, DI)
FORGO_C_TO_GO(·x_cgo_forgo_join, ·forgoJoin, DI)
FORGO_C_TO_GO(·x_cgo_forgo_sigstub_init, ·forgoSigStubInit, DI)
FORGO_C_TO_GO(·x_cgo_forgo_fini, ·forgoFini, DI)

// x_cgo_forgo_m0_main(fn) runs the runtime's first thread: it calls fn(0),
// which never returns. x_cgo_forgo_m0_exit returns from
// forgoM0Call<> instead, on that thread's stack, and the thread then
// leaves the library like any other runtime thread.
TEXT ·x_cgo_forgo_m0_main(SB),NOSPLIT|NOFRAME,$0-0
	PUSH_REGS_HOST_TO_ABI0()
	ADJSP	$8
	CALL	forgoM0Call<>(SB)
	CALL	·forgoThreadDone(SB)
	ADJSP	$-8
	POP_REGS_HOST_TO_ABI0()
	XORL	AX, AX
	RET

// forgoM0Call<> records where x_cgo_forgo_m0_exit returns to (the stack
// pointer, which points at the return address) and calls fn(0).
TEXT forgoM0Call<>(SB),NOSPLIT|NOFRAME,$0-0
	LEAQ	·forgoM0SP(SB), AX
	MOVQ	SP, (AX)
	ADJSP	$8		// align SP for the C call
	MOVQ	DI, AX
	XORL	DI, DI
	CALL	AX
	ADJSP	$-8
	RET

// x_cgo_forgo_m0_exit returns the runtime's first thread to
// x_cgo_forgo_m0_main. It runs on that thread's system stack, below
// forgoM0Call<>'s frame.
TEXT ·x_cgo_forgo_m0_exit(SB),NOSPLIT|NOFRAME,$0-0
	LEAQ	·forgoM0SP(SB), AX
	MOVQ	(AX), SP
	RET
