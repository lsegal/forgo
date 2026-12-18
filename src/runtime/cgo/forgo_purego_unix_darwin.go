// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.runtimecgopurego && darwin && (amd64 || arm64)

package cgo

import "unsafe"

// C library functions for forgo_purego_unix.go.

//go:cgo_import_dynamic _cgo_forgo_libc_cxa_atexit __cxa_atexit "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_malloc malloc "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_realloc realloc "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_free free "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_pthread_mutex_init pthread_mutex_init "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_pthread_mutex_lock pthread_mutex_lock "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_pthread_mutex_trylock pthread_mutex_trylock "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_pthread_mutex_unlock pthread_mutex_unlock "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_pthread_join pthread_join "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_pthread_detach pthread_detach "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_pthread_key_delete pthread_key_delete "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_sigaction sigaction "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_mmap mmap "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_munmap munmap "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_mprotect mprotect "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_sysconf sysconf "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_signal signal "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic _cgo_forgo_libc_raise raise "/usr/lib/libSystem.B.dylib"

//go:linkname _cgo_forgo_libc_cxa_atexit _cgo_forgo_libc_cxa_atexit
var _cgo_forgo_libc_cxa_atexit byte
var forgo_libc_cxa_atexit = unsafe.Pointer(&_cgo_forgo_libc_cxa_atexit)

//go:linkname _cgo_forgo_libc_malloc _cgo_forgo_libc_malloc
var _cgo_forgo_libc_malloc byte
var forgo_libc_malloc = unsafe.Pointer(&_cgo_forgo_libc_malloc)

//go:linkname _cgo_forgo_libc_realloc _cgo_forgo_libc_realloc
var _cgo_forgo_libc_realloc byte
var forgo_libc_realloc = unsafe.Pointer(&_cgo_forgo_libc_realloc)

//go:linkname _cgo_forgo_libc_free _cgo_forgo_libc_free
var _cgo_forgo_libc_free byte
var forgo_libc_free = unsafe.Pointer(&_cgo_forgo_libc_free)

//go:linkname _cgo_forgo_libc_pthread_mutex_init _cgo_forgo_libc_pthread_mutex_init
var _cgo_forgo_libc_pthread_mutex_init byte
var forgo_libc_pthread_mutex_init = unsafe.Pointer(&_cgo_forgo_libc_pthread_mutex_init)

//go:linkname _cgo_forgo_libc_pthread_mutex_lock _cgo_forgo_libc_pthread_mutex_lock
var _cgo_forgo_libc_pthread_mutex_lock byte
var forgo_libc_pthread_mutex_lock = unsafe.Pointer(&_cgo_forgo_libc_pthread_mutex_lock)

//go:linkname _cgo_forgo_libc_pthread_mutex_trylock _cgo_forgo_libc_pthread_mutex_trylock
var _cgo_forgo_libc_pthread_mutex_trylock byte
var forgo_libc_pthread_mutex_trylock = unsafe.Pointer(&_cgo_forgo_libc_pthread_mutex_trylock)

//go:linkname _cgo_forgo_libc_pthread_mutex_unlock _cgo_forgo_libc_pthread_mutex_unlock
var _cgo_forgo_libc_pthread_mutex_unlock byte
var forgo_libc_pthread_mutex_unlock = unsafe.Pointer(&_cgo_forgo_libc_pthread_mutex_unlock)

//go:linkname _cgo_forgo_libc_pthread_join _cgo_forgo_libc_pthread_join
var _cgo_forgo_libc_pthread_join byte
var forgo_libc_pthread_join = unsafe.Pointer(&_cgo_forgo_libc_pthread_join)

//go:linkname _cgo_forgo_libc_pthread_detach _cgo_forgo_libc_pthread_detach
var _cgo_forgo_libc_pthread_detach byte
var forgo_libc_pthread_detach = unsafe.Pointer(&_cgo_forgo_libc_pthread_detach)

//go:linkname _cgo_forgo_libc_pthread_key_delete _cgo_forgo_libc_pthread_key_delete
var _cgo_forgo_libc_pthread_key_delete byte
var forgo_libc_pthread_key_delete = unsafe.Pointer(&_cgo_forgo_libc_pthread_key_delete)

//go:linkname _cgo_forgo_libc_sigaction _cgo_forgo_libc_sigaction
var _cgo_forgo_libc_sigaction byte
var forgo_libc_sigaction = unsafe.Pointer(&_cgo_forgo_libc_sigaction)

//go:linkname _cgo_forgo_libc_mmap _cgo_forgo_libc_mmap
var _cgo_forgo_libc_mmap byte
var forgo_libc_mmap = unsafe.Pointer(&_cgo_forgo_libc_mmap)

//go:linkname _cgo_forgo_libc_munmap _cgo_forgo_libc_munmap
var _cgo_forgo_libc_munmap byte
var forgo_libc_munmap = unsafe.Pointer(&_cgo_forgo_libc_munmap)

//go:linkname _cgo_forgo_libc_mprotect _cgo_forgo_libc_mprotect
var _cgo_forgo_libc_mprotect byte
var forgo_libc_mprotect = unsafe.Pointer(&_cgo_forgo_libc_mprotect)

//go:linkname _cgo_forgo_libc_sysconf _cgo_forgo_libc_sysconf
var _cgo_forgo_libc_sysconf byte
var forgo_libc_sysconf = unsafe.Pointer(&_cgo_forgo_libc_sysconf)

//go:linkname _cgo_forgo_libc_signal _cgo_forgo_libc_signal
var _cgo_forgo_libc_signal byte
var forgo_libc_signal = unsafe.Pointer(&_cgo_forgo_libc_signal)

//go:linkname _cgo_forgo_libc_raise _cgo_forgo_libc_raise
var _cgo_forgo_libc_raise byte
var forgo_libc_raise = unsafe.Pointer(&_cgo_forgo_libc_raise)

const (
	forgoPthreadCreateJoinable = 1
	forgoSIGURG                = 16
	forgoSCPageSize            = 29 // _SC_PAGESIZE
	forgoMAP_ANON              = 0x1000
)
