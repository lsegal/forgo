// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import (
	"errors"
	"internal/syscall/windows/sysdll"
	"syscall"
)

// On Windows the Vulkan device needs no cgo: it loads vulkan-1.dll from
// the system directory and calls it with syscall.SyscallN.

// vkLoad loads the Vulkan loader and returns vkGetInstanceProcAddr.
func vkLoad() (uintptr, error) {
	dll, err := syscall.LoadDLL(sysdll.Add("vulkan-1.dll"))
	if err != nil {
		return 0, errors.New("gpu: cannot load the Vulkan loader (vulkan-1.dll): " + err.Error())
	}
	p, err := dll.FindProc("vkGetInstanceProcAddr")
	if err != nil {
		return 0, errors.New("gpu: no vkGetInstanceProcAddr in vulkan-1.dll")
	}
	return p.Addr(), nil
}

// vkCall calls the Vulkan function fn. Pointers in args must point to
// memory that stays in place for the call, such as cmem's.
func vkCall(fn uintptr, args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(fn, args...)
	return r
}
