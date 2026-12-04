// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import (
	"internal/syscall/windows/sysdll"
	"syscall"
)

// On Windows the GPU devices need no cgo: they load their driver's DLL
// from the system directory and call it with syscall.SyscallN.

// cLibrary loads the first of the system DLLs names that exists and
// returns a handle to it.
func cLibrary(names ...string) (uintptr, error) {
	var err error
	for _, name := range names {
		var dll *syscall.DLL
		if dll, err = syscall.LoadDLL(sysdll.Add(name)); err == nil {
			return uintptr(dll.Handle), nil
		}
	}
	return 0, err
}

// cSymbol returns the address of the function name in the DLL lib, or 0
// if it has none.
func cSymbol(lib uintptr, name string) uintptr {
	p, err := syscall.GetProcAddress(syscall.Handle(lib), name)
	if err != nil {
		return 0
	}
	return p
}

// cCall calls the C function fn. Pointers in args must point to memory
// that stays in place for the call, such as cmem's.
func cCall(fn uintptr, args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(fn, args...)
	return r
}
