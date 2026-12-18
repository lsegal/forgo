// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.runtimecgopurego && ((linux && !android) || darwin || freebsd) && arm64

// C-callable entry points for forgo_purego_multiruntime.go.

#include "textflag.h"
#include "abi_arm64.h"
#include "forgo_purego_arm64.h"

FORGO_C_TO_GO(·x_cgo_forgo_lib_hooks, ·forgoLibHooks)
FORGO_C_TO_GO(·x_cgo_forgo_setsighandler, ·forgoSetSigHandler)
FORGO_C_TO_GO(·x_cgo_forgo_isgosighandler, ·forgoIsGoSigHandler)

GLOBL _cgo_forgo_lib_hooks(SB), NOPTR, $8
DATA _cgo_forgo_lib_hooks+0(SB)/8, $·x_cgo_forgo_lib_hooks(SB)

// uintptr_t _forgo_cgo_sighandler(void) returns forgoSigHandler.
TEXT _forgo_cgo_sighandler(SB),NOSPLIT|NOFRAME,$0-0
	// Global accesses clobber R27 (callee-saved in the C ABI) under
	// -dynlink; keep it in caller-saved R9.
	MOVD	R27, R9
	MOVD	$·forgoSigHandler(SB), R0
	LDAR	(R0), R0
	MOVD	R9, R27
	RET
