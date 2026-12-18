// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

#include "textflag.h"

TEXT ·fgo_gpu_objc_msgSend_trampoline(SB),NOSPLIT,$0-0
	JMP	fgo_gpu_objc_msgSend(SB)
TEXT ·fgo_gpu_objc_getClass_trampoline(SB),NOSPLIT,$0-0
	JMP	fgo_gpu_objc_getClass(SB)
TEXT ·fgo_gpu_sel_registerName_trampoline(SB),NOSPLIT,$0-0
	JMP	fgo_gpu_sel_registerName(SB)
TEXT ·fgo_gpu_objc_autoreleasePoolPush_trampoline(SB),NOSPLIT,$0-0
	JMP	fgo_gpu_objc_autoreleasePoolPush(SB)
TEXT ·fgo_gpu_objc_autoreleasePoolPop_trampoline(SB),NOSPLIT,$0-0
	JMP	fgo_gpu_objc_autoreleasePoolPop(SB)
TEXT ·fgo_gpu_MTLCreateSystemDefaultDevice_trampoline(SB),NOSPLIT,$0-0
	JMP	fgo_gpu_MTLCreateSystemDefaultDevice(SB)
TEXT ·fgo_gpu_CGMainDisplayID_trampoline(SB),NOSPLIT,$0-0
	JMP	fgo_gpu_CGMainDisplayID(SB)
TEXT ·fgo_gpu_CFStringCreateWithBytes_trampoline(SB),NOSPLIT,$0-0
	JMP	fgo_gpu_CFStringCreateWithBytes(SB)
