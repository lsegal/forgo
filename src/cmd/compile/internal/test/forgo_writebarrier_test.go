// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package test

import (
	"internal/testenv"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestForgoWriteBarrierCoverage checks the write barriers the compiler
// emits for common pointer-store patterns (#193):
//
//   - slice copies and struct assignments use one bulk barrier
//     (typedslicecopy, wbMove) rather than a barrier per pointer;
//   - stores into an object allocated in the same function skip recording
//     the old value, which is known to be nil, but still record the new one;
//   - once the object may have been seen elsewhere (a call, a channel
//     send, or a store of it into a global, an interface or another
//     object), stores record the old value again.
//
// The new value is never elided: the goroutine's stack may not have been
// scanned yet, and a pointer that only lives there would be lost if it
// were moved into an object the collector has already marked.
func TestForgoWriteBarrierCoverage(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()

	const src = `package main

import "slices"

type Node struct {
	L, R, P *Node
	K       int
}

type T struct {
	A, B *int
	S    []int
	N    int
}

var global *Node
var iface any
var ch = make(chan *Node, 1)

//go:noinline
func use(n *Node) {}

//go:noinline
func shiftPtrs(s []*Node, i int) { copy(s[i+1:], s[i:]) }

//go:noinline
func copyT(dst, src []T) int { return copy(dst, src) }

//go:noinline
func assign(dst, src *T) { *dst = *src }

//go:noinline
func insertT(s []T, i int, v T) []T { return slices.Insert(s, i, v) }

//go:noinline
func fresh(p *Node, k int) *Node {
	n := &Node{K: k}
	n.P = p
	return n
}

//go:noinline
func freshTwo(p, l *Node, k int) *Node {
	n := &Node{K: k}
	n.P = p
	n.L = l
	return n
}

//go:noinline
func afterCall(p *Node) *Node {
	n := &Node{}
	use(n)
	n.P = p
	return n
}

//go:noinline
func afterChan(p *Node) *Node {
	n := &Node{}
	ch <- n
	n.P = p
	return n
}

//go:noinline
func afterGlobal(p *Node) *Node {
	n := &Node{}
	global = n
	n.P = p
	return n
}

//go:noinline
func afterIface(p *Node) *Node {
	n := &Node{}
	iface = n
	n.P = p
	return n
}

//go:noinline
func afterStoreInto(p, q *Node) *Node {
	n := &Node{}
	q.L = n
	n.P = p
	return n
}

func main() {
	a := &Node{}
	_ = fresh(a, 1)
	_ = freshTwo(a, a, 1)
	_ = afterCall(a)
	_ = afterChan(a)
	<-ch
	_ = afterGlobal(a)
	_ = afterIface(a)
	_ = afterStoreInto(a, a)
	shiftPtrs([]*Node{a, nil}, 0)
	var x, y T
	assign(&x, &y)
	_ = copyT([]T{x}, []T{y})
	_ = insertT([]T{x}, 0, y)
}
`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module wb\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o666); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.Command(t, testenv.GoToolPath(t), "build", "-gcflags=-S", "-o", os.DevNull, ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	// Collect the runtime calls each function makes.
	calls := map[string][]string{}
	var name string
	header := regexp.MustCompile(`^(\S.*?) STEXT`)
	call := regexp.MustCompile(`CALL\s+runtime\.(\w+)\(SB\)`)
	for _, line := range strings.Split(string(out), "\n") {
		if m := header.FindStringSubmatch(line); m != nil {
			name = m[1]
			continue
		}
		if m := call.FindStringSubmatch(line); m != nil && name != "" {
			calls[name] = append(calls[name], m[1])
		}
	}

	barriers := func(fn string) (wb []string, bulk []string) {
		for _, c := range calls[fn] {
			switch {
			case strings.HasPrefix(c, "gcWriteBarrier"):
				wb = append(wb, c)
			case c == "typedslicecopy" || c == "wbMove" || c == "wbZero" || c == "typedmemmove":
				bulk = append(bulk, c)
			}
		}
		return
	}

	for _, tc := range []struct {
		fn   string
		wb   []string // exact gcWriteBarrierN calls, in order
		bulk string   // a bulk barrier the function must call, if any
		why  string
	}{
		{"main.shiftPtrs", nil, "typedslicecopy", "copy of []*T uses one bulk barrier"},
		{"main.copyT", nil, "typedslicecopy", "copy of []struct uses one bulk barrier"},
		{"main.assign", nil, "wbMove", "struct assignment uses one bulk barrier"},
		{"main.fresh", []string{"gcWriteBarrier1"}, "", "fresh object: new value only"},
		{"main.freshTwo", []string{"gcWriteBarrier2"}, "", "fresh object: two new values, combined"},
		{"main.afterCall", []string{"gcWriteBarrier2"}, "", "after a call: old and new value"},
		{"main.afterChan", []string{"gcWriteBarrier2"}, "", "after a channel send: old and new value"},
		{"main.afterGlobal", []string{"gcWriteBarrier4"}, "", "after publishing to a global: old and new value"},
		{"main.afterIface", []string{"gcWriteBarrier4"}, "", "after publishing through an interface: old and new value"},
		{"main.afterStoreInto", []string{"gcWriteBarrier4"}, "", "after storing it into another object: old and new value"},
	} {
		if _, ok := calls[tc.fn]; !ok {
			t.Errorf("%s: no assembly in:\n%s", tc.fn, out)
			continue
		}
		wb, bulk := barriers(tc.fn)
		if strings.Join(wb, ",") != strings.Join(tc.wb, ",") {
			t.Errorf("%s (%s): write barrier calls %v, want %v", tc.fn, tc.why, wb, tc.wb)
		}
		if tc.bulk != "" && !strings.Contains(strings.Join(bulk, ","), tc.bulk) {
			t.Errorf("%s (%s): bulk barrier calls %v, want %s", tc.fn, tc.why, bulk, tc.bulk)
		}
	}

	// slices.Insert shifts the tail with copy, a single bulk barrier.
	found := false
	for fn, cs := range calls {
		if !strings.HasPrefix(fn, "slices.Insert[go.shape.") {
			continue
		}
		found = true
		wb, bulk := barriers(fn)
		if len(wb) != 0 || !strings.Contains(strings.Join(bulk, ","), "typedslicecopy") {
			t.Errorf("%s: write barrier calls %v, bulk %v (all calls %v); want only typedslicecopy", fn, wb, bulk, cs)
		}
	}
	if !found {
		t.Errorf("no slices.Insert instantiation in:\n%s", out)
	}
}
