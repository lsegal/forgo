// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.runtimecgopurego && ((linux && !android) || darwin || freebsd) && (amd64 || arm64)

// ForGo's hooks for libraries (-buildmode=c-shared and c-archive) in the
// pure Go runtime/cgo, and telling another forgo runtime's signal handler
// from a C one. This is gcc_forgo_multiruntime.c in Go; see there, and
// runtime/forgo_multiruntime_unix.go.

package cgo

import (
	"internal/abi"
	"internal/runtime/atomic"
	"unsafe"
)

// x_cgo_forgo_lib_hooks is runtime._cgo_forgo_lib_hooks; see
// forgo_purego_multiruntime_*.s. The C implementation of runtime/cgo fills in the
// hooks statically, but executables, which never call them, would then link
// them and the C library functions they use (such as dlopen, which warns
// when linked statically). Only runtime.libInit calls this.
func x_cgo_forgo_lib_hooks()

// forgoLibHooks fills in the runtime's hooks for libraries. It runs from
// runtime.libInit, without a g.
//
//go:nosplit
//go:norace
func forgoLibHooks() {
	forgoUnloadHooks()
	forgoSetSigHandlerHook = abi.FuncPCABI0(x_cgo_forgo_setsighandler)
	forgoIsGoSigHandlerHook = abi.FuncPCABI0(x_cgo_forgo_isgosighandler)
}

//go:linkname forgoSetSigHandlerHook runtime._cgo_forgo_setsighandler
//go:linkname forgoIsGoSigHandlerHook runtime._cgo_forgo_isgosighandler
var (
	forgoSetSigHandlerHook  uintptr
	forgoIsGoSigHandlerHook uintptr
)

func x_cgo_forgo_setsighandler()
func x_cgo_forgo_isgosighandler()

// forgoSigHandler is the signal handler this module's Go runtime installs
// for os/signal.Notify, or 0 before it has installed one. Another runtime
// reads it through _forgo_cgo_sighandler, the only symbol this exports for
// it, which it only ever looks up with dlsym on this module's own handle.
var forgoSigHandler uintptr

//go:cgo_export_static _forgo_cgo_sighandler
//go:cgo_export_dynamic _forgo_cgo_sighandler

// forgoSetSigHandler is x_cgo_forgo_setsighandler: it records the handler
// this module's runtime installed.
//
//go:nosplit
//go:norace
func forgoSetSigHandler(fn *uintptr) {
	atomic.StoreReluintptr(&forgoSigHandler, *fn)
}

// dlInfo is Dl_info.
type dlInfo struct {
	fname, fbase, sname, saddr uintptr
}

//go:nosplit
//go:norace
//go:nocheckptr
func forgoDladdr(p uintptr, info *dlInfo) bool {
	return int32(asmcgocallNoG(uintptr(forgo_libc_dladdr), p, uintptr(unsafe.Pointer(info)), 0, 0, 0, 0)) != 0
}

const forgoSigHandlerSym = "_forgo_cgo_sighandler\x00"

// forgoIsGoSigHandler is x_cgo_forgo_isgosighandler: it sets arg[1] to 1
// when the signal handler arg[0] is the one another forgo runtime's library
// installed for Notify, and to 0 for anything else, such as a C handler or
// an upstream Go runtime.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoIsGoSigHandler(arg *[2]uintptr) {
	arg[1] = 0
	var info, symInfo dlInfo
	tsanAcquireNoG()
	if !forgoDladdr(arg[0], &info) || info.fname == 0 {
		// A runtime that can be unloaded installs its handler through a
		// stub outside its module (see forgo_purego_unix.go); look the
		// module up by the handler behind the stub instead.
		h := forgoSigStubOwner(arg[0])
		if h == 0 || !forgoDladdr(h, &info) || info.fname == 0 {
			tsanReleaseNoG()
			return
		}
	}
	h := asmcgocallNoG(uintptr(forgo_libc_dlopen), info.fname, forgoRTLD_LAZY|forgoRTLD_NOLOAD, 0, 0, 0, 0)
	if h != 0 {
		get := asmcgocallNoG(uintptr(forgo_libc_dlsym), h, uintptr(unsafe.Pointer(unsafe.StringData(forgoSigHandlerSym))), 0, 0, 0, 0)
		// The answer must come from the module that holds the handler,
		// not one that the loader found by name or among its
		// dependencies.
		if get != 0 && forgoDladdr(get, &symInfo) && symInfo.fbase == info.fbase && asmcgocallNoG(get, 0, 0, 0, 0, 0, 0) == arg[0] {
			arg[1] = 1
		}
		asmcgocallNoG(uintptr(forgo_libc_dlclose), h, 0, 0, 0, 0, 0)
	}
	tsanReleaseNoG()
}
