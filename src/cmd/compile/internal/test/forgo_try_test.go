// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package test

import (
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// forgoTryModule writes a module holding main.fgo to a new temporary
// directory and returns the directory.
func forgoTryModule(t *testing.T, src string) string {
	dir := t.TempDir()
	for name, data := range map[string]string{
		"go.mod":   "module fgotry\n\ngo 1.27\n",
		"main.fgo": src,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestForgoTrySwitch runs ? in switch and select clauses, in a switch tag
// or type switch guard after an init statement, and in an if condition
// after an init statement or in an else if (issue #155).
func TestForgoTrySwitch(t *testing.T) {
	testenv.MustHaveGoRun(t)
	t.Parallel()

	const src = `package main

import (
	"errors"
	"fmt"
)

func get(k int) (int, error) {
	if k < 0 {
		return 0, errors.New("neg")
	}
	return k * 10, nil
}

func check(k int) error {
	if k == 3 {
		return errors.New("three")
	}
	return nil
}

func clause(k int) (_ int, err error) {
	switch k {
	case 1:
		n := get(k)?
		return n, nil
	case 3:
		check(k)?
	default:
		return get(-k)?, nil
	}
	return 0, nil
}

func tag(k int) (_ string, err error) {
	switch v := k - 1; get(v)? {
	case 0:
		return "zero", nil
	default:
		return fmt.Sprint(v), nil
	}
}

func guard(k int) (_ string, err error) {
	box := func(k int) (_ any, err error) { return get(k)?, nil }
	switch v := k; w := box(v)?.(type) {
	case int:
		if w > 100 {
			break
		}
		return fmt.Sprint("int ", w), nil
	}
	return "big", nil
}

func sel(ch chan int) (_ int, err error) {
	select {
	case k := <-ch:
		return get(k)?, nil
	}
}

func loop(k int) (sum int, err error) {
L:
	for i := 0; i < 3; i++ {
		switch k {
		case 1:
			sum += get(i - k)?
		default:
			sum += get(i)?
			continue L
		}
	}
	return sum, nil
}

func cond(k int) (_ string, err error) {
	if v := k + 1; get(v)? > 50 {
		return "big", nil
	} else if w := v - 10; get(w)? > 0 {
		return "never", nil
	} else if get(k - 2)? > 0 {
		return "small", nil
	}
	return "tiny", nil
}

func main() {
	fmt.Println(clause(1))
	fmt.Println(clause(3))
	fmt.Println(clause(4))
	fmt.Println(tag(1))
	fmt.Println(tag(0))
	fmt.Println(tag(5))
	fmt.Println(guard(2))
	fmt.Println(guard(20))
	fmt.Println(guard(-1))
	ch := make(chan int, 2)
	ch <- 2
	fmt.Println(sel(ch))
	ch <- -2
	fmt.Println(sel(ch))
	fmt.Println(loop(0))
	fmt.Println(loop(1))
	fmt.Println(cond(10))
	fmt.Println(cond(3))
	fmt.Println(cond(-5))
}
`
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", ".")
	cmd.Dir = forgoTryModule(t, src)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go run: %v\n%s", err, out)
	}
	const want = `10 <nil>
0 three
0 neg
zero <nil>
 neg
4 <nil>
int 20 <nil>
big <nil>
 neg
20 <nil>
0 neg
30 <nil>
0 neg
big <nil>
 neg
 neg
`
	if got := string(out); got != want {
		t.Errorf("output:\n%s\nwant:\n%s", got, want)
	}
}

// TestForgoTryCaseErrors checks that a ? in a switch case expression or a
// select case, which cannot be hoisted ahead of the statement, is
// reported rather than crashing the compiler.
func TestForgoTryCaseErrors(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()

	const src = `package main

func get() (int, error) { return 1, nil }

func a(k int) (err error) {
	switch k {
	case get()?:
	}
	return
}

func b(ch chan int) (err error) {
	select {
	case ch <- get()?:
	}
	return
}

func main() {}
`
	cmd := testenv.Command(t, testenv.GoToolPath(t), "build", "-o", os.DevNull, ".")
	cmd.Dir = forgoTryModule(t, src)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("go build succeeded, want errors\n%s", out)
	}
	for _, want := range []string{
		"main.fgo:7:2: forgo: ? cannot be used in a switch case expression",
		"main.fgo:14:2: forgo: ? cannot be used in a select case",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(string(out), "internal compiler error") {
		t.Errorf("internal compiler error:\n%s", out)
	}
}
