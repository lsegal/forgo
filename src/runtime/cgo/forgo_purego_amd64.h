// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Macros for ForGo's C-callable entry points in the pure Go runtime/cgo.
// Include after abi_amd64.h.

// FORGO_C_TO_GO defines the C function name(arg), with arg in the register
// argreg, which calls the Go function fn(arg) without a g.
#define FORGO_C_TO_GO(name, fn, argreg) \
TEXT name(SB),NOSPLIT|NOFRAME,$0-0; \
	PUSH_REGS_HOST_TO_ABI0(); \
	ADJSP	$8; \
	MOVQ	argreg, 0(SP); \
	CALL	fn(SB); \
	ADJSP	$-8; \
	POP_REGS_HOST_TO_ABI0(); \
	RET
