// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.runtimecgopurego && unix && !(((linux && !android) || darwin) && (amd64 || arm64))

// Where a c-shared library cannot be unloaded (see runtime.forgoUnloadable),
// the pure Go runtime/cgo starts threads as upstream does.

package cgo

import "unsafe"

//go:nosplit
func forgoUnloadHooks() {}

//go:nosplit
func forgoThreadCreate(thread *uintptr, attr *pthreadAttr, pfn, arg uintptr) (int32, bool) {
	return 0, false
}

//go:nosplit
func forgoSysThreadCreate(fn unsafe.Pointer) (int32, bool) { return 0, false }

//go:nosplit
func forgoThreadDone() {}

func forgoNoteLoaded() {}

//go:nosplit
func forgoSigStubOwner(h uintptr) uintptr { return 0 }
