// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build linux && cgo

package gpu

// A Vulkan driver is C code that expects the C library to own the
// process's threads and thread-local storage, which only a cgo binary
// sets up, so on Linux the Vulkan device uses cgo for dlopen and for
// calling Vulkan functions. Every Vulkan function takes and returns
// integers and pointers only, which pass in integer registers on the
// 64-bit platforms Vulkan() supports, so fgo_vk_call can call any of
// them through a function pointer taking uintptr_t arguments.

/*
#cgo LDFLAGS: -ldl
#include <dlfcn.h>
#include <stdint.h>

typedef uintptr_t U;

static U fgo_vk_load(void) {
	void *h = dlopen("libvulkan.so.1", RTLD_NOW | RTLD_LOCAL);
	if (h == NULL) {
		h = dlopen("libvulkan.so", RTLD_NOW | RTLD_LOCAL);
	}
	if (h == NULL) {
		return 0;
	}
	return (U)dlsym(h, "vkGetInstanceProcAddr");
}

static U fgo_vk_call(U fn, U *a, int n) {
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
	}
	return 0;
}
*/
import "C"

import (
	"errors"
	"unsafe"
)

// vkLoad loads the Vulkan loader and returns vkGetInstanceProcAddr.
func vkLoad() (uintptr, error) {
	p := uintptr(C.fgo_vk_load())
	if p == 0 {
		return 0, errors.New("gpu: cannot load the Vulkan loader (libvulkan.so.1)")
	}
	return p, nil
}

// vkCall calls the Vulkan function fn, which takes at most 10 arguments.
// Pointers in args must point to memory that stays in place for the
// call, such as cmem's.
func vkCall(fn uintptr, args ...uintptr) uintptr {
	if len(args) > 10 {
		panic("gpu: too many Vulkan arguments")
	}
	var a [10]C.uintptr_t
	for i, v := range args {
		a[i] = C.uintptr_t(v)
	}
	return uintptr(C.fgo_vk_call(C.uintptr_t(fn), (*C.uintptr_t)(unsafe.Pointer(&a[0])), C.int(len(args))))
}
