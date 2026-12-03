// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build linux && cgo

package gpu

// A GPU driver (Vulkan, CUDA) is C code that expects the C library to
// own the process's threads and thread-local storage, which only a cgo
// binary sets up, so on Linux the GPU devices use cgo for dlopen and for
// calling driver functions. Every Vulkan and CUDA driver function the
// devices call takes and returns integers and pointers only, which pass
// in integer registers on the 64-bit platforms the devices support, so
// fgo_c_call can call any of them through a function pointer taking
// uintptr_t arguments.

/*
#cgo LDFLAGS: -ldl
#include <dlfcn.h>
#include <stdint.h>
#include <stdlib.h>

typedef uintptr_t U;

static U fgo_dlopen(const char *name) {
	return (U)dlopen(name, RTLD_NOW | RTLD_LOCAL);
}

static const char *fgo_dlerror(void) {
	return dlerror();
}

static U fgo_dlsym(U h, const char *name) {
	return (U)dlsym((void *)h, name);
}

static U fgo_c_call(U fn, U *a, int n) {
	switch (n) {
	case 0: return ((U (*)(void))fn)();
	case 1: return ((U (*)(U))fn)(a[0]);
	case 2: return ((U (*)(U, U))fn)(a[0], a[1]);
	case 3: return ((U (*)(U, U, U))fn)(a[0], a[1], a[2]);
	case 4: return ((U (*)(U, U, U, U))fn)(a[0], a[1], a[2], a[3]);
	case 5: return ((U (*)(U, U, U, U, U))fn)(a[0], a[1], a[2], a[3], a[4]);
	case 6: return ((U (*)(U, U, U, U, U, U))fn)(a[0], a[1], a[2], a[3], a[4], a[5]);
	case 7: return ((U (*)(U, U, U, U, U, U, U))fn)(a[0], a[1], a[2], a[3], a[4], a[5], a[6]);
	case 8: return ((U (*)(U, U, U, U, U, U, U, U))fn)(a[0], a[1], a[2], a[3], a[4], a[5], a[6], a[7]);
	case 9: return ((U (*)(U, U, U, U, U, U, U, U, U))fn)(a[0], a[1], a[2], a[3], a[4], a[5], a[6], a[7], a[8]);
	case 10: return ((U (*)(U, U, U, U, U, U, U, U, U, U))fn)(a[0], a[1], a[2], a[3], a[4], a[5], a[6], a[7], a[8], a[9]);
	case 11: return ((U (*)(U, U, U, U, U, U, U, U, U, U, U))fn)(a[0], a[1], a[2], a[3], a[4], a[5], a[6], a[7], a[8], a[9], a[10]);
	case 12: return ((U (*)(U, U, U, U, U, U, U, U, U, U, U, U))fn)(a[0], a[1], a[2], a[3], a[4], a[5], a[6], a[7], a[8], a[9], a[10], a[11]);
	}
	return 0;
}
*/
import "C"

import (
	"errors"
	"unsafe"
)

// cLibrary loads the first of the shared libraries names that dlopen
// finds and returns a handle to it. Its error is dlopen's for names[0].
func cLibrary(names ...string) (uintptr, error) {
	var err error
	for i, name := range names {
		s := C.CString(name)
		h := uintptr(C.fgo_dlopen(s))
		C.free(unsafe.Pointer(s))
		if h != 0 {
			return h, nil
		}
		if i == 0 {
			err = errors.New(C.GoString(C.fgo_dlerror()))
		}
	}
	return 0, err
}

// cSymbol returns the address of the function name in the library lib,
// or 0 if it has none.
func cSymbol(lib uintptr, name string) uintptr {
	s := C.CString(name)
	defer C.free(unsafe.Pointer(s))
	return uintptr(C.fgo_dlsym(C.uintptr_t(lib), s))
}

// cCall calls the C function fn, which takes at most 12 arguments.
// Pointers in args must point to memory that stays in place for the
// call, such as cmem's.
func cCall(fn uintptr, args ...uintptr) uintptr {
	if len(args) > 12 {
		panic("gpu: too many C arguments")
	}
	var a [12]C.uintptr_t
	for i, v := range args {
		a[i] = C.uintptr_t(v)
	}
	return uintptr(C.fgo_c_call(C.uintptr_t(fn), (*C.uintptr_t)(unsafe.Pointer(&a[0])), C.int(len(args))))
}
