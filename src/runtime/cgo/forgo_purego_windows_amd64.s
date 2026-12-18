// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.runtimecgopurego

// C-callable entry points for forgo_purego_windows.go.

#include "textflag.h"
#include "abi_amd64.h"
#include "forgo_purego_amd64.h"

FORGO_C_TO_GO(·x_cgo_forgo_lib_hooks, ·forgoLibHooks, CX)
FORGO_C_TO_GO(·x_cgo_forgo_lib_init, ·forgoLibInit, CX)
FORGO_C_TO_GO(·x_cgo_forgo_fini, ·forgoFini, CX)

GLOBL _cgo_forgo_lib_hooks(SB), NOPTR, $8
DATA _cgo_forgo_lib_hooks+0(SB)/8, $·x_cgo_forgo_lib_hooks(SB)
