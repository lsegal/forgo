// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package run

import (
	"bufio"
	"context"
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// watchReloadSource is the program TestWatchReloadUsesTypes runs. render is
// the function the test edits: GEN is replaced by the body the program starts
// with, and then by the new body while it is running. check and main never
// change, so they keep running the code of the original build.
const watchReloadSource = `package main

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"time"
)

type payload struct {
	OK   bool   ` + "`json:\"ok\"`" + `
	Note string ` + "`json:\"note\"`" + `
}

var hostType = reflect.TypeOf(payload{})

// Keeps encoding/json imported while render does not use it.
var _ = json.Marshal

// shouter is boxed by the original build, so its type descriptor, method
// table included, is in the running program, but nothing there calls Shout:
// its linker wrote -1 for Shout's method table entries.
type shouter struct{ word string }

func (s shouter) Shout(n int8) [2]string {
	return [2]string{fmt.Sprint(s.word, n), "shouted"}
}

var boxedShouter any = shouter{"hey"}

// check is never reloaded: it asserts a value boxed by whatever generation
// of render is running against the original build's type.
func check(v any) string {
	p, ok := v.(payload)
	return fmt.Sprintf("assert=%v sametype=%v note=%s", ok, reflect.TypeOf(v) == hostType, p.Note)
}

// isFunc is never reloaded: it asserts a func value made by whatever
// generation of render is running against the original build's func().
func isFunc(v any) bool {
	_, ok := v.(func())
	return ok
}

// none is a nil pointer for reloaded code to dereference.
var none *payload

// guard is never reloaded: it recovers from a panic in whatever generation
// of render is running.
func guard(f func() string) (s string) {
	defer func() {
		if e := recover(); e != nil {
			s = fmt.Sprint("recovered: ", e)
		}
	}()
	return f()
}

func render(i int) bool {
	GEN
}

func main() {
	if boxedShouter == nil || !isFunc(main) || guard(func() string { return "ok" }) != "ok" {
		os.Exit(4)
	}
	for i := 0; i < 600; i++ {
		if render(i) {
			os.Exit(0)
		}
		time.Sleep(200 * time.Millisecond)
	}
	fmt.Println("no reload happened")
	os.Exit(3)
}
`

// watchReloadGen1 is the body every case reloads into. It resolves type
// offsets relative to type descriptors (the struct converted to an
// interface, encoding/json walking its fields through reflection, fmt
// formatting it) and calls fresh copies of library code that does the same.
const watchReloadGen1 = `_ = json.NewEncoder(os.Stdout).Encode(payload{OK: true, Note: fmt.Sprint("gen1 ", i*1000, len(os.Args))})
	fmt.Printf("%+v\n", payload{OK: true, Note: "fmt"})
	fmt.Println(check(payload{OK: true, Note: "boxed"}))
	return true`

// watchReloadWant is what watchReloadGen1 prints.
var watchReloadWant = []string{
	`{"ok":true,"note":"gen1 `,
	`{OK:true Note:fmt}`,
	`assert=true sametype=true note=boxed`,
}

// TestWatchReloadUsesTypes reloads a function whose new code uses type
// descriptors (lsegal/forgo#50).
func TestWatchReloadUsesTypes(t *testing.T) {
	skipUnlessHotReload(t)

	for _, tc := range []struct {
		name string
		gen0 string
		gen1 string   // defaults to watchReloadGen1
		want []string // defaults to watchReloadWant
	}{
		{
			// The program from the issue. The hot image used to carry its
			// own, empty copy of the runtime's module list, which the fresh
			// copies of library code in it walked: the first type offset
			// they resolved crashed the program.
			name: "json",
			gen0: `_ = json.NewEncoder(os.Stdout).Encode(payload{OK: true, Note: fmt.Sprint("gen0 ", i)})
	return false`,
		},
		{
			// Nothing in the original build calls reflect.Type's
			// Implements, so its linker pointed that itab slot at
			// runtime.unreachableMethod, and encoding/json calls it on its
			// first use. The reload has to fill the slot in.
			name: "deadmethod",
			gen0: `fmt.Println("gen0", i)
	return false`,
		},
		{
			// The new code converts a value the original build boxed to an
			// interface type that is new, so the runtime builds the itab,
			// resolving Shout through the method table of shouter's type
			// descriptor. The reload has to fill in that table's entries
			// (lsegal/forgo#60).
			name: "newiface",
			gen0: `fmt.Println("gen0", i)
	return false`,
			gen1: `s, ok := boxedShouter.(interface{ Shout(int8) [2]string })
	if ok {
		r := s.Shout(7)
		fmt.Println("iface", r[0], r[1])
	} else {
		fmt.Println("iface missing")
	}
	return true`,
			want: []string{"iface hey7 shouted"},
		},
		{
			// The same method table entries, reached through reflect.
			name: "reflectmethod",
			gen0: `fmt.Println("gen0", i)
	return false`,
			gen1: `m := reflect.ValueOf(boxedShouter).MethodByName("Shout")
	r := m.Call([]reflect.Value{reflect.ValueOf(int8(9))})[0].Interface().([2]string)
	fmt.Println("reflect", m.Type(), r[0], r[1])
	return true`,
			want: []string{"reflect func(int8) [2]string hey9 shouted"},
		},
		{
			// The new code starts a timer with time.AfterFunc, whose
			// callback the original build's time.goFunc asserts to func().
			// The image used to carry its own copy of the descriptor of an
			// unchanged type such as func(), so the assertion failed on the
			// system stack and ended the program (lsegal/forgo#246). The
			// new code also declares an interface type, whose method refers
			// to func() by type offset, and asserts a value of that
			// method's type against the original build's func().
			name: "afterfunc",
			gen0: `time.AfterFunc(time.Hour, func() {})
	fmt.Println("gen0", i)
	return false`,
			gen1: `ran := make(chan bool)
	time.AfterFunc(time.Millisecond, func() { ran <- true })
	var runner interface{ Run() }
	m := reflect.TypeOf(&runner).Elem().Method(0).Type
	fmt.Println("afterfunc", <-ran, isFunc(func() {}), isFunc(reflect.Zero(m).Interface()))
	return true`,
			want: []string{"afterfunc true true true"},
		},
		{
			// The new code dereferences a nil pointer, which the CPU traps
			// at a PC in the hot image. The runtime has to turn the fault
			// into a panic that code from the original build recovers, as
			// it does for a fault in the original build; on Windows it
			// ended the program (lsegal/forgo#247).
			name: "nilderef",
			gen0: `fmt.Println("gen0", i)
	return false`,
			gen1: `fmt.Println("nil", guard(func() string { return none.Note }))
	fmt.Println("after", func() (s string) {
		defer func() { s = fmt.Sprint(recover() != nil) }()
		return none.Note
	}())
	return true`,
			want: []string{
				"nil recovered: runtime error: invalid memory address or nil pointer dereference",
				"after true",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gen1, want := tc.gen1, tc.want
			if gen1 == "" {
				gen1, want = watchReloadGen1, watchReloadWant
			}
			testWatchReload(t,
				strings.Replace(watchReloadSource, "GEN", tc.gen0, 1),
				strings.Replace(watchReloadSource, "GEN", gen1, 1), want)
		})
	}
}

// watchTypeChangeSource is the program TestWatchReloadTypeChange runs. Each
// upper-case placeholder is filled in by the case, first with the original
// build's code and then, while it is running, with the edit.
const watchTypeChangeSource = `package main

import (
	"fmt"
	"os"
	"reflect"
	"time"
)

type item struct {
	A int
	FIELDS
}

func (it item) describe() string {
	DESCRIBE
}

func label(LABELPARAMS) string {
	LABELBODY
}

// ticks counts the iterations of main's loop: a reload keeps it.
var ticks int

// kept holds a value the original build boxed.
var kept any = item{A: 1}

var inited string

INIT

func render(i int) bool {
	RENDER
}

func main() {
	if kept == nil {
		os.Exit(4)
	}
	_ = reflect.TypeOf
	for i := 0; i < 600; i++ {
		ticks++
		if render(i) {
			os.Exit(0)
		}
		time.Sleep(200 * time.Millisecond)
	}
	fmt.Println("no reload happened")
	os.Exit(3)
}
`

// watchTypeChangeGen0 is the code every TestWatchReloadTypeChange case
// starts with.
var watchTypeChangeGen0 = map[string]string{
	"FIELDS":      "",
	"DESCRIBE":    `return fmt.Sprint("A=", it.A)`,
	"LABELPARAMS": "n int",
	"LABELBODY":   `return fmt.Sprint("label ", n)`,
	"INIT":        `func init() { inited += "a" }`,
	"RENDER": `fmt.Println("gen0", i, item{A: i}.describe(), label(i))
	return false`,
}

// TestWatchReloadTypeChange reloads edits that change a type, a function's
// signature, or a package's initialization in place, without a restart
// (lsegal/forgo#64).
func TestWatchReloadTypeChange(t *testing.T) {
	skipUnlessHotReload(t)

	for _, tc := range []struct {
		name string
		gen1 map[string]string // replaces watchTypeChangeGen0's entries
		want []string
	}{
		{
			// A struct gains a field. The new code builds, formats and
			// reflects on the rebuilt type, and its method, whose receiver
			// grew, is rebuilt with it.
			name: "structfield",
			gen1: map[string]string{
				"FIELDS":   "B string",
				"DESCRIBE": `return fmt.Sprint("A=", it.A, " B=", it.B)`,
				"RENDER": `v := item{A: 2, B: "new"}
	fmt.Println("gen1", v.describe(), reflect.TypeOf(v).NumField(), fmt.Sprintf("%+v", v), ticks > 1)
	return true`,
			},
			want: []string{"gen1 A=2 B=new 2 {A:2 B:new} true"},
		},
		{
			// A function's signature changes.
			name: "signature",
			gen1: map[string]string{
				"LABELPARAMS": "n int, suffix string",
				"LABELBODY":   `return fmt.Sprint("label ", n, suffix)`,
				"RENDER": `fmt.Println("gen1", label(5, "!"), ticks > 1)
	return true`,
			},
			want: []string{"gen1 label 5! true"},
		},
		{
			// The package gains an init function: it runs once, the one
			// the program already ran does not run again, and the
			// package's existing state is kept.
			name: "init",
			gen1: map[string]string{
				"INIT": `func init() { inited += "a" }
func init() { inited += "b" }`,
				"RENDER": `fmt.Println("gen1 init", inited, ticks > 1)
	return true`,
			},
			want: []string{"gen1 init ab true"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fill := func(gen map[string]string) string {
				src := watchTypeChangeSource
				for k, v := range watchTypeChangeGen0 {
					if g, ok := gen[k]; ok {
						v = g
					}
					src = strings.Replace(src, k, v, 1)
				}
				return src
			}
			testWatchReload(t, fill(nil), fill(tc.gen1), tc.want)
		})
	}
}

func skipUnlessHotReload(t *testing.T) {
	t.Helper()
	switch {
	case runtime.GOOS != "linux" && runtime.GOOS != "windows" && runtime.GOOS != "darwin",
		runtime.GOARCH != "amd64" && !(runtime.GOARCH == "arm64" && runtime.GOOS == "darwin"):
		t.Skipf("hot reload is not supported on %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	testenv.MustHaveGoBuild(t)
	if testing.Short() {
		t.Skip("builds and runs programs")
	}
}

func testWatchReload(t *testing.T, src0, src1 string, want []string) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module reload\n\ngo 1.25\n")
	write("main.go", src0)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, testenv.GoToolPath(t), "run", "--watch", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=", "GOTOOLCHAIN=local")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	// The program starts printing before the watcher has taken its first
	// look at the source tree, so an edit made right away could already be
	// part of what it considers unchanged. Save the new source every five
	// seconds the old code keeps running instead; the watcher compares
	// modification times, so each save is a change until one is reloaded.
	var out []string
	saved := time.Time{}
	sc := bufio.NewScanner(stdout)
	for sc.Scan() {
		line := sc.Text()
		out = append(out, line)
		if strings.Contains(line, "gen0 ") && time.Since(saved) > 5*time.Second {
			write("main.go", src1)
			saved = time.Now()
		}
	}
	if err := sc.Err(); err != nil {
		t.Errorf("reading the program's output: %v", err)
	}
	err = cmd.Wait()
	got := strings.Join(out, "\n")
	if err != nil {
		t.Fatalf("forgo run --watch: %v\nstdout:\n%s\nstderr:\n%s", err, got, stderr.String())
	}
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("output does not contain %q\nstdout:\n%s\nstderr:\n%s", w, got, stderr.String())
		}
	}
	if !strings.Contains(stderr.String(), "forgo: reloaded") {
		t.Errorf("stderr does not report a reload:\n%s", stderr.String())
	}
	if strings.Contains(stderr.String(), "restart") || strings.Contains(stderr.String(), "reload failed") {
		t.Errorf("stderr reports a reload that was not applied in place:\n%s", stderr.String())
	}
}

// TestSnapshotTreeSkipsDotDirs checks that the watcher leaves out folders
// below the watched root whose names start with a dot, such as git worktrees
// kept in .worktrees, but still watches a root that is itself inside a dot
// folder (lsegal/forgo#304).
func TestSnapshotTreeSkipsDotDirs(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".worktrees", "main")
	files := map[string]bool{
		"main.go":                   true,
		"pkg/lib.fgo":               true,
		"pkg/_internal/x.go":        true,
		".worktrees/other/main.go":  false,
		".hidden/deep/lib.fgo":      false,
		"pkg/.cache/gen.go":         false,
		".git/hooks/hook.go":        false,
		"vendor/example.com/m/m.go": false,
		"testdata/prog.go":          false,
		"node_modules/pkg/index.go": false,
		"README.md":                 false,
	}
	for name := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("package p\n"), 0o666); err != nil {
			t.Fatal(err)
		}
	}

	for _, r := range []string{root, root + string(filepath.Separator)} {
		snap := snapshotTree([]string{r}, "")
		for name, want := range files {
			path := filepath.Join(r, filepath.FromSlash(name))
			if _, got := snap[path]; got != want {
				t.Errorf("root %q: watched %s = %v, want %v", r, name, got, want)
			}
		}
	}

	// The root itself starts with a dot.
	dotRoot := filepath.Join(root, ".worktrees", "other")
	if _, ok := snapshotTree([]string{dotRoot}, "")[filepath.Join(dotRoot, "main.go")]; !ok {
		t.Errorf("root %s inside a dot folder: main.go not watched", dotRoot)
	}

	// Editing a file in a dot folder leaves the snapshot unchanged, so no
	// reload happens.
	before := snapshotTree([]string{root}, "")
	edited := filepath.Join(root, ".worktrees", "other", "main.go")
	if err := os.WriteFile(edited, []byte("package p\n\nvar x int\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if !sameTree(before, snapshotTree([]string{root}, "")) {
		t.Errorf("editing %s changed the watched snapshot", edited)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package p\n\nvar x int\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if sameTree(before, snapshotTree([]string{root}, "")) {
		t.Errorf("editing main.go did not change the watched snapshot")
	}
}

// TestChangesProgram checks which hot-link manifests the watcher delivers: one
// that changes nothing in the running program is not mapped, so saves without
// effect do not use up the reserved region (lsegal/forgo#304).
func TestChangesProgram(t *testing.T) {
	for _, tc := range []struct {
		manifest string
		want     bool
	}{
		{"", false},
		{"moduledata 1000\n", false},
		{"moduledata 1000\nnote a new variable needs code to run\n", false},
		{"moduledata 1000\npatch 10 20 # main.render\n", true},
		{"moduledata 1000\nslot 10 20 r # go:itab.main.T,main.I\n", true},
		{"moduledata 1000\nmethodoff 10 20 text r # main.T.M\n", true},
		{"moduledata 1000\nnewpkg example.com/m/newdep\n", true},
	} {
		if got := changesProgram(tc.manifest); got != tc.want {
			t.Errorf("changesProgram(%q) = %v, want %v", tc.manifest, got, tc.want)
		}
	}
}
