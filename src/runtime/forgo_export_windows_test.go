// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Export guts for testing.

package runtime

import (
	"internal/goarch"
	"internal/runtime/sys"
	"unsafe"
)

const (
	stackPaint     = 0x5a5aa5a5
	stackPaintSkip = 256 // room for PaintStack's own frame
)

// PaintStack fills the n bytes below the caller's frame with a pattern, for
// StackPaintDepth. The caller's stack must have more than n bytes left.
//
//go:nosplit
//go:noinline
func PaintStack(n uintptr) {
	sp := sys.GetCallerSP()
	for p := sp - n; p < sp-stackPaintSkip; p += goarch.PtrSize {
		*(*uintptr)(unsafe.Pointer(p)) = stackPaint
	}
}

// StackPaintDepth returns how far below the caller's frame the stack has been
// written since the same caller called PaintStack(n). It returns n if the
// whole painted area may have been used.
//
//go:nosplit
//go:noinline
func StackPaintDepth(n uintptr) uintptr {
	sp := sys.GetCallerSP()
	p := sp - n
	for p < sp-stackPaintSkip && *(*uintptr)(unsafe.Pointer(p)) == stackPaint {
		p += goarch.PtrSize
	}
	return sp - p
}
