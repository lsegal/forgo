// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Macros for ForGo's C-callable entry points in the pure Go runtime/cgo.
// Include after abi_arm64.h.

#define FORGO_PROLOGUE \
	SUB	$208, RSP; \
	SAVE_R19_TO_R28(8*6); \
	SAVE_F8_TO_F15(8*16); \
	STP	(R29, R30), (8*24)(RSP); \
	ADD	$(8*24), RSP, R29; \
	MOVD	ZR, g

#define FORGO_EPILOGUE \
	RESTORE_R19_TO_R28(8*6); \
	RESTORE_F8_TO_F15(8*16); \
	LDP	(8*24)(RSP), (R29, R30); \
	ADD	$208, RSP

// FORGO_C_TO_GO defines the C function name(arg), which calls the Go
// function fn(arg) without a g.
#define FORGO_C_TO_GO(name, fn) \
TEXT name(SB),NOSPLIT|NOFRAME,$0-0; \
	FORGO_PROLOGUE; \
	MOVD	R0, 8(RSP); \
	MOVD	$fn(SB), R9; \
	BL	(R9); \
	FORGO_EPILOGUE; \
	RET
