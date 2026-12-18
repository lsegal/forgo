// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package test

import (
	"fmt"
	"internal/testenv"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestForgoNogcBorrowSinks checks borrow inference's decision for each
// kind of use that may keep a parameter (#192): every function below
// would own e, to reuse its memory, and only one with no such use, whose
// recursion keeps e's fields, borrows it. The inlined* functions check
// that a call inlined with e as an argument consumes e only if the
// inlined body does (#216).
func TestForgoNogcBorrowSinks(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()

	const src = `package main

import (
	"fmt"
	"reflect"
	"unsafe"
)

type Expr struct {
	Val  int
	L, R *Expr
}

var (
	global *Expr
	ch     = make(chan *Expr, 1000)
	fv     = func(*Expr) {}
	holder = &Expr{}
	funcs  []func() int
)

type sinker interface{ Take(*Expr) }

type impl struct{}

func (impl) Take(*Expr) {}

var s sinker = impl{}

//go:noinline
func use(e *Expr) {} // BORROW "borrowed"

//go:noinline
func usePtr(unsafe.Pointer) {}

func borrowed(e *Expr) *Expr { // BORROW "borrowed: inferred"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	return &Expr{L: borrowed(e.L), R: e.L}
}

func toGlobal(e *Expr) *Expr { // BORROW "owned: consumed"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	global = e
	return &Expr{L: toGlobal(e.L), R: e.L}
}

func toField(e *Expr) *Expr { // BORROW "owned: consumed"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	holder.R = e
	return &Expr{L: toField(e.L), R: e.L}
}

func returned(e *Expr) *Expr { // BORROW "owned: consumed"
	if e.L == nil {
		return e
	}
	return &Expr{L: returned(e.L), R: e.L}
}

func closure(e *Expr) *Expr { // BORROW "not proven borrowable: captured by a closure"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	funcs = append(funcs, func() int { return e.Val })
	return &Expr{L: closure(e.L), R: e.L}
}

func deferred(e *Expr) *Expr { // BORROW "owned: consumed"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	defer use(e)
	return &Expr{L: deferred(e.L), R: e.L}
}

func deferredClosure(e *Expr) *Expr { // BORROW "not proven borrowable: captured by a closure"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	defer func() { use(e) }()
	return &Expr{L: deferredClosure(e.L), R: e.L}
}

func sent(e *Expr) *Expr { // BORROW "not proven borrowable: sent on a channel"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	ch <- e
	return &Expr{L: sent(e.L), R: e.L}
}

func goroutine(e *Expr) *Expr { // BORROW "owned: consumed"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	go use(e)
	return &Expr{L: goroutine(e.L), R: e.L}
}

func iface(e *Expr) *Expr { // BORROW "not proven borrowable: passed through an interface method call"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	s.Take(e)
	return &Expr{L: iface(e.L), R: e.L}
}

func funcValue(e *Expr) *Expr { // BORROW "not proven borrowable: passed to a function value"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	fv(e)
	return &Expr{L: funcValue(e.L), R: e.L}
}

func unsafePtr(e *Expr) *Expr { // BORROW "not proven borrowable: converted to unsafe.Pointer"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	usePtr(unsafe.Pointer(e))
	return &Expr{L: unsafePtr(e.L), R: e.L}
}

func reflected(e *Expr) *Expr { // BORROW "not proven borrowable: converted to any"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	reflect.ValueOf(e)
	return &Expr{L: reflected(e.L), R: e.L}
}

func otherFunc(e *Expr) *Expr { // BORROW "not proven borrowable: passed to _fgonogc_use, which may keep it"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	use(e)
	return &Expr{L: otherFunc(e.L), R: e.L}
}

func addrOf(e *Expr) *Expr { // BORROW "not proven borrowable: the address of its memory is taken"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	usePtr(unsafe.Pointer(&e.L))
	return &Expr{L: addrOf(e.L), R: e.L}
}

func copied(e *Expr) *Expr { // BORROW "not proven borrowable: copied by value"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	v := *e
	return &Expr{Val: v.Val, L: copied(e.L), R: e.L}
}

func reassigned(e *Expr) *Expr { // BORROW "not proven borrowable: assigned or used as a value"
	for e.L != nil && e.Val > 100 {
		e = e.L
	}
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	return &Expr{L: reassigned(e.L), R: e.L}
}

func notSelf(e *Expr) *Expr { // BORROW "not proven borrowable: no recursive call passes it a field of e"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	return &Expr{L: borrowed(e.L), R: e.L}
}

// lastRef's recursive calls may get the last references to e's fields,
// so its memory may be reused (a persistent tree update): it stays owned.
func lastRef(e *Expr) *Expr { // BORROW "not proven borrowable: its recursive calls may get the last references to the fields of e"
	if e.L == nil {
		return &Expr{Val: e.Val}
	}
	return &Expr{L: lastRef(e.L), R: lastRef(e.R)}
}

func (e *Expr) left() *Expr { return e.L }

func (e *Expr) self() *Expr { return e }

func (e *Expr) keep() { global = e }

func inlinedRead(e *Expr) int { // BORROW "borrowed"
	n := 0
	for e != nil {
		n += e.Val
		e = e.left()
	}
	return n
}

func inlinedReturn(e *Expr) *Expr { // BORROW "owned: consumed"
	return e.self()
}

func inlinedStore(e *Expr) int { // BORROW "owned: consumed"
	e.keep()
	return e.Val
}

//fgo:nogc
func run() {
	e := &Expr{L: &Expr{Val: 1}, R: &Expr{Val: 2}}
	fmt.Println(borrowed(e).Val, toGlobal(e).Val, toField(e).Val, returned(e).Val,
		closure(e).Val, deferred(e).Val, deferredClosure(e).Val, sent(e).Val, goroutine(e).Val,
		iface(e).Val, funcValue(e).Val, unsafePtr(e).Val, reflected(e).Val, otherFunc(e).Val,
		addrOf(e).Val, copied(e).Val, reassigned(e).Val, notSelf(e).Val, lastRef(e).Val,
		inlinedRead(e), inlinedReturn(e).Val, inlinedStore(e))
}

func main() { run() }
`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module sinks\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(src), 0o666); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.Command(t, testenv.GoToolPath(t), "build", "-gcflags=-d=fgoborrow", "-o", os.DevNull, ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := map[int]string{}
	for i, line := range strings.Split(src, "\n") {
		if _, msg, ok := strings.Cut(line, `// BORROW "`); ok {
			want[i+1] = strings.TrimSuffix(msg, `"`)
		}
	}
	got := map[int]string{}
	re := regexp.MustCompile(`(?m)^\./main\.fgo:(\d+):\d+: nogc: parameter e (.*)$`)
	for _, m := range re.FindAllStringSubmatch(string(out), -1) {
		line, _ := strconv.Atoi(m[1])
		got[line] = m[2]
	}
	for line, msg := range want {
		if !strings.Contains(got[line], msg) {
			t.Errorf("line %d: got %q, want %q", line, got[line], msg)
		}
	}
	for line, msg := range got {
		if _, ok := want[line]; !ok {
			t.Errorf("line %d: unexpected decision %q", line, msg)
		}
	}
}

// TestForgoNogcBorrowVerify is borrow inference's verification mode: it
// builds each program in testdata/fgonogc with inference and without it
// (-d=fgonoborrow, which keeps every parameter whose memory could be
// reused owned, so every pass is counted), runs both with freed objects
// poisoned and never reused (GODEBUG=fgorcpoison=1), and requires both
// to pass their own count checks and print the same output.
func TestForgoNogcBorrowVerify(t *testing.T) {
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
			forgoBorrowVerify(t, string(src))
		})
	}
}

// FuzzForgoNogcBorrow runs borrow inference's verification mode (see
// TestForgoNogcBorrowVerify) on generated programs: functions over trees
// whose subtrees are shared, which recurse on their parameter's fields
// while keeping them, call each other (re-entering functions that are
// still using the same objects), pass temporaries holding the last
// reference, and sometimes keep their parameter (return it, store it in
// a global). Each program also compares its nogc results with the same
// code run garbage collected, and checks that every object is freed.
//
//	go test -run=XXX -fuzz=FuzzForgoNogcBorrow cmd/compile/internal/test
func FuzzForgoNogcBorrow(f *testing.F) {
	testenv.MustHaveGoRun(f)
	for _, seed := range []uint64{1, 2, 3, 192} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		forgoBorrowVerify(t, forgoBorrowProgram(seed))
	})
}

// forgoBorrowVerify builds src with and without borrow inference, runs
// both under GODEBUG=fgorcpoison=1, and checks they succeed with the
// same output.
func forgoBorrowVerify(t *testing.T, src string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module fgonogc\n\ngo 1.27\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.fgo"), []byte(src), 0o666); err != nil {
		t.Fatal(err)
	}
	var outs [2]string
	for i, flags := range []string{"", "-d=fgonoborrow"} {
		exe := filepath.Join(dir, fmt.Sprint("prog", i))
		cmd := testenv.Command(t, testenv.GoToolPath(t), "build", "-gcflags="+flags, "-o", exe, ".")
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %q: %v\n%s\n%s", flags, err, out, src)
		}
		cmd = testenv.Command(t, exe)
		cmd.Env = append(os.Environ(), "GOGC=10", "GODEBUG=fgorcpoison=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("run %q: %v\n%s\n%s", flags, err, out, src)
		}
		outs[i] = string(out)
	}
	if outs[0] != outs[1] {
		t.Fatalf("output with borrow inference:\n%s\nwithout:\n%s\n%s", outs[0], outs[1], src)
	}
}

// forgoBorrowProgram generates a program for FuzzForgoNogcBorrow.
func forgoBorrowProgram(seed uint64) string {
	r := rand.New(rand.NewPCG(seed, 192))
	const nfuncs = 6
	var b strings.Builder
	b.WriteString(`package main

import (
	"fmt"
	"runtime"

	"fgo/nogc"
)

type Expr struct {
	Op   int
	Val  int
	L, R *Expr
}

var sinkG *Expr

func leaf(v int) *Expr { return &Expr{Val: v} }

func pair(a, b *Expr) *Expr { return &Expr{Op: 1, Val: a.Val ^ b.Val, L: a, R: b} }

func pick(a, b *Expr, c int) *Expr {
	return a if (a.Val+c)%2 == 0
	return b
}

func hash(e *Expr) uint64 {
	h := uint64(e.Op)*31 + uint64(e.Val)
	if e.L != nil {
		h = h*1_000_003 + hash(e.L)
		h = h*1_000_033 + hash(e.R)
	}
	return h
}

func gen(s *uint64, depth int) *Expr {
	*s ^= *s << 13
	*s ^= *s >> 7
	*s ^= *s << 17
	if depth == 0 {
		return leaf(int(*s % 17))
	}
	l := gen(s, depth-1)
	if *s%4 == 0 {
		return &Expr{Op: 2, Val: int(*s % 5), L: l, R: l} // shared
	}
	return &Expr{Op: 3, Val: int(*s % 7), L: l, R: gen(s, depth-1)}
}
`)
	// sub returns an expression for a subtree computed in function i.
	var sub func(i, depth int) string
	sub = func(i, depth int) string {
		fld := []string{"e.L", "e.R"}[r.IntN(2)]
		j := r.IntN(i + 1) // i itself, or an earlier function
		switch k := r.IntN(6); {
		case k == 0 || depth > 1:
			return fld
		case k == 1 && i > 0:
			// A temporary: the callee gets the last reference.
			return fmt.Sprintf("f%d(&Expr{Op: 4, Val: e.Val, L: e.R, R: e.L}, d-1)", r.IntN(i))
		case k == 2:
			return fmt.Sprintf("pair(%s, %s)", sub(i, depth+1), sub(i, depth+1))
		case k == 3:
			return fmt.Sprintf("pick(%s, %s, %d)", sub(i, depth+1), sub(i, depth+1), r.IntN(5))
		}
		return fmt.Sprintf("f%d(%s, d-1)", j, fld)
	}
	for i := range nfuncs {
		fmt.Fprintf(&b, "\nfunc f%d(e *Expr, d int) *Expr {\n", i)
		leaves := []string{"&Expr{Val: e.Val + %d}", "leaf(e.Val ^ %d)", "e"}
		lv := leaves[r.IntN(len(leaves))]
		if strings.Contains(lv, "%d") {
			lv = fmt.Sprintf(lv, r.IntN(9))
		}
		fmt.Fprintf(&b, "\tif d == 0 || e.L == nil {\n\t\treturn %s\n\t}\n", lv)
		switch r.IntN(8) {
		case 0:
			b.WriteString("\tsinkG = e\n")
		case 1:
			fmt.Fprintf(&b, "\tif e.Val == %d {\n\t\tsinkG = e.L\n\t}\n", r.IntN(5))
		}
		if r.IntN(2) == 0 {
			// A recursive call that keeps its argument: the shape
			// borrow inference looks for.
			fmt.Fprintf(&b, "\tx := pair(f%d(e.L, d-1), e.L)\n", i)
		} else {
			fmt.Fprintf(&b, "\tx := %s\n", sub(i, 0))
		}
		switch r.IntN(3) {
		case 0:
			fmt.Fprintf(&b, "\treturn &Expr{Op: 5, Val: e.Val + %d, L: x, R: %s}\n", r.IntN(9), sub(i, 0))
		case 1:
			fmt.Fprintf(&b, "\treturn pair(x, f%d(e.R, d-1))\n", r.IntN(i+1))
		default:
			fmt.Fprintf(&b, "\treturn pick(x, %s, %d)\n", sub(i, 0), r.IntN(5))
		}
		b.WriteString("}\n")
	}
	b.WriteString("\nfunc work() (h uint64) {\n\ts := uint64(" + fmt.Sprint(seed%1000+1) + ")\n")
	b.WriteString("\tfor t := range 4 {\n\t\te := gen(&s, 5+t%2)\n")
	for i := range nfuncs {
		fmt.Fprintf(&b, "\t\th = h*31 + hash(f%d(e, 4))\n", i)
	}
	b.WriteString("\t\th = h*31 + hash(e)\n\t}\n\tsinkG = nil\n\treturn h\n}\n")
	b.WriteString(`
//fgo:nogc
func nogcWork() uint64 { return work() }

func main() {
	runtime.GC()
	base := nogc.Live()
	got := nogcWork()
	want := work()
	if got != want {
		panic(fmt.Sprintf("nogc result %d, gc result %d", got, want))
	}
	runtime.GC()
	runtime.GC()
	if live := nogc.Live() - base; live != 0 {
		panic(fmt.Sprintf("%d objects not freed", live))
	}
	fmt.Println("ok", got)
}
`)
	return b.String()
}
