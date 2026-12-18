// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.runtimecgopurego && windows && (amd64 || arm64)

// Unloading a c-shared library (FreeLibrary) with the pure Go runtime/cgo.
// This is the forgo part of gcc_libinit_windows.c in Go; see
// runtime/forgo_unload.go for the whole sequence.
//
// The C implementation's destructor is a C function that the DLL's C
// runtime runs when the DLL is detached. Here x_cgo_forgo_lib_init registers
// x_cgo_forgo_fini with the DLL's own atexit, from the C runtime's DLL
// startup code, which runs it at the same point.

package cgo

import (
	"internal/abi"
	"internal/runtime/atomic"
	"unsafe"
)

// x_cgo_forgo_lib_hooks is runtime._cgo_forgo_lib_hooks; see
// forgo_purego_multiruntime.go. Only runtime.libInit calls it.
func x_cgo_forgo_lib_hooks()

// C-callable assembly entry points; see forgo_purego_windows_*.s.
func x_cgo_forgo_lib_init()
func x_cgo_forgo_fini()

//go:linkname forgoLibInitHook _cgo_forgo_lib_init
var forgoLibInitHook uintptr

// forgoLibHooks fills in the runtime's hooks for libraries. It runs from
// runtime.libInit, without a g.
//
//go:nosplit
//go:norace
func forgoLibHooks() {
	forgoLibInitHook = abi.FuncPCABI0(x_cgo_forgo_lib_init)
}

// The DLL's atexit, which the C runtime's DLL startup code defines to run
// functions when the DLL is detached. Only forgoLibInit refers to it, so
// only libraries link it.
//
//go:cgo_import_static atexit
//go:linkname _cgo_forgo_atexit atexit
var _cgo_forgo_atexit byte

//go:cgo_import_dynamic _cgo_forgo_GetModuleHandleA GetModuleHandleA%1 "kernel32.dll"
//go:cgo_import_dynamic _cgo_forgo_GetProcAddress GetProcAddress%2 "kernel32.dll"
//go:cgo_import_dynamic _cgo_forgo_TlsFree TlsFree%1 "kernel32.dll"
//go:cgo_import_dynamic _cgo_forgo_VirtualFree VirtualFree%3 "kernel32.dll"

//go:linkname _cgo_forgo_GetModuleHandleA _cgo_forgo_GetModuleHandleA
//go:linkname _cgo_forgo_GetProcAddress _cgo_forgo_GetProcAddress
//go:linkname _cgo_forgo_TlsFree _cgo_forgo_TlsFree
//go:linkname _cgo_forgo_VirtualFree _cgo_forgo_VirtualFree
var (
	_cgo_forgo_GetModuleHandleA unsafe.Pointer
	_cgo_forgo_GetProcAddress   unsafe.Pointer
	_cgo_forgo_TlsFree          unsafe.Pointer
	_cgo_forgo_VirtualFree      unsafe.Pointer
)

const forgoMEM_RELEASE = 0x8000

var forgoUnloadFn uintptr // runtime.forgoUnloadCallback

// forgoUnloadArg is filled in by runtime.forgoUnload.
// Keep in sync with forgoUnloadArg in runtime/forgo_unload.go.
type forgoUnloadArg struct {
	ok          uintptr
	regions     uintptr
	nregions    uintptr
	regionsSize uintptr
	tlsKey      uintptr
	sigstub     uintptr // unused on Windows
}

// forgoLibInit is x_cgo_forgo_lib_init: it enables unloading. fn is the Go
// function that runs the teardown. Called before the runtime starts,
// without a g.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoLibInit(fn uintptr) {
	if int32(asmcgocallNoG(uintptr(unsafe.Pointer(&_cgo_forgo_atexit)), abi.FuncPCABI0(x_cgo_forgo_fini), 0, 0, 0, 0, 0)) != 0 {
		return // no destructor; the library stays loaded, as before
	}
	forgoUnloadFn = fn
}

const (
	forgoNtdll       = "ntdll.dll\x00"
	forgoDllShutdown = "RtlDllShutdownInProgress\x00"
)

var forgoUnloadArgs forgoUnloadArg

// forgoDllShutdownInProgress reports whether the process is exiting.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoDllShutdownInProgress() bool {
	ntdll := asmcgocallNoG(uintptr(_cgo_forgo_GetModuleHandleA), uintptr(unsafe.Pointer(unsafe.StringData(forgoNtdll))), 0, 0, 0, 0, 0)
	if ntdll == 0 {
		return false
	}
	shutdown := asmcgocallNoG(uintptr(_cgo_forgo_GetProcAddress), ntdll, uintptr(unsafe.Pointer(unsafe.StringData(forgoDllShutdown))), 0, 0, 0, 0)
	return shutdown != 0 && uint8(asmcgocallNoG(shutdown, 0, 0, 0, 0, 0, 0)) != 0
}

// forgoFini is x_cgo_forgo_fini, the library's destructor. It runs on the
// thread that unloads the library, or exits the process, without a g.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoFini() {
	crosscall2 := atomic.Loaduintptr(&x_crosscall2_ptr)
	if forgoUnloadFn == 0 || crosscall2 == 0 {
		return
	}
	// At process exit the other threads are already gone; leave the
	// runtime alone, as it always has been.
	if forgoDllShutdownInProgress() {
		return
	}
	// Wait for the runtime to start; crosscall2 needs no context.
	cgoWaitRuntimeInit()

	// Not on the stack, which this nosplit function can't spare; only
	// the loader calls it, one library at a time.
	a := &forgoUnloadArgs
	asmcgocallNoG(crosscall2, forgoUnloadFn, uintptr(unsafe.Pointer(a)), unsafe.Sizeof(*a), 0, 0, 0)
	if a.ok == 0 {
		return
	}
	if a.tlsKey != 0 {
		asmcgocallNoG(uintptr(_cgo_forgo_TlsFree), a.tlsKey-1, 0, 0, 0, 0, 0)
	}
	for i := uintptr(0); i < a.nregions; i++ {
		r := (*[2]uintptr)(unsafe.Pointer(a.regions + 2*i*unsafe.Sizeof(uintptr(0))))
		asmcgocallNoG(uintptr(_cgo_forgo_VirtualFree), r[0], 0, forgoMEM_RELEASE, 0, 0, 0)
	}
	if a.regions != 0 {
		asmcgocallNoG(uintptr(_cgo_forgo_VirtualFree), a.regions, 0, forgoMEM_RELEASE, 0, 0, 0)
	}
}
