// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.runtimecgopurego && ((linux && !android) || darwin) && (amd64 || arm64)

// Unloading a c-shared library (dlclose) with the pure Go runtime/cgo. This
// is gcc_forgo_unload_unix.c in Go; see there for how each part works, and
// runtime/forgo_unload.go for the whole sequence.
//
// The C implementation's destructor is a C function that the library's
// loader runs. Here x_cgo_forgo_lib_init registers x_cgo_forgo_fini with
// __cxa_atexit for the library's __dso_handle instead, which the loader
// runs the same way when it unloads the library.

package cgo

import (
	"internal/abi"
	"internal/runtime/atomic"
	"unsafe"
)

// The runtime's hooks, which forgoUnloadHooks fills in. The runtime calls
// them through asmcgocall as C functions.
//
//go:linkname forgoLibInitHook _cgo_forgo_lib_init
//go:linkname forgoJoinHook _cgo_forgo_join
//go:linkname forgoM0ExitHook _cgo_forgo_m0_exit
//go:linkname forgoSigStubInitHook _cgo_forgo_sigstub_init
var (
	forgoLibInitHook     uintptr
	forgoJoinHook        uintptr
	forgoM0ExitHook      uintptr
	forgoSigStubInitHook uintptr
)

// C-callable assembly entry points; see forgo_purego_unix_*.s.
func x_cgo_forgo_lib_init()
func x_cgo_forgo_join()
func x_cgo_forgo_sigstub_init()
func x_cgo_forgo_m0_main()
func x_cgo_forgo_m0_exit()
func x_cgo_forgo_fini()

// forgoUnloadHooks fills in the runtime's hooks for unloading. It runs
// from runtime.libInit, without a g.
//
//go:nosplit
//go:norace
func forgoUnloadHooks() {
	forgoLibInitHook = abi.FuncPCABI0(x_cgo_forgo_lib_init)
	forgoJoinHook = abi.FuncPCABI0(x_cgo_forgo_join)
	forgoM0ExitHook = abi.FuncPCABI0(x_cgo_forgo_m0_exit)
	forgoSigStubInitHook = abi.FuncPCABI0(x_cgo_forgo_sigstub_init)
}

// The library's __dso_handle, which identifies it to __cxa_atexit. Only
// forgoLibInit refers to it, so only libraries link it.
//
//go:cgo_import_static __dso_handle
//go:linkname _cgo_forgo_dso_handle __dso_handle
var _cgo_forgo_dso_handle byte

var (
	forgoLib      uint32  // unloading is enabled
	forgoUnloadFn uintptr // runtime.forgoUnloadCallback

	// The runtime's threads, which the unload joins. forgoThreadsMu is a
	// spin lock, since threads take it without a g.
	forgoThreadsMu  uint32
	forgoThreads    uintptr // malloc'd array of pthread_t
	forgoNThreads   uintptr
	forgoCapThreads uintptr
	forgoJoining    bool

	// forgoM0SP is where x_cgo_forgo_m0_exit returns to the runtime's
	// first thread's start function; see x_cgo_forgo_m0_main.
	forgoM0SP uintptr

	// Locked by an exit handler when the process exits; see forgoNoteLoaded.
	forgoExitMu uintptr
)

// forgoUnloadArg is filled in by runtime.forgoUnload.
// Keep in sync with forgoUnloadArg in runtime/forgo_unload.go.
type forgoUnloadArg struct {
	ok          uintptr
	regions     uintptr
	nregions    uintptr
	regionsSize uintptr
	tlsKey      uintptr
	sigstub     uintptr
}

var forgoUnloadArgs forgoUnloadArg

// forgoLibInit is x_cgo_forgo_lib_init: it enables unloading. fn is the Go
// function that runs the teardown. Called before the runtime creates any
// thread, without a g.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoLibInit(fn uintptr) {
	if int32(asmcgocallNoG(uintptr(forgo_libc_cxa_atexit), abi.FuncPCABI0(x_cgo_forgo_fini), 0, uintptr(unsafe.Pointer(&_cgo_forgo_dso_handle)), 0, 0, 0)) != 0 {
		return // no destructor; the library stays loaded, as before
	}
	forgoUnloadFn = fn
	atomic.Store(&forgoLib, 1)
}

//go:nosplit
//go:norace
func forgoThreadsLock() {
	for !atomic.Cas(&forgoThreadsMu, 0, 1) {
		runtime_cgoUsleep(1)
	}
}

//go:nosplit
//go:norace
func forgoThreadsUnlock() {
	atomic.Store(&forgoThreadsMu, 0)
}

//go:nosplit
//go:norace
//go:nocheckptr
func forgoThreadAt(i uintptr) *uintptr {
	return (*uintptr)(unsafe.Pointer(forgoThreads + i*unsafe.Sizeof(uintptr(0))))
}

// forgoThreadsGrow makes room for one more thread in the list. The list
// must be locked, or the runtime not yet started.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoThreadsGrow() {
	if forgoNThreads < forgoCapThreads {
		return
	}
	ncap := 2 * forgoCapThreads
	if ncap == 0 {
		ncap = 16
	}
	n := asmcgocallNoG(uintptr(forgo_libc_realloc), forgoThreads, ncap*unsafe.Sizeof(uintptr(0)), 0, 0, 0, 0)
	if n == 0 {
		cgoFatal("runtime/cgo: out of memory in thread_start\n\x00")
	}
	forgoThreads = n
	forgoCapThreads = ncap
}

// forgoThreadCreate creates a runtime thread. In a library that can be
// unloaded the thread is joinable and listed for the unload, and ok is
// true; otherwise ok is false and the caller creates a detached thread, as
// before. It needs no g.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoThreadCreate(thread *uintptr, attr *pthreadAttr, pfn, arg uintptr) (err int32, ok bool) {
	if atomic.Load(&forgoLib) == 0 {
		return 0, false
	}
	asmcgocallNoG(uintptr(libc_pthread_attr_setdetachstate), uintptr(unsafe.Pointer(attr)), forgoPthreadCreateJoinable, 0, 0, 0, 0)
	// Hold the lock until the thread is listed, so that a thread that
	// exits at once cannot miss itself in the list and stay joinable.
	forgoThreadsLock()
	forgoThreadsGrow()
	err = cgoTryPthreadCreateNoG(thread, attr, pfn, arg)
	if err == 0 {
		*forgoThreadAt(forgoNThreads) = *thread
		forgoNThreads++
	}
	forgoThreadsUnlock()
	return err, true
}

// forgoThreadDone is called by a runtime thread just before it returns from
// its start function, without a g. Outside an unload the thread detaches
// itself, as it would have been detached from the start; during one the
// unload joins it.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoThreadDone() {
	if atomic.Load(&forgoLib) == 0 {
		return
	}
	self := asmcgocallNoG(uintptr(libc_pthread_self), 0, 0, 0, 0, 0, 0)
	forgoThreadsLock()
	if !forgoJoining {
		for i := uintptr(0); i < forgoNThreads; i++ {
			if *forgoThreadAt(i) == self {
				forgoNThreads--
				*forgoThreadAt(i) = *forgoThreadAt(forgoNThreads)
				break
			}
		}
		asmcgocallNoG(uintptr(forgo_libc_pthread_detach), self, 0, 0, 0, 0, 0)
	}
	forgoThreadsUnlock()
}

// forgoJoin is x_cgo_forgo_join: it waits for every runtime thread to
// exit. The runtime calls it once all of its threads have left Go code for
// good.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoJoin(_ uintptr) {
	self := asmcgocallNoG(uintptr(libc_pthread_self), 0, 0, 0, 0, 0, 0)
	forgoThreadsLock()
	forgoJoining = true
	forgoThreadsUnlock()
	for i := uintptr(0); i < forgoNThreads; i++ {
		if t := *forgoThreadAt(i); t != self {
			asmcgocallNoG(uintptr(forgo_libc_pthread_join), t, 0, 0, 0, 0, 0)
		}
	}
	asmcgocallNoG(uintptr(forgo_libc_free), forgoThreads, 0, 0, 0, 0, 0)
	forgoThreads = 0
	forgoNThreads, forgoCapThreads = 0, 0
}

// forgoSysThreadCreate starts the runtime's first thread in a library that
// can be unloaded, and reports whether it did. That thread never returns
// from runtime.rt0_go, so x_cgo_forgo_m0_main runs it and the unload leaves
// it with x_cgo_forgo_m0_exit.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoSysThreadCreate(fn unsafe.Pointer) (int32, bool) {
	if atomic.Load(&forgoLib) == 0 {
		return 0, false
	}
	// No other thread runs yet, so this needs no lock, and it uses no
	// stack for the attributes: it runs at the end of a chain of nosplit
	// calls from the library's initializer.
	attr := &forgoM0.attr
	asmcgocallNoG(uintptr(libc_pthread_attr_init), uintptr(unsafe.Pointer(attr)), 0, 0, 0, 0, 0)
	asmcgocallNoG(uintptr(libc_pthread_attr_setdetachstate), uintptr(unsafe.Pointer(attr)), forgoPthreadCreateJoinable, 0, 0, 0, 0)
	forgoThreadsGrow()
	err := cgoTryPthreadCreateNoG(&forgoM0.thread, attr, abi.FuncPCABI0(x_cgo_forgo_m0_main), uintptr(fn))
	if err == 0 {
		*forgoThreadAt(forgoNThreads) = forgoM0.thread
		forgoNThreads++
	}
	asmcgocallNoG(uintptr(libc_pthread_attr_destroy), uintptr(unsafe.Pointer(attr)), 0, 0, 0, 0, 0)
	return err, true
}

// forgoM0 holds forgoSysThreadCreate's thread and its attributes.
var forgoM0 struct {
	attr   pthreadAttr
	thread uintptr
}

// forgoNoteLoaded runs on the first call into the library, before the
// runtime reports that it is initialized. It registers an exit handler so
// the destructor can tell process exit from an unload: exit runs the
// handlers registered later first, while dlclose runs only the ones
// registered for the library being closed. The handler is
// pthread_mutex_lock on memory that is never freed, so neither runs code
// from the library or touches its memory after it is gone.
//
//go:norace
//go:nocheckptr
func forgoNoteLoaded() {
	if atomic.Load(&forgoLib) == 0 || forgoExitMu != 0 {
		return
	}
	m := asmcgocall(uintptr(forgo_libc_malloc), forgoMutexSize, 0, 0, 0, 0, 0)
	if m == 0 {
		return
	}
	asmcgocall(uintptr(forgo_libc_pthread_mutex_init), m, 0, 0, 0, 0, 0)
	if int32(asmcgocall(uintptr(forgo_libc_cxa_atexit), uintptr(forgo_libc_pthread_mutex_lock), m, 0, 0, 0, 0)) != 0 {
		asmcgocall(uintptr(forgo_libc_free), m, 0, 0, 0, 0, 0)
		return
	}
	forgoExitMu = m
}

//go:nosplit
//go:norace
//go:nocheckptr
func forgoExiting() bool {
	if forgoExitMu == 0 {
		// Never called into; treat it as an unload.
		return false
	}
	if int32(asmcgocallNoG(uintptr(forgo_libc_pthread_mutex_trylock), forgoExitMu, 0, 0, 0, 0, 0)) != 0 {
		return true
	}
	asmcgocallNoG(uintptr(forgo_libc_pthread_mutex_unlock), forgoExitMu, 0, 0, 0, 0, 0)
	return false
}

// forgoFini is x_cgo_forgo_fini, the library's destructor. It runs on the
// thread that unloads the library, or exits the process, without a g.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoFini() {
	crosscall2 := atomic.Loaduintptr(&x_crosscall2_ptr)
	if atomic.Load(&forgoLib) == 0 || forgoUnloadFn == 0 || crosscall2 == 0 {
		return
	}
	if forgoExiting() {
		// The process is exiting; leave the runtime running, as it
		// always has.
		return
	}
	// Wait for the runtime to start; crosscall2 needs no context.
	cgoWaitRuntimeInit()

	// Not on the stack, which this nosplit function can't spare; only
	// the loader calls it, one library at a time.
	a := &forgoUnloadArgs
	asmcgocallNoG(crosscall2, forgoUnloadFn, uintptr(unsafe.Pointer(a)), unsafe.Sizeof(*a), 0, 0, 0)
	if a.ok == 0 {
		return
	}

	forgoSigStubRelease(a.sigstub)
	// Delete the key that binds Ms to C threads, so that threads exiting
	// after the library is unloaded do not run its destructor.
	if atomic.Loaduintptr(&pthread_key_created) != 0 {
		asmcgocallNoG(uintptr(forgo_libc_pthread_key_delete), atomic.Loaduintptr(&pthread_g), 0, 0, 0, 0, 0)
		atomic.Storeuintptr(&pthread_key_created, 0)
	}
	if a.tlsKey != 0 {
		asmcgocallNoG(uintptr(forgo_libc_pthread_key_delete), a.tlsKey-1, 0, 0, 0, 0, 0)
	}
	for i := uintptr(0); i < a.nregions; i++ {
		r := (*[2]uintptr)(unsafe.Pointer(a.regions + 2*i*unsafe.Sizeof(uintptr(0))))
		asmcgocallNoG(uintptr(forgo_libc_munmap), r[0], r[1], 0, 0, 0, 0)
	}
	if a.regions != 0 {
		asmcgocallNoG(uintptr(forgo_libc_munmap), a.regions, a.regionsSize, 0, 0, 0, 0)
	}
}

// The signal handler stub; see gcc_forgo_unload_unix.c. The stub's code,
// and its table's layout, are the same as there, so that runtimes built
// with either implementation of runtime/cgo find each other's stubs.

// forgoSigStubTable is the stub's table.
// Keep in sync with struct forgo_sigstub_table in gcc_forgo_unload_unix.c.
type forgoSigStubTable struct {
	owner    uintptr
	signalFn uintptr
	raiseFn  uintptr
	spare    uintptr
	ent      [128]struct{ fn, kind uintptr }
	active   [128]uint32
	next     uintptr
}

//go:nosplit
//go:norace
func forgoPageSize() uintptr {
	return asmcgocallNoG(uintptr(forgo_libc_sysconf), forgoSCPageSize, 0, 0, 0, 0, 0)
}

// forgoSigStubTableOf returns the table of the stub whose entry point is h,
// or nil when h is not a stub. h must be 0 or a signal handler, so that its
// first bytes are readable code.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoSigStubTableOf(h uintptr) *forgoSigStubTable {
	pg := forgoPageSize()
	if h == 0 || h%pg != 0 {
		return nil
	}
	for i := uintptr(0); i < uintptr(len(forgoSigStubCode)); i++ {
		if *(*byte)(unsafe.Pointer(h + i)) != forgoSigStubCode[i] {
			return nil
		}
	}
	t := *(*uintptr)(unsafe.Pointer(h + uintptr(len(forgoSigStubCode))))
	if t != h+pg {
		return nil
	}
	return (*forgoSigStubTable)(unsafe.Pointer(t))
}

// forgoSigaction receives a struct sigaction for forgoSigurgHandler. It is
// not on the stack, which the destructor's nosplit calls can't spare. Its
// callers run while the library is initialized or unloaded, one at a time.
var forgoSigaction [32]uintptr

// forgoSigurgHandler returns the process's handler for SIGURG, the signal
// every Go runtime installs a handler for and sends to its own threads, or 0
// when it has none.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoSigurgHandler() uintptr {
	// The handler is the first field of struct sigaction.
	sa := &forgoSigaction
	if int32(asmcgocallNoG(uintptr(forgo_libc_sigaction), forgoSIGURG, 0, uintptr(unsafe.Pointer(sa)), 0, 0, 0)) != 0 {
		return 0
	}
	if h := sa[0]; h != forgoSIG_DFL && h != forgoSIG_IGN {
		return h
	}
	return 0
}

// forgoSigStubUnmap unmaps the stub of table t and the spares kept there,
// and theirs.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoSigStubUnmap(t *forgoSigStubTable) {
	pg := forgoPageSize()
	t.next = 0
	for work := t; work != nil; {
		s := work
		work = (*forgoSigStubTable)(unsafe.Pointer(s.next))
		for c := (*forgoSigStubTable)(unsafe.Pointer(s.spare)); c != nil; {
			n := (*forgoSigStubTable)(unsafe.Pointer(c.next))
			c.next = uintptr(unsafe.Pointer(work))
			work = c
			c = n
		}
		asmcgocallNoG(uintptr(forgo_libc_munmap), uintptr(unsafe.Pointer(s))-pg, 2*pg, 0, 0, 0, 0)
	}
}

// forgoSigStubRelease gives up the stub at base, which no handler forwards
// to any more and in which no thread is counted. It runs when the handlers
// below this runtime's are installed again. The loader runs constructors
// and destructors one at a time, so the spares need no lock.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoSigStubRelease(base uintptr) {
	if base == 0 {
		return
	}
	t := (*forgoSigStubTable)(unsafe.Pointer(base + forgoPageSize()))
	h := forgoSigurgHandler()
	if h == 0 {
		forgoSigStubUnmap(t)
		return
	}
	below := forgoSigStubTableOf(h)
	if below == nil {
		// The handler of a Go program, say, which has no place for
		// spares. Leave the stub mapped.
		return
	}
	t.next = below.spare
	below.spare = uintptr(unsafe.Pointer(t))
}

// forgoSigStubInit is x_cgo_forgo_sigstub_init: it maps the stub, or takes
// a spare one. a holds the runtime's handler (in), then the stub's entry
// point, which is also the start of its mapping, and its table (out). The
// outputs stay zero when the stub cannot be mapped, such as under a
// hardened runtime that refuses executable memory; the runtime then
// installs its handler directly. Called from the runtime without a g,
// before it installs any handler.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoSigStubInit(a *[3]uintptr) {
	pg := forgoPageSize()
	below := forgoSigStubTableOf(forgoSigurgHandler())
	if below != nil && below.spare != 0 {
		t := (*forgoSigStubTable)(unsafe.Pointer(below.spare))
		below.spare = t.next
		t.next = 0
		atomic.StoreReluintptr(&t.owner, a[0])
		a[1] = uintptr(unsafe.Pointer(t)) - pg
		a[2] = uintptr(unsafe.Pointer(t))
		return
	}
	p := asmcgocallNoG(uintptr(forgo_libc_mmap), 0, 2*pg, forgoPROT_READ|forgoPROT_WRITE, forgoMAP_PRIVATE|forgoMAP_ANON, ^uintptr(0), 0)
	if p == ^uintptr(0) {
		return
	}
	t := (*forgoSigStubTable)(unsafe.Pointer(p + pg))
	t.owner = a[0]
	t.signalFn = uintptr(forgo_libc_signal)
	t.raiseFn = uintptr(forgo_libc_raise)
	for i := uintptr(0); i < uintptr(len(forgoSigStubCode)); i++ {
		*(*byte)(unsafe.Pointer(p + i)) = forgoSigStubCode[i]
	}
	*(*uintptr)(unsafe.Pointer(p + uintptr(len(forgoSigStubCode)))) = uintptr(unsafe.Pointer(t))
	if int32(asmcgocallNoG(uintptr(forgo_libc_mprotect), p, pg, forgoPROT_READ|forgoPROT_EXEC, 0, 0, 0)) != 0 {
		asmcgocallNoG(uintptr(forgo_libc_munmap), p, 2*pg, 0, 0, 0, 0)
		return
	}
	forgoClearCache(p, p+pg)
	a[1] = p
	a[2] = uintptr(unsafe.Pointer(t))
}

// forgoSigStubOwner returns the handler of the runtime that installed h
// through its stub while that runtime is loaded, and 0 when h is not a
// stub or its runtime is gone. h must be a signal handler that no loaded
// module holds, so that its first bytes are readable code.
//
//go:nosplit
//go:norace
//go:nocheckptr
func forgoSigStubOwner(h uintptr) uintptr {
	t := forgoSigStubTableOf(h)
	if t == nil {
		return 0
	}
	return atomic.LoadAcquintptr(&t.owner)
}

const (
	forgoSIG_DFL     = 0
	forgoSIG_IGN     = 1
	forgoPROT_READ   = 0x1
	forgoPROT_WRITE  = 0x2
	forgoPROT_EXEC   = 0x4
	forgoMAP_PRIVATE = 0x2

	// Large enough for pthread_mutex_t.
	forgoMutexSize = 128
)
