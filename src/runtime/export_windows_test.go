// Copyright 2014 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Export guts for testing.

package runtime

import (
	"internal/abi"
	"internal/runtime/sys"
	"internal/runtime/syscall/windows"
	"unsafe"
)

var (
	OsYield                 = osyield
	TimeBeginPeriodRetValue = &timeBeginPeriodRetValue
)

func NumberOfProcessors() int32 {
	var info windows.SystemInfo
	stdcall(_GetSystemInfo, uintptr(unsafe.Pointer(&info)))
	return int32(info.NumberOfProcessors)
}

func GetCallerFp() uintptr {
	return getcallerfp()
}

const (
	ContextAll       = windows.CONTEXT_ALL
	ContextAllXState = windows.CONTEXT_ALL | windows.CONTEXT_XSTATE

	ErrorNotSupported       = windows.ERROR_NOT_SUPPORTED
	ErrorInvalidParameter   = windows.ERROR_INVALID_PARAMETER
	ErrorInsufficientBuffer = windows.ERROR_INSUFFICIENT_BUFFER
)

func StackSystem() uintptr { return stackSystem }
func StackGuard() uintptr  { return stackGuard }
func FixedStack() uintptr  { return uintptr(fixedStack) }

// SetStackSystem changes stackSystem and stackGuard in a running process.
// Unlike setStackSystem it leaves fixedStack alone: the stack pools are
// sized by it, so it must not change once stacks exist.
func SetStackSystem(n uintptr) {
	stackSystem = n
	stackGuard = stackNosplit + n + abi.StackSmall
}

// StackHeadroom returns the bytes between the caller's SP and the bottom
// of its stack. It is nosplit so that calling it cannot grow the stack.
//
//go:nosplit
func StackHeadroom() uintptr {
	return sys.GetCallerSP() - getg().stack.lo
}

// StackSize returns the size of the caller's stack. It is nosplit for the
// same reason as StackHeadroom.
//
//go:nosplit
func StackSize() uintptr {
	gp := getg()
	return gp.stack.hi - gp.stack.lo
}
