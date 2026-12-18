// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.runtimecgopurego && ((linux && !android) || darwin || freebsd) && amd64

// C-callable entry points for forgo_purego_multiruntime.go.

#include "textflag.h"
#include "abi_amd64.h"
#include "forgo_purego_amd64.h"

FORGO_C_TO_GO(·x_cgo_forgo_lib_hooks, ·forgoLibHooks, DI)
FORGO_C_TO_GO(·x_cgo_forgo_setsighandler, ·forgoSetSigHandler, DI)
FORGO_C_TO_GO(·x_cgo_forgo_isgosighandler, ·forgoIsGoSigHandler, DI)

GLOBL _cgo_forgo_lib_hooks(SB), NOPTR, $8
DATA _cgo_forgo_lib_hooks+0(SB)/8, $·x_cgo_forgo_lib_hooks(SB)

// uintptr_t _forgo_cgo_sighandler(void) returns forgoSigHandler.
TEXT _forgo_cgo_sighandler(SB),NOSPLIT|NOFRAME,$0-0
	// LEAQ, not MOVQ from the symbol, which clobbers R15 (callee-saved
	// in the C ABI) when dynamic linking rewrites global accesses.
	LEAQ	·forgoSigHandler(SB), AX
	MOVQ	(AX), AX
	RET
