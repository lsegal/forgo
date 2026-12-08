// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package runtime_test

import (
	"bufio"
	"bytes"
	"fmt"
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func TestVectoredHandlerExceptionInNonGoThread(t *testing.T) {
	if *flagQuick {
		t.Skip("-quick")
	}
	if strings.HasPrefix(testenv.Builder(), "windows-amd64-2012") {
		testenv.SkipFlaky(t, 49681)
	}
	testenv.MustHaveGoBuild(t)
	testenv.MustHaveCGO(t)
	testenv.MustHaveExecPath(t, "gcc")
	testprog.Lock()
	defer testprog.Unlock()
	dir := t.TempDir()

	// build c program
	dll := filepath.Join(dir, "veh.dll")
	cmd := exec.Command("gcc", "-shared", "-o", dll, "testdata/testwinlibthrow/veh.c")
	out, err := testenv.CleanCmdEnv(cmd).CombinedOutput()
	if err != nil {
		t.Fatalf("failed to build c exe: %s\n%s", err, out)
	}

	// build go exe
	exe := filepath.Join(dir, "test.exe")
	cmd = exec.Command(testenv.GoToolPath(t), "build", "-o", exe, "testdata/testwinlibthrow/main.go")
	out, err = testenv.CleanCmdEnv(cmd).CombinedOutput()
	if err != nil {
		t.Fatalf("failed to build go library: %s\n%s", err, out)
	}

	// run test program in same thread
	cmd = exec.Command(exe)
	out, err = testenv.CleanCmdEnv(cmd).CombinedOutput()
	if err == nil {
		t.Fatal("error expected")
	}
	if _, ok := err.(*exec.ExitError); ok && len(out) > 0 {
		if !bytes.Contains(out, []byte("Exception 0x2a")) {
			t.Fatalf("unexpected failure while running executable: %s\n%s", err, out)
		}
	} else {
		t.Fatalf("unexpected error while running executable: %s\n%s", err, out)
	}
	// run test program in a new thread
	cmd = exec.Command(exe, "thread")
	out, err = testenv.CleanCmdEnv(cmd).CombinedOutput()
	if err == nil {
		t.Fatal("error expected")
	}
	if err, ok := err.(*exec.ExitError); ok {
		if err.ExitCode() != 42 {
			t.Fatalf("unexpected failure while running executable: %s\n%s", err, out)
		}
	} else {
		t.Fatalf("unexpected error while running executable: %s\n%s", err, out)
	}
}

func TestVectoredHandlerDontCrashOnLibrary(t *testing.T) {
	if *flagQuick {
		t.Skip("-quick")
	}

	testenv.MustHaveGoBuild(t)
	testenv.MustHaveCGO(t)
	testenv.MustHaveExecPath(t, "gcc")
	testprog.Lock()
	defer testprog.Unlock()
	dir := t.TempDir()

	// build go dll
	dll := filepath.Join(dir, "testwinlib.dll")
	cmd := exec.Command(testenv.GoToolPath(t), "build", "-o", dll, "-buildmode", "c-shared", "testdata/testwinlib/main.go")
	out, err := testenv.CleanCmdEnv(cmd).CombinedOutput()
	if err != nil {
		t.Fatalf("failed to build go library: %s\n%s", err, out)
	}

	// build c program
	exe := filepath.Join(dir, "test.exe")
	cmd = exec.Command("gcc", "-L"+dir, "-I"+dir, "-ltestwinlib", "-o", exe, "testdata/testwinlib/main.c")
	out, err = testenv.CleanCmdEnv(cmd).CombinedOutput()
	if err != nil {
		t.Fatalf("failed to build c exe: %s\n%s", err, out)
	}

	// run test program
	cmd = exec.Command(exe)
	out, err = testenv.CleanCmdEnv(cmd).CombinedOutput()
	if err != nil {
		t.Fatalf("failure while running executable: %s\n%s", err, out)
	}
	var expectedOutput string
	if runtime.GOARCH == "arm64" {
		// TODO: remove when windows/arm64 support SEH stack unwinding.
		expectedOutput = "exceptionCount: 1\ncontinueCount: 1\nunhandledCount: 0\n"
	} else {
		expectedOutput = "exceptionCount: 1\ncontinueCount: 1\nunhandledCount: 1\n"
	}
	// cleaning output
	cleanedOut := strings.ReplaceAll(string(out), "\r\n", "\n")
	if cleanedOut != expectedOutput {
		t.Errorf("expected output %q, got %q", expectedOutput, cleanedOut)
	}
}

func sendCtrlBreak(pid int) error {
	kernel32, err := syscall.LoadDLL("kernel32.dll")
	if err != nil {
		return fmt.Errorf("LoadDLL: %v\n", err)
	}
	generateEvent, err := kernel32.FindProc("GenerateConsoleCtrlEvent")
	if err != nil {
		return fmt.Errorf("FindProc: %v\n", err)
	}
	result, _, err := generateEvent.Call(syscall.CTRL_BREAK_EVENT, uintptr(pid))
	if result == 0 {
		return fmt.Errorf("GenerateConsoleCtrlEvent: %v\n", err)
	}
	return nil
}

// TestCtrlHandler tests that Go can gracefully handle closing the console window.
// See https://golang.org/issues/41884.
func TestCtrlHandler(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	t.Parallel()

	// build go program
	exe := filepath.Join(t.TempDir(), "test.exe")
	cmd := exec.Command(testenv.GoToolPath(t), "build", "-o", exe, "testdata/testwinsignal/main.go")
	out, err := testenv.CleanCmdEnv(cmd).CombinedOutput()
	if err != nil {
		t.Fatalf("failed to build go exe: %v\n%s", err, out)
	}

	// run test program
	cmd = exec.Command(exe)
	var stdout strings.Builder
	var stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	inPipe, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("Failed to create stdin pipe: %v", err)
	}
	// keep inPipe alive until the end of the test
	defer inPipe.Close()

	// in a new command window
	const _CREATE_NEW_CONSOLE = 0x00000010
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: _CREATE_NEW_CONSOLE,
		HideWindow:    true,
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
	}()

	// check child exited gracefully, did not timeout
	if err := cmd.Wait(); err != nil {
		t.Fatalf("Program exited with error: %v\n%s", err, &stderr)
	}

	// check child received, handled SIGTERM
	if expected, got := syscall.SIGTERM.String(), strings.TrimSpace(stdout.String()); expected != got {
		t.Fatalf("Expected '%s' got: %s", expected, got)
	}
}

// TestLibraryCtrlHandler tests that Go DLL allows calling program to handle console control events.
// See https://golang.org/issues/35965.
func TestLibraryCtrlHandler(t *testing.T) {
	if *flagQuick {
		t.Skip("-quick")
	}
	if runtime.GOARCH != "amd64" {
		t.Skip("this test can only run on windows/amd64")
	}
	testenv.MustHaveGoBuild(t)
	testenv.MustHaveCGO(t)
	testenv.MustHaveExecPath(t, "gcc")
	testprog.Lock()
	defer testprog.Unlock()
	dir := t.TempDir()

	// build go dll
	dll := filepath.Join(dir, "dummy.dll")
	cmd := exec.Command(testenv.GoToolPath(t), "build", "-o", dll, "-buildmode", "c-shared", "testdata/testwinlibsignal/dummy.go")
	out, err := testenv.CleanCmdEnv(cmd).CombinedOutput()
	if err != nil {
		t.Fatalf("failed to build go library: %s\n%s", err, out)
	}

	// build c program
	exe := filepath.Join(dir, "test.exe")
	cmd = exec.Command("gcc", "-o", exe, "testdata/testwinlibsignal/main.c")
	out, err = testenv.CleanCmdEnv(cmd).CombinedOutput()
	if err != nil {
		t.Fatalf("failed to build c exe: %s\n%s", err, out)
	}

	// run test program
	cmd = exec.Command(exe)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("Failed to create stdout pipe: %v", err)
	}
	outReader := bufio.NewReader(outPipe)

	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		if line, err := outReader.ReadString('\n'); err != nil {
			errCh <- fmt.Errorf("could not read stdout: %v", err)
		} else if strings.TrimSpace(line) != "ready" {
			errCh <- fmt.Errorf("unexpected message: %v", line)
		} else {
			errCh <- sendCtrlBreak(cmd.Process.Pid)
		}
	}()

	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("Program exited with error: %v\n%s", err, &stderr)
	}
}

func TestIssue59213(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("skipping windows only test")
	}
	if *flagQuick {
		t.Skip("-quick")
	}
	testenv.MustHaveGoBuild(t)
	testenv.MustHaveCGO(t)

	goEnv := func(arg string) string {
		cmd := testenv.Command(t, testenv.GoToolPath(t), "env", arg)
		cmd.Stderr = new(bytes.Buffer)

		line, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v\n%s", cmd, err, cmd.Stderr)
		}
		out := string(bytes.TrimSpace(line))
		t.Logf("%v: %q", cmd, out)
		return out
	}

	cc := goEnv("CC")
	cgoCflags := goEnv("CGO_CFLAGS")

	t.Parallel()

	tmpdir := t.TempDir()
	dllfile := filepath.Join(tmpdir, "test.dll")
	exefile := filepath.Join(tmpdir, "gotest.exe")

	// build go dll
	cmd := testenv.Command(t, testenv.GoToolPath(t), "build", "-o", dllfile, "-buildmode", "c-shared", "testdata/testwintls/main.go")
	out, err := testenv.CleanCmdEnv(cmd).CombinedOutput()
	if err != nil {
		t.Fatalf("failed to build go library: %s\n%s", err, out)
	}

	// build c program
	cmd = testenv.Command(t, cc, "-o", exefile, "testdata/testwintls/main.c")
	testenv.CleanCmdEnv(cmd)
	cmd.Env = append(cmd.Env, "CGO_CFLAGS="+cgoCflags)
	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("failed to build c exe: %s\n%s", err, out)
	}

	// run test program
	cmd = testenv.Command(t, exefile, dllfile, "GoFunc")
	out, err = testenv.CleanCmdEnv(cmd).CombinedOutput()
	if err != nil {
		t.Fatalf("failed: %s\n%s", err, out)
	}
}

// TestExceptionStackReserve checks that the per-stack OS reserve covers the
// CONTEXT the kernel pushes when it dispatches an exception on a goroutine
// stack, and that the stack guard and minimum stack allocation moved with it.
// See issue 81238.
func TestExceptionStackReserve(t *testing.T) {
	kernel32, err := syscall.LoadDLL("kernel32.dll")
	if err != nil {
		t.Fatal(err)
	}
	initializeContext, err := kernel32.FindProc("InitializeContext")
	if err != nil {
		t.Fatal(err)
	}
	// Same query and error handling as exceptionStackReserve.
	contextSize := func(flags uintptr) (n uint32, errno syscall.Errno) {
		_, _, e := initializeContext.Call(0, flags, 0, uintptr(unsafe.Pointer(&n)))
		if errno = e.(syscall.Errno); errno != runtime.ErrorInsufficientBuffer {
			return 0, errno
		}
		return n, 0
	}
	flags := uintptr(runtime.ContextAllXState)
	n, errno := contextSize(flags)
	switch {
	case errno == runtime.ErrorInvalidParameter && runtime.GOARCH == "arm64":
		fallthrough
	case errno == runtime.ErrorNotSupported:
		flags = runtime.ContextAll
		n, errno = contextSize(flags)
	}
	if errno != 0 {
		t.Fatalf("InitializeContext(%#x): %v", flags, errno)
	}
	exceptionRecord := uintptr(152)
	if runtime.GOARCH == "386" {
		exceptionRecord = 80
	}
	system, guard, fixed := runtime.StackSystem(), runtime.StackGuard(), runtime.FixedStack()
	t.Logf("InitializeContext(%#x) = %d bytes; stackSystem = %d, stackGuard = %d, fixedStack = %d",
		flags, n, system, guard, fixed)
	if system < uintptr(n)+exceptionRecord {
		t.Errorf("stackSystem %d cannot hold a %d-byte CONTEXT and a %d-byte EXCEPTION_RECORD", system, n, exceptionRecord)
	}
	if system < 4096 {
		t.Errorf("stackSystem %d is below the 4096-byte floor", system)
	}
	if guard < system {
		t.Errorf("stackGuard %d is below stackSystem %d", guard, system)
	}
	if fixed <= guard {
		t.Errorf("fixedStack %d is not above stackGuard %d", fixed, guard)
	}
}

// TestExceptionAfterStackGrowShrink recovers a hardware fault on a goroutine
// whose stack the GC has just shrunk, with this host's stackSystem. It runs
// in a subprocess because too small a reserve crashes the process.
func TestExceptionAfterStackGrowShrink(t *testing.T) {
	if os.Getenv("TEST_EXCEPTION_AFTER_STACK_GROW_SHRINK") != "1" {
		runSelfInSubprocess(t, "TestExceptionAfterStackGrowShrink", "TEST_EXCEPTION_AFTER_STACK_GROW_SHRINK")
		return
	}
	const deepTo = 80
	const parkAt = 0 // grow, fully return, then park
	var faulted bool
	var sizes stackSizes
	runParkedUnderGC(func(ready chan<- struct{}, resume <-chan struct{}) {
		faulted = faultAfterParkPoint(0, deepTo, parkAt, [1024]byte{}, ready, resume, &sizes)
	})
	sizes.requireShrink(t)
	if !faulted {
		t.Fatal("probe did not fault")
	}
}

// stackSizes holds a goroutine's stack size when it parks and when it
// resumes, so a test can fail if the GC did not shrink the stack.
type stackSizes struct {
	parked, resumed uintptr
}

func (s *stackSizes) requireShrink(t *testing.T) {
	t.Helper()
	t.Logf("stack %d bytes when parked, %d after resume", s.parked, s.resumed)
	if s.resumed >= s.parked {
		t.Fatalf("stack was not shrunk while parked (%d -> %d bytes); the test exercised nothing", s.parked, s.resumed)
	}
}

// TestExceptionReserveSurvivesShrink checks that shrinkstack leaves at least
// stackSystem below SP, with stackSystem forced large so that the test does
// not depend on the CPU. It runs in a subprocess because the change is
// permanent.
func TestExceptionReserveSurvivesShrink(t *testing.T) {
	if os.Getenv("TEST_EXCEPTION_RESERVE_SURVIVES_SHRINK") != "1" {
		runSelfInSubprocess(t, "TestExceptionReserveSurvivesShrink", "TEST_EXCEPTION_RESERVE_SURVIVES_SHRINK")
		return
	}
	// Halving the parked stack from 64 KiB to 32 KiB would leave less
	// than this below SP.
	const reserve = 30000
	runtime.SetStackSystem(reserve)

	// Grow deep, then park 7 frames (about 8 KiB) down, so the stack is
	// much larger than what is live and the GC tries to shrink it.
	const deepTo = 80
	const parkAt = 6
	var headroom uintptr
	var sizes stackSizes
	runParkedUnderGC(func(ready chan<- struct{}, resume <-chan struct{}) {
		growDeepReturnToParkPoint(0, deepTo, parkAt, [1024]byte{}, ready, resume, &headroom, &sizes)
	})
	sizes.requireShrink(t)
	if headroom < reserve {
		t.Fatalf("shrinkstack left %d bytes below SP, want at least the %d-byte reserve", headroom, reserve)
	}
}

// runSelfInSubprocess runs test in a new copy of the test binary with env
// set to 1, and fails if that run fails.
func runSelfInSubprocess(t *testing.T, test, env string) {
	t.Helper()
	cmd := testenv.CleanCmdEnv(testenv.Command(t, testenv.Executable(t), "-test.run=^"+test+"$", "-test.v"))
	cmd.Env = append(cmd.Env, env+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: "+test) {
		t.Fatalf("subprocess failed: %v\n%s", err, out)
	}
}

// runParkedUnderGC runs goroutine, waits until it has parked, runs the GC
// several times so that it can shrink the parked stack, then resumes it
// and waits for it to finish.
func runParkedUnderGC(goroutine func(ready chan<- struct{}, resume <-chan struct{})) {
	ready := make(chan struct{})
	resume := make(chan struct{})
	done := make(chan struct{})
	go func() {
		goroutine(ready, resume)
		close(done)
	}()
	<-ready
	for range 8 {
		runtime.GC()
	}
	close(resume)
	<-done
}

// growDeepReturnToParkPoint recurses to depth deepTo, returns to depth
// parkAt and parks there, leaving about parkAt KiB live in a much larger
// stack. On resume it records the headroom below SP before calling anything
// with a stack check, since that check would grow an undersized stack and
// hide the bug.
//
//go:noinline
func growDeepReturnToParkPoint(cur, deepTo, parkAt int, ballast [1024]byte, ready chan<- struct{}, resume <-chan struct{}, headroom *uintptr, sizes *stackSizes) {
	if cur < deepTo {
		growDeepReturnToParkPoint(cur+1, deepTo, parkAt, ballast, ready, resume, headroom, sizes)
	}
	if cur == parkAt {
		sizes.parked = runtime.StackSize()
		close(ready)
		<-resume
		*headroom = runtime.StackHeadroom()
		sizes.resumed = runtime.StackSize()
	}
}

// faultAfterParkPoint is like growDeepReturnToParkPoint, but on resume it
// takes a hardware fault inline, before any stack check, and recovers it.
//
//go:noinline
//go:nocheckptr
func faultAfterParkPoint(cur, deepTo, parkAt int, ballast [1024]byte, ready chan<- struct{}, resume <-chan struct{}, sizes *stackSizes) (faulted bool) {
	if cur < deepTo {
		faulted = faultAfterParkPoint(cur+1, deepTo, parkAt, ballast, ready, resume, sizes)
	}
	if cur == parkAt {
		old := debug.SetPanicOnFault(true)
		defer debug.SetPanicOnFault(old)
		defer func() {
			if recover() != nil {
				faulted = true
			}
		}()
		sizes.parked = runtime.StackSize()
		close(ready)
		<-resume
		sizes.resumed = runtime.StackSize()
		const unmapped = 0x1000
		_ = *(*byte)(unsafe.Pointer(uintptr(unmapped)))
	}
	return faulted
}
