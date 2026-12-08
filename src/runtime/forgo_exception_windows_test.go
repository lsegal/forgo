// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package runtime_test

import (
	"runtime"
	"runtime/debug"
	"testing"
)

// TestExceptionStackDepth measures how much of a goroutine's stack Windows
// and the exception handler use for a recovered fault, and checks that it
// fits in the space reserved for them below every goroutine's stack guard.
// The goroutine has a large stack, so a reserve that is too small for this
// CPU fails the test instead of corrupting memory.
func TestExceptionStackDepth(t *testing.T) {
	// A GC could move the stack while it is being measured.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	runtime.GC()

	const painted = 32 << 10
	var depth, headroom uintptr
	done := make(chan bool)
	go func() {
		defer close(done)
		growStackForException(64)
		headroom = runtime.StackHeadroom()
		if headroom < painted+runtime.StackGuard() {
			return
		}
		runtime.PaintStack(painted)
		recoverNilDeref()
		depth = runtime.StackPaintDepth(painted)
	}()
	<-done
	if depth == 0 {
		t.Fatalf("stack has only %d bytes left; the test exercised nothing", headroom)
	}
	reserve := runtime.StackSystem()
	t.Logf("a recovered fault used %d bytes of stack; stackSystem = %d", depth, reserve)
	if depth > reserve {
		t.Errorf("a recovered fault used %d bytes of stack, more than the %d reserved", depth, reserve)
	}
}

// growStackForException grows the stack to more than n KiB.
//
//go:noinline
func growStackForException(n int) byte {
	var buf [1024]byte
	buf[n] = byte(n)
	if n == 0 {
		return buf[0]
	}
	return growStackForException(n-1) + buf[n]
}

//go:noinline
func recoverNilDeref() {
	defer func() { recover() }()
	var p *int
	*p = 1
}
