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

// TestForgoNogcStrict checks that //fgo:nogc strict turns every hand-off
// of a nogc object to the garbage collector into a compile error that
// says where the object goes, and leaves code that keeps its objects
// counted alone.
func TestForgoNogcStrict(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()

	const src = `package main

import "fmt"

type Node struct {
	Val  int
	Next *Node
}

var keep *Node

var saved []*Node

func remember(n *Node) { saved = append(saved, n) } // ERROR "n escapes to the garbage collector: stored in memory reached from global saved"

//fgo:nogc strict
func leaks(n int) int {
	var head *Node
	for i := range n {
		head = &Node{Val: i, Next: head}
	}
	keep = head // ERROR "head escapes to the garbage collector: stored in global keep"
	var x any = head // ERROR "head escapes to the garbage collector: converted to an interface"
	fmt.Println(x)
	m := map[int]*Node{1: head} // ERROR "stored in a map"
	_ = m
	ch := make(chan *Node, 1)
	ch <- head // ERROR "sent on a channel"
	go func() { _ = head.Val }() // ERROR "captured by a goroutine"
	return sum(head)
}

//fgo:nogc strict
func viaCallee() int {
	n := &Node{Val: 1}
	remember(n) // ERROR "stored in memory reached from global saved"
	return n.Val
}

//fgo:nogc strict
func returns() *Node { return &Node{Val: 2} } // ERROR "returned to code that is not nogc"

//fgo:nogc strict
func cycle(a, b *Node) {
	a.Next = &Node{} // ERROR "assigned to field Next, through which the object can reach itself"
}

//fgo:nogc strict
func selfCycle() int {
	n := &Node{Val: 1}
	n.Next = n // ERROR "assigned to field Next, through which the object can reach itself"
	return n.Val
}

//fgo:nogc strict
type Stack struct{ top *Node }

func (s *Stack) Push(v int) { s.top = &Node{Val: v, Next: s.top} } // ERROR "stored in an object nogc code did not allocate"

func sum(n *Node) int {
	s := 0
	for ; n != nil; n = n.Next {
		s += n.Val
	}
	return s
}

// counted keeps everything it allocates counted: no errors.
//
//fgo:nogc strict
func counted(n int) int {
	var head *Node
	for i := range n {
		head = &Node{Val: i, Next: head}
	}
	return sum(head)
}

// Ref holds a nogc pointer in a struct value, which counts it.
type Ref struct {
	Tag  int
	Node *Node
}

//go:noinline
func wrap(n *Node, tag int) Ref { return Ref{Tag: tag, Node: n} }

//go:noinline
func unwrap(r Ref) *Node { return r.Node }

var kept Ref

// structs passes and returns struct values holding nogc pointers, and
// stores them into objects: all counted, no errors.
//
//fgo:nogc strict
func structs(n int) int {
	r := wrap(&Node{Val: n}, 1)
	h := &Node{Val: r.Tag, Next: unwrap(r)}
	return sum(h)
}

//fgo:nogc strict
func structGlobal() {
	kept = wrap(&Node{}, 2) // ERROR "stored in global kept"
}

func main() {
	var s Stack
	s.Push(1)
	cycle(&Node{}, nil)
	selfCycle()
	structGlobal()
	fmt.Println(leaks(3), viaCallee(), returns().Val, counted(4), structs(5))
}
`
	forgoExpectErrors(t, src, "nogc: strict: ")
}

// TestForgoNogcRun builds and runs each program in testdata/fgonogc,
// which panics if the reference counts or live object counts it checks
// are wrong.
func TestForgoNogcRun(t *testing.T) {
	testenv.MustHaveGoRun(t)
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("testdata", "fgonogc", "*.fgo"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			t.Parallel()
			src, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module fgonogc\n\ngo 1.27\n"), 0o666); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "main.fgo"), src, 0o666); err != nil {
				t.Fatal(err)
			}
			cmd := testenv.Command(t, testenv.GoToolPath(t), "run", ".")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GOGC=10")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%v\n%s", err, out)
			}
		})
	}
}

// TestForgoNogcCross builds each program in testdata/fgonogc for other
// architectures, whose lowering the nogc pass must also leave schedulable
// and whose liveness analysis it must satisfy.
func TestForgoNogcCross(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	if testing.Short() {
		t.Skip("slow")
	}
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("testdata", "fgonogc", "*.fgo"))
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"linux/amd64", "linux/arm64", "linux/386", "linux/arm", "linux/riscv64", "js/wasm", "wasip1/wasm"} {
		goos, goarch, _ := strings.Cut(target, "/")
		t.Run(goos+"_"+goarch, func(t *testing.T) {
			t.Parallel()
			for _, file := range files {
				src, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module fgonogc\n\ngo 1.27\n"), 0o666); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "main.fgo"), src, 0o666); err != nil {
					t.Fatal(err)
				}
				cmd := testenv.Command(t, testenv.GoToolPath(t), "build", "-o", os.DevNull, ".")
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Errorf("%s: %v\n%s", filepath.Base(file), err, out)
				}
			}
		})
	}
}

// TestForgoNogcSliceNoRC checks that nogc code does not count slices,
// and pointers to arrays, of pointer-free structs, nor the arrays append
// grows for them: nogc code never allocates those, so counting them only
// costs time (#171).
func TestForgoNogcSliceNoRC(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()

	const src = `package main

type node struct{ left, right int32 }

func walk(nodes []node, i int32) uint64 {
	n := nodes[i]
	if n.left < 0 {
		return 1
	}
	return 1 + walk(nodes, n.left) + walk(nodes, n.right)
}

func sum(a *[4]node) int32 {
	var s int32
	for i := range a {
		s += a[i].left + a[i].right
	}
	return s
}

func tail(nodes []node) []node { return nodes[1:] }

func grow(nodes []node, n int) []node {
	for i := range n {
		nodes = append(nodes, node{int32(i), -1})
	}
	return append(nodes, node{-1, -1})
}

//fgo:nogc
func work(nodes []node) uint64 {
	nodes = grow(nodes, 3)
	return walk(tail(nodes), 0) + uint64(sum((*[4]node)(nodes)))
}

func main() { println(work(make([]node, 4))) }
`
	funcs := forgoAsm(t, src)
	for _, fn := range []string{"_fgonogc_walk", "_fgonogc_sum", "_fgonogc_tail", "_fgonogc_grow", "work"} {
		asm, ok := funcs[fn]
		if !ok {
			t.Errorf("no assembly for %s", fn)
			continue
		}
		if strings.Contains(asm, "runtime.fgoRC") {
			t.Errorf("%s counts references:\n%s", fn, asm)
		}
	}
}

// TestForgoNogcSliceFieldBorrowed checks that nogc code reads a slice of
// structs holding references through a slice loaded from a field without
// counting its array while nothing can store into the field or free
// anything (a binary search over a trie's inline children, #201), and
// still counts it when a store or a call comes between the load and a
// read.
func TestForgoNogcSliceFieldBorrowed(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()

	const src = `package main

type Trie struct {
	Ch   byte
	Kids []Trie
}

func search(t *Trie, c byte) int {
	kids := t.Kids
	lo, hi := 0, len(kids)
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if kids[m].Ch < c {
			lo = m + 1
		} else {
			hi = m
		}
	}
	return lo
}

func replaced(t *Trie) byte {
	kids := t.Kids
	t.Kids = nil
	return kids[0].Ch
}

//go:noinline
func regrow(t *Trie) { t.Kids = append([]Trie(nil), Trie{Ch: 1}) }

func called(t *Trie) byte {
	kids := t.Kids
	regrow(t)
	return kids[0].Ch
}

//fgo:nogc
func work() int {
	t := &Trie{Kids: []Trie{{Ch: 1}, {Ch: 3}}}
	return search(t, 2) + int(replaced(t)) + int(called(t))
}

func main() { println(work()) }
`
	funcs := forgoAsm(t, src)
	for fn, counted := range map[string]bool{"_fgonogc_search": false, "_fgonogc_replaced": true, "_fgonogc_called": true} {
		asm, ok := funcs[fn]
		if !ok {
			t.Errorf("no assembly for %s", fn)
			continue
		}
		if got := strings.Contains(asm, "runtime.fgoRCInc"); got != counted {
			t.Errorf("%s counts the array: %v, want %v:\n%s", fn, got, counted, asm)
		}
	}
}

// TestForgoNogcDescentBorrowed checks that nogc code walking down a trie
// through pointers into its children arrays (t = &t.Kids[j]) borrows the
// walking pointer instead of handing each array to the GC and releasing
// the pointer at every step (#211), and still hands off the object when
// the walk starts at an address inside a nogc object.
// testdata/fgonogc/descent.fgo runs the same shapes.
func TestForgoNogcDescentBorrowed(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()

	const src = `package main

import "slices"

type Trie struct {
	Ch    byte
	Count int
	Kids  []Trie
}

func (t *Trie) child(c byte) (int, bool) {
	kids := t.Kids
	lo, hi := 0, len(kids)
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if kids[m].Ch < c {
			lo = m + 1
		} else {
			hi = m
		}
	}
	return lo, lo < len(kids) && kids[lo].Ch == c
}

func insertWord(t *Trie, w string) {
	for i := 0; i < len(w); i++ {
		j, ok := t.child(w[i])
		if !ok {
			t.Kids = slices.Insert(t.Kids, j, Trie{Ch: w[i]})
		}
		t = &t.Kids[j]
	}
	t.Count++
}

func lookup(t *Trie, w string) int {
	for i := 0; i < len(w); i++ {
		j, ok := t.child(w[i])
		if !ok {
			return 0
		}
		t = &t.Kids[j]
	}
	return t.Count
}

type Pair struct{ A, B Trie }

func inside(p *Pair, n int) int {
	t := &p.A
	for i := 0; i < n && len(t.Kids) > 0; i++ {
		t = &t.Kids[0]
	}
	return t.Count
}

//fgo:nogc
func work() int {
	t := &Trie{}
	insertWord(t, "ab")
	return lookup(t, "ab") + lookup(&Trie{Kids: []Trie{{Ch: 1}}}, "a") + inside(&Pair{}, 2)
}

func main() { println(work()) }
`
	funcs := forgoAsm(t, src)
	for fn, handoff := range map[string]bool{"_fgonogc_lookup": false, "_fgonogc_inside": true} {
		asm, ok := funcs[fn]
		if !ok {
			t.Errorf("no assembly for %s", fn)
			continue
		}
		if got := strings.Contains(asm, "runtime.fgoRCHandoff"); got != handoff {
			t.Errorf("%s hands off: %v, want %v:\n%s", fn, got, handoff, asm)
		}
	}
	// insertWord hands off only the array slices.Insert returns, when it
	// stores it into t.Kids, not the one it steps into.
	if asm := funcs["_fgonogc_insertWord"]; strings.Count(asm, "CALL\truntime.fgoRCHandoff") > 1 {
		t.Errorf("_fgonogc_insertWord hands off more than the inserted array:\n%s", asm)
	}
}

// TestForgoNogcReuseTakesFields checks that a persistent insert whose
// nil test reads t.Left above the branch that passes it on still has
// the reused node take its fields (fgoRCDropReuseKeep) rather than
// count them up and down again around a plain fgoRCDropReuse, and that
// the rebuilt node, whose slice field the literal leaves out, is written
// in full instead of cleared first (fgoRCNewAtInit, #202).
// testdata/fgonogc/reusekeep.fgo runs the same code.
func TestForgoNogcReuseTakesFields(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()
	src, err := os.ReadFile(filepath.Join("testdata", "fgonogc", "reusekeep.fgo"))
	if err != nil {
		t.Fatal(err)
	}
	asm, ok := forgoAsm(t, string(src))["_fgonogc_insertKey"]
	if !ok {
		t.Fatal("no assembly for _fgonogc_insertKey")
	}
	for call, want := range map[string]int{"fgoRCDropReuseKeep": 2, "fgoRCNewAtInit": 2} {
		if n := strings.Count(asm, "CALL\truntime."+call+"(SB)"); n < want {
			t.Errorf("insertKey calls %s %d times, want at least %d (one per inner-node arm):\n%s", call, n, want, asm)
		}
	}
}

// forgoAsm builds src, the main package, and returns the assembly of
// each of its functions, by name.
func forgoAsm(t *testing.T, src string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module asm\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(src), 0o666); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.Command(t, testenv.GoToolPath(t), "build", "-gcflags=-S", "-o", os.DevNull, ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	funcs := map[string]string{}
	var name string
	re := regexp.MustCompile(`^main\.(\S+) STEXT`)
	for _, line := range strings.Split(string(out), "\n") {
		if m := re.FindStringSubmatch(line); m != nil {
			name = m[1]
		} else if !strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, " ") {
			name = ""
		}
		if name != "" {
			funcs[name] += line + "\n"
		}
	}
	return funcs
}

// TestForgoNogcGCHeapUncounted checks that nogc code emits no count
// operations, not even the check for a counted object, for pointers to
// the types it allocates on the GC heap (a tree it edits in place), and
// that it counts them again once strict code allocates the type as a
// counted object.
func TestForgoNogcGCHeapUncounted(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()

	const src = `package main

type RB struct {
	Red         bool
	Key, Val    int
	Left, Right *RB
}

func isRed(t *RB) bool { return t != nil && t.Red }

func rbIns(t *RB, key, val int) *RB {
	if t == nil {
		return &RB{Red: true, Key: key, Val: val}
	}
	switch {
	case key < t.Key:
		t.Left = rbIns(t.Left, key, val)
		return rbBalance(t)
	case key > t.Key:
		t.Right = rbIns(t.Right, key, val)
		return rbBalance(t)
	}
	t.Val = val
	return t
}

func rbBalance(t *RB) *RB {
	if t.Red {
		return t
	}
	if l := t.Left; isRed(l) {
		if x := l.Left; isRed(x) {
			x.Red = false
			t.Left = l.Right
			l.Right = t
			return l
		}
	}
	return t
}

func rbSum(t *RB) int {
	if t == nil {
		return 0
	}
	return t.Val + rbSum(t.Left) + rbSum(t.Right)
}

//fgo:nogc
func work(n int) int {
	var t *RB
	for i := range n {
		t = rbIns(t, i*7919%n, i)
		t.Red = false
	}
	return rbSum(t)
}
`
	const strict = `
func mk() *RB { return &RB{Key: 1} }

//fgo:nogc strict
func counted() int { return rbSum(mk()) }

func main() { println(work(100), counted()) }
`
	fns := []string{"_fgonogc_rbIns", "_fgonogc_rbBalance", "_fgonogc_isRed", "work"}
	funcs := forgoAsm(t, src+"\nfunc main() { println(work(100)) }\n")
	for _, fn := range fns {
		asm, ok := funcs[fn]
		if !ok {
			t.Errorf("no assembly for %s", fn)
			continue
		}
		if strings.Contains(asm, "runtime.fgoRC") || strings.Contains(asm, "runtime.fgoArena") {
			t.Errorf("%s counts GC heap pointers:\n%s", fn, asm)
		}
	}

	// Strict code allocating RB makes RB objects counted ones: the
	// other nogc code must count them too.
	funcs = forgoAsm(t, src+strict)
	if asm := funcs["_fgonogc_rbIns"]; !strings.Contains(asm, "runtime.fgoArena") {
		t.Errorf("_fgonogc_rbIns does not count RB pointers that strict code allocates:\n%s", asm)
	}
}

// forgoExpectErrors builds src, the main package, and checks that it fails
// with an error starting with prefix and containing msg on each line
// marked // ERROR "msg", and with no errors on other lines.
func forgoExpectErrors(t *testing.T, src, prefix string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module errs\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(src), 0o666); err != nil {
		t.Fatal(err)
	}
	// -e: report every error, not just the first ten.
	cmd := testenv.Command(t, testenv.GoToolPath(t), "build", "-gcflags=-e", "-o", os.DevNull, ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("build succeeded, want errors:\n%s", out)
	}

	want := map[int]string{} // line -> expected message
	for i, line := range strings.Split(src, "\n") {
		if _, msg, ok := strings.Cut(line, `// ERROR "`); ok {
			want[i+1] = strings.TrimSuffix(msg, `"`)
		}
	}
	got := map[int][]string{}
	re := regexp.MustCompile(`(?m)^\./main\.fgo:(\d+):\d+: (.*)$`)
	for _, m := range re.FindAllStringSubmatch(string(out), -1) {
		var line int
		for _, c := range m[1] {
			line = line*10 + int(c-'0')
		}
		got[line] = append(got[line], m[2])
	}
	for line, msg := range want {
		found := false
		for _, g := range got[line] {
			if strings.Contains(g, prefix) && strings.Contains(g, msg) {
				found = true
			}
		}
		if !found {
			t.Errorf("line %d: missing error %q; got %q", line, msg, got[line])
		}
	}
	for line, msgs := range got {
		if _, ok := want[line]; !ok {
			t.Errorf("line %d: unexpected errors %q", line, msgs)
		}
	}
}

// TestForgoWithFree checks the errors for with statements freeing their
// value that would let a reference outlive the statement: those found
// before type checking it again (copies and closures), and those the
// nogc pass finds.
func TestForgoWithFree(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()

	const prelude = `package main

import "fmt"

type Node struct {
	Val  int
	Next *Node
}

type Holder struct{ N *Node }

var global *Node

func build(n int) *Node {
	var l *Node
	for i := range n {
		l = &Node{Val: i, Next: l}
	}
	return l
}
`
	t.Run("copies", func(t *testing.T) {
		t.Parallel()
		forgoExpectErrors(t, prelude+`
//fgo:nogc
func copies(n *Node) *Node {
	var outer *Node
	with a := build(3) {
		b := a
		outer = b // ERROR "a outlives its with statement: copied to outer, declared outside it"
		global = a // ERROR "copied to global, declared outside it"
		func() { _ = a.Val }() // ERROR "used by a function literal"
		_ = &a // ERROR "its address is taken"
	}
	with c := n { // ERROR "freeing c needs a new object"
		_ = c
	}
	with d := new(Node) {
		d = nil // ERROR "cannot assign to d"
	}
	return outer
}

func gc() {
	with e := build(1) { // ERROR "freeing it at the end of the block needs nogc code"
		_ = e
	}
}

func main() { copies(nil); gc(); fmt.Println() }
`, "forgo: with: ")
	})
	t.Run("pass", func(t *testing.T) {
		t.Parallel()
		forgoExpectErrors(t, prelude+`
//fgo:nogc
func stores(h *Holder) {
	with a := build(3) {
		h.N = a // ERROR "a outlives its with statement: stored in another object"
		fmt.Println(a) // ERROR "converted to an interface"
		_ = &Holder{N: a} // ERROR "stored in another object"
	}
}

//fgo:nogc
func returns() *Node {
	with d := build(2) {
		return d // ERROR "d outlives its with statement: returned"
	}
}

// fine lets nothing outlive its with statements: no errors.
//
//fgo:nogc
func fine() int {
	t := 0
	with l := build(4) {
		for cur := l; cur != nil; cur = cur.Next {
			t += cur.Val
		}
		h := &Holder{N: l.Next} // a child, counted on its own
		t += h.N.Val
	}
	return t
}

func main() { stores(nil); fmt.Println(returns(), fine()) }
`, "nogc: with: ")
	})
}
