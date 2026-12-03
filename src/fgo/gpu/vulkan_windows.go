// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import "errors"

// On Windows the Vulkan device needs no cgo: it loads vulkan-1.dll from
// the system directory and calls it with syscall.SyscallN
// (ccall_windows.go).

// vkLoad loads the Vulkan loader and returns vkGetInstanceProcAddr.
func vkLoad() (uintptr, error) {
	lib, err := cLibrary("vulkan-1.dll")
	if err != nil {
		return 0, errors.New("gpu: cannot load the Vulkan loader (vulkan-1.dll): " + err.Error())
	}
	p := cSymbol(lib, "vkGetInstanceProcAddr")
	if p == 0 {
		return 0, errors.New("gpu: no vkGetInstanceProcAddr in vulkan-1.dll")
	}
	return p, nil
}

// vkCall calls the Vulkan function fn. Pointers in args must point to
// memory that stays in place for the call, such as cmem's.
func vkCall(fn uintptr, args ...uintptr) uintptr { return cCall(fn, args...) }
