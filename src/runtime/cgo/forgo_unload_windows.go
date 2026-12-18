// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !goexperiment.runtimecgopurego

package cgo

import _ "unsafe" // for go:linkname

// Enables unloading the library; see gcc_libinit_windows.c and
// runtime/forgo_unload.go.

//go:cgo_import_static x_cgo_forgo_lib_init
//go:linkname x_cgo_forgo_lib_init x_cgo_forgo_lib_init
//go:linkname _cgo_forgo_lib_init _cgo_forgo_lib_init
var x_cgo_forgo_lib_init byte
var _cgo_forgo_lib_init = &x_cgo_forgo_lib_init
