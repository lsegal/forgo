// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import (
	"errors"
	"internal/abi"
	"runtime"
	"strconv"
	"sync"
	"unsafe"
)

// The Metal device talks to Metal through the Objective-C runtime, the
// way crypto/x509/internal/macos talks to Core Foundation: no cgo.

//go:cgo_ldflag "-framework"
//go:cgo_ldflag "Metal"
//go:cgo_ldflag "-framework"
//go:cgo_ldflag "CoreGraphics"
//go:cgo_ldflag "-framework"
//go:cgo_ldflag "CoreFoundation"
//go:cgo_ldflag "-lobjc"

//go:cgo_import_dynamic fgo_gpu_objc_msgSend objc_msgSend "/usr/lib/libobjc.A.dylib"
//go:cgo_import_dynamic fgo_gpu_objc_getClass objc_getClass "/usr/lib/libobjc.A.dylib"
//go:cgo_import_dynamic fgo_gpu_sel_registerName sel_registerName "/usr/lib/libobjc.A.dylib"
//go:cgo_import_dynamic fgo_gpu_objc_autoreleasePoolPush objc_autoreleasePoolPush "/usr/lib/libobjc.A.dylib"
//go:cgo_import_dynamic fgo_gpu_objc_autoreleasePoolPop objc_autoreleasePoolPop "/usr/lib/libobjc.A.dylib"
//go:cgo_import_dynamic fgo_gpu_MTLCreateSystemDefaultDevice MTLCreateSystemDefaultDevice "/System/Library/Frameworks/Metal.framework/Versions/A/Metal"
//go:cgo_import_dynamic fgo_gpu_CGMainDisplayID CGMainDisplayID "/System/Library/Frameworks/CoreGraphics.framework/Versions/A/CoreGraphics"
//go:cgo_import_dynamic fgo_gpu_CFStringCreateWithBytes CFStringCreateWithBytes "/System/Library/Frameworks/CoreFoundation.framework/Versions/A/CoreFoundation"

func fgo_gpu_objc_msgSend_trampoline()
func fgo_gpu_objc_getClass_trampoline()
func fgo_gpu_sel_registerName_trampoline()
func fgo_gpu_objc_autoreleasePoolPush_trampoline()
func fgo_gpu_objc_autoreleasePoolPop_trampoline()
func fgo_gpu_MTLCreateSystemDefaultDevice_trampoline()
func fgo_gpu_CGMainDisplayID_trampoline()
func fgo_gpu_CFStringCreateWithBytes_trampoline()

// syscalln is implemented in the runtime package (runtime/sys_darwin.go).
//
//go:noescape
func syscalln(fn uintptr, args ...uintptr) (r1, r2, err uintptr)

// ccall calls the C function whose trampoline is at fn. Pointers
// converted to uintptr in the call's arguments stay alive, and in place,
// for the call.
//
//go:uintptrescapes
func ccall(fn uintptr, args ...uintptr) uintptr {
	r1, _, _ := syscalln(fn, args...)
	return r1
}

func cstring(s string) []byte { return append([]byte(s), 0) }

var (
	selMu    sync.Mutex
	selCache = map[string]uintptr{}
)

func sel(name string) uintptr {
	selMu.Lock()
	defer selMu.Unlock()
	if s, ok := selCache[name]; ok {
		return s
	}
	b := cstring(name)
	s := ccall(abi.FuncPCABI0(fgo_gpu_sel_registerName_trampoline), uintptr(unsafe.Pointer(&b[0])))
	selCache[name] = s
	return s
}

// msg sends the Objective-C message name to obj.
//
//go:uintptrescapes
func msg(obj uintptr, name string, args ...uintptr) uintptr {
	all := append([]uintptr{obj, sel(name)}, args...)
	r1, _, _ := syscalln(abi.FuncPCABI0(fgo_gpu_objc_msgSend_trampoline), all...)
	return r1
}

func nsString(s string) uintptr {
	b := cstring(s)
	const utf8 = 0x08000100
	return ccall(abi.FuncPCABI0(fgo_gpu_CFStringCreateWithBytes_trampoline), 0, uintptr(unsafe.Pointer(&b[0])), uintptr(len(s)), utf8, 0)
}

func goString(p uintptr) string {
	if p == 0 {
		return ""
	}
	var b []byte
	for i := uintptr(0); ; i++ {
		c := *(*byte)(unsafe.Pointer(p + i))
		if c == 0 {
			return string(b)
		}
		b = append(b, c)
	}
}

func nsError(e uintptr) error {
	if e == 0 {
		return errors.New("unknown error")
	}
	return errors.New(goString(msg(msg(e, "localizedDescription"), "UTF8String")))
}

// autoreleasePool pushes an autorelease pool and returns the function
// that pops it. Objects autoreleased with no pool go to the thread's
// implicit pool, which is only drained when the thread exits, and Go
// never exits its threads, so every path that makes Objective-C calls
// that may autorelease must hold a pool. A pool belongs to the thread
// that pushed it, and popping it on another thread crashes, so the
// goroutine stays locked to its thread until the pool is popped. Use it
// as defer autoreleasePool()().
func autoreleasePool() (pop func()) {
	runtime.LockOSThread()
	pool := ccall(abi.FuncPCABI0(fgo_gpu_objc_autoreleasePoolPush_trampoline))
	return func() {
		ccall(abi.FuncPCABI0(fgo_gpu_objc_autoreleasePoolPop_trampoline), pool)
		runtime.UnlockOSThread()
	}
}

// class returns the Objective-C class name.
func class(name string) uintptr {
	b := cstring(name)
	return ccall(abi.FuncPCABI0(fgo_gpu_objc_getClass_trampoline), uintptr(unsafe.Pointer(&b[0])))
}

type metalDevice struct {
	dev, queue uintptr
	mu         sync.Mutex
	pipelines  map[*program]uintptr
	renders    map[renderKey]uintptr
	depths     map[Compare]uintptr // depth stencil states; key+8 when writing
}

// renderKey identifies a Metal render pipeline state: a Pipeline drawing
// with or without a depth attachment, and with a blend mode.
type renderKey struct {
	p     *Pipeline
	depth bool
	blend BlendMode
}

var (
	metalOnce sync.Once
	metalDev  *Device
	metalErr  error
)

// Metal returns the system's default Metal device.
func Metal() (*Device, error) {
	metalOnce.Do(func() {
		defer autoreleasePool()()
		_ = abi.FuncPCABI0(fgo_gpu_CGMainDisplayID_trampoline) // links CoreGraphics, which headless Metal needs
		dev := ccall(abi.FuncPCABI0(fgo_gpu_MTLCreateSystemDefaultDevice_trampoline))
		if dev == 0 {
			metalErr = errors.New("gpu: no Metal device")
			return
		}
		m := &metalDevice{dev: dev, queue: msg(dev, "newCommandQueue"), pipelines: map[*program]uintptr{}, renders: map[renderKey]uintptr{}, depths: map[Compare]uintptr{}}
		name := goString(msg(msg(dev, "name"), "UTF8String"))
		metalDev = &Device{name: "metal: " + name, run: m.run, compile: m.compile, draw: m.draw, textures: true}
	})
	return metalDev, metalErr
}

// function compiles p's MSL and returns its entry point function, which
// the caller must release. The caller must hold an autorelease pool:
// the compile error is autoreleased.
func (m *metalDevice) function(p *program) (uintptr, error) {
	src := nsString(p.fields["msl"])
	defer msg(src, "release")
	var errp uintptr
	lib := msg(m.dev, "newLibraryWithSource:options:error:", src, 0, uintptr(unsafe.Pointer(&errp)))
	if lib == 0 {
		return 0, errors.New("gpu: compiling " + p.name + " for Metal: " + nsError(errp).Error())
	}
	defer msg(lib, "release") // the function keeps its library alive
	entry := nsString(p.entry)
	defer msg(entry, "release")
	fn := msg(lib, "newFunctionWithName:", entry)
	if fn == 0 {
		return 0, errors.New("gpu: no Metal function " + p.entry)
	}
	return fn, nil
}

func (m *metalDevice) compile(p *program) error {
	defer autoreleasePool()()
	fn, err := m.function(p)
	if err == nil {
		msg(fn, "release")
	}
	return err
}

func (m *metalDevice) pipeline(p *program) (uintptr, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ps, ok := m.pipelines[p]; ok {
		return ps, nil
	}
	defer autoreleasePool()()
	fn, err := m.function(p)
	if err != nil {
		return 0, err
	}
	var errp uintptr
	ps := msg(m.dev, "newComputePipelineStateWithFunction:error:", fn, uintptr(unsafe.Pointer(&errp)))
	msg(fn, "release")
	if ps == 0 {
		return 0, errors.New("gpu: creating the Metal pipeline for " + p.name + ": " + nsError(errp).Error())
	}
	m.pipelines[p] = ps
	return ps, nil
}

func (m *metalDevice) run(p *program, groups Size, args []arg, call func()) error {
	defer autoreleasePool()()

	ps, err := m.pipeline(p)
	if err != nil {
		return err
	}

	cb := msg(m.queue, "commandBuffer")
	enc := msg(cb, "computeCommandEncoder")
	msg(enc, "setComputePipelineState:", ps)

	block := make([]byte, max(p.params, 16))
	type copyBack struct {
		buf uintptr
		dst unsafe.Pointer
		n   int
	}
	var backs []copyBack
	var release []uintptr
	defer func() {
		for _, r := range release {
			msg(r, "release")
		}
	}()
	nbuf := 0
	for i, l := range p.args {
		a := args[i]
		switch l.kind {
		case 't':
			tex := (*Texture2D)(a.p).tex
			if tex == nil {
				return errors.New("gpu: parameter " + strconv.Itoa(i) + " of " + p.name + " needs a texture made by NewTexture2D")
			}
			mt, err := m.texture(tex.w, tex.h, tex.pix, mtlTextureUsageShaderRead)
			if err != nil {
				return err
			}
			release = append(release, mt)
			msg(enc, "setTexture:atIndex:", mt, uintptr(l.slot))
			continue
		case 'm':
			ss, err := m.samplerState(*(*Sampler)(a.p))
			if err != nil {
				return err
			}
			release = append(release, ss)
			msg(enc, "setSamplerState:atIndex:", ss, uintptr(l.slot))
			continue
		}
		if l.buffer {
			h := (*sliceHeader)(a.p)
			n := h.len * l.elemSize
			var mb uintptr
			if n == 0 {
				mb = msg(m.dev, "newBufferWithLength:options:", 16, 0)
			} else {
				mb = msg(m.dev, "newBufferWithBytes:length:options:", uintptr(h.data), uintptr(n), 0)
			}
			if mb == 0 {
				return errors.New("gpu: cannot allocate a Metal buffer")
			}
			release = append(release, mb)
			msg(enc, "setBuffer:offset:atIndex:", mb, 0, uintptr(l.binding))
			if n > 0 {
				backs = append(backs, copyBack{mb, h.data, n})
			}
			if 4*nbuf+4 <= len(block) {
				*(*uint32)(unsafe.Pointer(&block[4*nbuf])) = uint32(h.len)
			}
			nbuf++
			continue
		}
		src := unsafe.Slice((*byte)(a.p), a.size)
		for _, s := range l.segs {
			copy(block[s[1]:s[1]+s[2]], src[s[0]:s[0]+s[2]])
		}
	}
	if p.params > 0 {
		msg(enc, "setBytes:length:atIndex:", uintptr(unsafe.Pointer(&block[0])), uintptr(p.params), uintptr(p.paramsAt))
	}
	// MTLSize arguments are larger than 16 bytes, so arm64 passes them by
	// reference.
	grid := &[3]uint64{uint64(groups.X), uint64(groups.Y), uint64(groups.Z)}
	wg := &[3]uint64{uint64(p.workgroup[0]), uint64(p.workgroup[1]), uint64(p.workgroup[2])}
	msg(enc, "dispatchThreadgroups:threadsPerThreadgroup:", uintptr(unsafe.Pointer(grid)), uintptr(unsafe.Pointer(wg)))
	msg(enc, "endEncoding")
	msg(cb, "commit")
	msg(cb, "waitUntilCompleted")
	if e := msg(cb, "error"); e != 0 {
		return errors.New("gpu: running " + p.name + " on Metal: " + nsError(e).Error())
	}
	for _, b := range backs {
		contents := msg(b.buf, "contents")
		copy(unsafe.Slice((*byte)(b.dst), b.n), unsafe.Slice((*byte)(unsafe.Pointer(contents)), b.n))
	}
	return nil
}
