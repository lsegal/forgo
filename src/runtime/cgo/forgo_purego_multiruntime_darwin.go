// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.runtimecgopurego && darwin && (amd64 || arm64)

package cgo

import "unsafe"

// C library functions for forgo_purego_multiruntime.go.

//go:cgo_import_dynamic _cgo_forgo_libc_dladdr dladdr "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_dlopen dlopen "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_dlsym dlsym "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_dlclose dlclose "/usr/lib/libSystem.B.dylib"

//go:linkname _cgo_forgo_libc_dladdr _cgo_forgo_libc_dladdr
var _cgo_forgo_libc_dladdr byte
var forgo_libc_dladdr = unsafe.Pointer(&_cgo_forgo_libc_dladdr)

//go:linkname _cgo_forgo_libc_dlopen _cgo_forgo_libc_dlopen
var _cgo_forgo_libc_dlopen byte
var forgo_libc_dlopen = unsafe.Pointer(&_cgo_forgo_libc_dlopen)

//go:linkname _cgo_forgo_libc_dlsym _cgo_forgo_libc_dlsym
var _cgo_forgo_libc_dlsym byte
var forgo_libc_dlsym = unsafe.Pointer(&_cgo_forgo_libc_dlsym)

//go:linkname _cgo_forgo_libc_dlclose _cgo_forgo_libc_dlclose
var _cgo_forgo_libc_dlclose byte
var forgo_libc_dlclose = unsafe.Pointer(&_cgo_forgo_libc_dlclose)

const (
	forgoRTLD_LAZY   = 0x1
	forgoRTLD_NOLOAD = 0x10
)
