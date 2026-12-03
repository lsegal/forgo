// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build linux && cgo

package gpu

import "errors"

// On Linux the Vulkan device loads the loader with dlopen and calls it
// through cgo (ccall_linux.go), because a Vulkan driver runs as C code
// inside the process.

// vkLoad loads the Vulkan loader and returns vkGetInstanceProcAddr.
func vkLoad() (uintptr, error) {
	lib, err := cLibrary("libvulkan.so.1", "libvulkan.so")
	if err != nil {
		return 0, errors.New("gpu: cannot load the Vulkan loader (libvulkan.so.1)")
	}
	p := cSymbol(lib, "vkGetInstanceProcAddr")
	if p == 0 {
		return 0, errors.New("gpu: no vkGetInstanceProcAddr in libvulkan.so.1")
	}
	return p, nil
}

// vkCall calls the Vulkan function fn. Pointers in args must point to
// memory that stays in place for the call, such as cmem's.
func vkCall(fn uintptr, args ...uintptr) uintptr { return cCall(fn, args...) }
