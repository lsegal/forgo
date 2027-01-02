// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build (linux && cgo) || windows

package gpu

import (
	"errors"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"unsafe"
)

// The CUDA device runs kernels' PTX through the CUDA driver API, which it
// loads at run time (libcuda.so.1, nvcuda.dll), so a program that never
// asks for CUDA does not need a driver installed. cLibrary, cSymbol and
// cCall, in ccall_linux.go and ccall_windows.go, load the driver and call
// it, as for Vulkan.

const (
	cuSuccess          = 0
	cuErrorNoDevice    = 100
	cuJITErrorLog      = 5 // CU_JIT_ERROR_LOG_BUFFER
	cuJITErrorLogSize  = 6 // CU_JIT_ERROR_LOG_BUFFER_SIZE_BYTES
	cuAttrMaxBlockDimX = 2 // then Y and Z
	cuAttrMaxGridDimX  = 5 // then Y and Z
	cuAttrMaxThreads   = 1 // CU_DEVICE_ATTRIBUTE_MAX_THREADS_PER_BLOCK
	cuDriverPTX70      = 11000

	cuADFormatUint8       = 0x01 // CU_AD_FORMAT_UNSIGNED_INT8
	cuMemoryTypeHost      = 1
	cuMemoryTypeArray     = 3
	cuResourceTypeArray   = 0
	cuAddressWrap         = 0
	cuAddressClamp        = 1
	cuAddressMirror       = 2
	cuAddressBorder       = 3
	cuFilterPoint         = 0
	cuFilterLinear        = 1
	cuTexNormalizedCoords = 0x02 // CU_TRSF_NORMALIZED_COORDINATES
	cuArrayDescriptorSize = 24   // CUDA_ARRAY_DESCRIPTOR
	cuMemcpy2DSize        = 128  // CUDA_MEMCPY2D
	cuResourceDescSize    = 144  // CUDA_RESOURCE_DESC
	cuTextureDescSize     = 104  // CUDA_TEXTURE_DESC
)

type cuFuncs struct {
	init, driverGetVersion, deviceGetCount, deviceGet, deviceGetName,
	deviceGetAttribute, primaryCtxRetain, ctxPushCurrent, ctxPopCurrent,
	ctxSynchronize, moduleLoadDataEx, moduleGetFunction, memAlloc, memFree,
	memcpyHtoD, memcpyDtoH, launchKernel, getErrorName,
	arrayCreate, arrayDestroy, memcpy2D, texObjectCreate, texObjectDestroy uintptr
}

type cudaDevice struct {
	f        cuFuncs
	ctx      uintptr
	maxBlock [3]uint32
	maxGrid  [3]uint32
	maxInvoc uint32

	mu    sync.Mutex // guards funcs and serializes launches
	funcs map[*program]uintptr
}

var (
	cudaOnce sync.Once
	cudaDev  *Device
	cudaErr  error
)

// CUDA returns a CUDA device: the first device the CUDA driver reports.
// It runs kernels from their PTX (see Source), which the driver compiles
// for the device, so the device must support compute capability 5.2 and
// the driver PTX ISA 7.0 (CUDA 11). It loads the driver (libcuda.so.1 on
// Linux, nvcuda.dll on Windows) the first time it is called, and returns
// an error if there is no driver or no device. On Linux it needs cgo,
// because the driver runs as C code inside the process.
func CUDA() (*Device, error) {
	cudaOnce.Do(func() {
		cudaDev, cudaErr = openCUDA()
	})
	return cudaDev, cudaErr
}

// cuResult is the CUresult a driver function returned in r.
func cuResult(r uintptr) int32 { return int32(uint32(r)) }

func (c *cudaDevice) fail(what string, r uintptr) error {
	msg := "gpu: CUDA " + what + " failed: CUresult " + strconv.Itoa(int(cuResult(r)))
	if c.f.getErrorName != 0 {
		var name uintptr
		if cCall(c.f.getErrorName, r, uintptr(unsafe.Pointer(&name))) == cuSuccess && name != 0 {
			msg += " (" + cString(name, 256) + ")"
		}
	}
	return errors.New(msg)
}

// cString returns the NUL-terminated C string at p, at most n bytes long.
func cString(p uintptr, n int) string {
	b := unsafe.Slice((*byte)(unsafe.Pointer(p)), n)
	if i := slices.Index(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

func openCUDA() (*Device, error) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		return nil, errors.New("gpu: CUDA is only supported on 64-bit platforms")
	}
	libs := []string{"libcuda.so.1", "libcuda.so"}
	if runtime.GOOS == "windows" {
		libs = []string{"nvcuda.dll"}
	}
	lib, err := cLibrary(libs...)
	if err != nil {
		return nil, errors.New("gpu: cannot load the CUDA driver: " + err.Error())
	}
	c := &cudaDevice{funcs: map[*program]uintptr{}}
	f := &c.f
	for _, e := range []struct {
		p    *uintptr
		name string
	}{
		{&f.init, "cuInit"},
		{&f.driverGetVersion, "cuDriverGetVersion"},
		{&f.deviceGetCount, "cuDeviceGetCount"},
		{&f.deviceGet, "cuDeviceGet"},
		{&f.deviceGetName, "cuDeviceGetName"},
		{&f.deviceGetAttribute, "cuDeviceGetAttribute"},
		{&f.primaryCtxRetain, "cuDevicePrimaryCtxRetain"},
		{&f.ctxPushCurrent, "cuCtxPushCurrent_v2"},
		{&f.ctxPopCurrent, "cuCtxPopCurrent_v2"},
		{&f.ctxSynchronize, "cuCtxSynchronize"},
		{&f.moduleLoadDataEx, "cuModuleLoadDataEx"},
		{&f.moduleGetFunction, "cuModuleGetFunction"},
		{&f.memAlloc, "cuMemAlloc_v2"},
		{&f.memFree, "cuMemFree_v2"},
		{&f.memcpyHtoD, "cuMemcpyHtoD_v2"},
		{&f.memcpyDtoH, "cuMemcpyDtoH_v2"},
		{&f.launchKernel, "cuLaunchKernel"},
		{&f.getErrorName, "cuGetErrorName"},
		{&f.arrayCreate, "cuArrayCreate_v2"},
		{&f.arrayDestroy, "cuArrayDestroy"},
		{&f.memcpy2D, "cuMemcpy2D_v2"},
		{&f.texObjectCreate, "cuTexObjectCreate"},
		{&f.texObjectDestroy, "cuTexObjectDestroy"},
	} {
		if *e.p = cSymbol(lib, e.name); *e.p == 0 {
			return nil, errors.New("gpu: no " + e.name + " in the CUDA driver")
		}
	}

	var m cmem
	defer m.free()
	if r := cCall(f.init, 0); cuResult(r) != cuSuccess {
		if cuResult(r) == cuErrorNoDevice {
			return nil, errors.New("gpu: no CUDA device")
		}
		return nil, c.fail("cuInit", r)
	}
	n := (*int32)(m.alloc(4))
	if r := cCall(f.driverGetVersion, uintptr(unsafe.Pointer(n))); cuResult(r) != cuSuccess {
		return nil, c.fail("cuDriverGetVersion", r)
	}
	if *n < cuDriverPTX70 {
		return nil, errors.New("gpu: the CUDA driver (version " + strconv.Itoa(int(*n)) + ") does not support PTX ISA 7.0, which needs CUDA 11")
	}
	if r := cCall(f.deviceGetCount, uintptr(unsafe.Pointer(n))); cuResult(r) != cuSuccess {
		return nil, c.fail("cuDeviceGetCount", r)
	}
	if *n == 0 {
		return nil, errors.New("gpu: no CUDA device")
	}
	if r := cCall(f.deviceGet, uintptr(unsafe.Pointer(n)), 0); cuResult(r) != cuSuccess {
		return nil, c.fail("cuDeviceGet", r)
	}
	dev := uintptr(*n)
	name := m.alloc(256)
	if r := cCall(f.deviceGetName, uintptr(name), 255, dev); cuResult(r) != cuSuccess {
		return nil, c.fail("cuDeviceGetName", r)
	}
	attr := func(a int) (uint32, error) {
		if r := cCall(f.deviceGetAttribute, uintptr(unsafe.Pointer(n)), uintptr(a), dev); cuResult(r) != cuSuccess {
			return 0, c.fail("cuDeviceGetAttribute", r)
		}
		return uint32(*n), nil
	}
	for d := range 3 {
		if c.maxBlock[d], err = attr(cuAttrMaxBlockDimX + d); err != nil {
			return nil, err
		}
		if c.maxGrid[d], err = attr(cuAttrMaxGridDimX + d); err != nil {
			return nil, err
		}
	}
	if c.maxInvoc, err = attr(cuAttrMaxThreads); err != nil {
		return nil, err
	}
	ctx := (*uintptr)(m.alloc(8))
	if r := cCall(f.primaryCtxRetain, uintptr(unsafe.Pointer(ctx)), dev); cuResult(r) != cuSuccess {
		return nil, c.fail("cuDevicePrimaryCtxRetain", r)
	}
	c.ctx = *ctx
	return &Device{name: "cuda: " + cString(uintptr(name), 256), run: c.run, textures: true}, nil
}

// function returns p's kernel function, loading its module the first
// time. c.mu is held and c's context is current.
func (c *cudaDevice) function(p *program) (uintptr, error) {
	if fn := c.funcs[p]; fn != 0 {
		return fn, nil
	}
	src := p.fields["ptx"]
	if src == "" {
		return 0, errors.New("gpu: no PTX for " + p.name)
	}
	var m cmem
	defer m.free()
	const logSize = 4096
	log := m.alloc(logSize)
	opts := m.alloc(8)
	put32(opts, 0, cuJITErrorLog)
	put32(opts, 4, cuJITErrorLogSize)
	vals := m.alloc(16)
	putp(vals, 0, log)
	put64(vals, 8, logSize)
	mod := (*uintptr)(m.alloc(8))
	if r := cCall(c.f.moduleLoadDataEx, uintptr(unsafe.Pointer(mod)), uintptr(m.cstr(src)), 2, uintptr(opts), uintptr(vals)); cuResult(r) != cuSuccess {
		err := c.fail("loading the PTX of "+p.name+" (cuModuleLoadDataEx)", r)
		if s := cString(uintptr(log), logSize); s != "" {
			err = errors.New(err.Error() + ": " + s)
		}
		return 0, err
	}
	fn := (*uintptr)(m.alloc(8))
	if r := cCall(c.f.moduleGetFunction, uintptr(unsafe.Pointer(fn)), *mod, uintptr(m.cstr(p.entry))); cuResult(r) != cuSuccess {
		return 0, c.fail("cuModuleGetFunction", r)
	}
	c.funcs[p] = *fn
	return *fn, nil
}

func (c *cudaDevice) run(p *program, groups Size, args []arg, call func()) error {
	wg := p.workgroup
	if wg[0] > c.maxBlock[0] || wg[1] > c.maxBlock[1] || wg[2] > c.maxBlock[2] || wg[0]*wg[1]*wg[2] > c.maxInvoc {
		return errors.New("gpu: " + p.name + "'s workgroup is larger than this CUDA device supports")
	}
	if groups.X > c.maxGrid[0] || groups.Y > c.maxGrid[1] || groups.Z > c.maxGrid[2] {
		return errors.New("gpu: launching " + p.name + " needs more workgroups than this CUDA device supports")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// A context is current on an OS thread, so keep this goroutine on
	// one while the device's context is pushed.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	f := &c.f
	if r := cCall(f.ctxPushCurrent, c.ctx); cuResult(r) != cuSuccess {
		return c.fail("cuCtxPushCurrent", r)
	}
	defer cCall(f.ctxPopCurrent, 0)
	fn, err := c.function(p)
	if err != nil {
		return err
	}
	var m cmem
	defer m.free()

	// One device allocation per Buffer argument, in binding order, then
	// the parameter block by value.
	type binding struct {
		at   int
		dptr uintptr
		host unsafe.Pointer // the host slice's elements
		n    int            // its size in bytes
	}
	var binds []binding
	defer func() {
		for _, b := range binds {
			cCall(f.memFree, b.dptr)
		}
	}()
	block := make([]byte, max(p.params, 16))
	nbuf := 0
	dp := (*uintptr)(m.alloc(8))
	for i, l := range p.args {
		a := args[i]
		if l.buffer {
			h := (*sliceHeader)(a.p)
			n := h.len * l.elemSize
			if r := cCall(f.memAlloc, uintptr(unsafe.Pointer(dp)), uintptr(max(n, 16))); cuResult(r) != cuSuccess {
				return c.fail("cuMemAlloc", r)
			}
			binds = append(binds, binding{l.binding, *dp, h.data, n})
			if n > 0 {
				// Copy through memory that stays in place for the call.
				tmp := m.alloc(n)
				copy(unsafe.Slice((*byte)(tmp), n), unsafe.Slice((*byte)(h.data), n))
				if r := cCall(f.memcpyHtoD, *dp, uintptr(tmp), uintptr(n)); cuResult(r) != cuSuccess {
					return c.fail("cuMemcpyHtoD", r)
				}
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
	slices.SortFunc(binds, func(a, b binding) int { return a.at - b.at })

	// Then the texture objects the PTX takes.
	var arrays, objs []uintptr
	defer func() {
		for _, o := range objs {
			cCall(f.texObjectDestroy, o)
		}
		for _, a := range arrays {
			cCall(f.arrayDestroy, a)
		}
	}()
	if len(p.ptxTex) > 0 {
		texArg := map[int]*Texture2D{} // by binding
		sampArg := map[int]Sampler{}
		for i, l := range p.args {
			switch l.kind {
			case 't':
				texArg[l.binding] = (*Texture2D)(args[i].p)
			case 'm':
				sampArg[l.binding] = *(*Sampler)(args[i].p)
			}
		}
		made := map[int]uintptr{} // each texture's array, by binding
		for _, o := range p.ptxTex {
			arr, ok := made[o[0]]
			if !ok {
				t := texArg[o[0]]
				if t == nil || t.tex == nil {
					return errors.New("gpu: " + p.name + " needs a texture made by NewTexture2D for each Texture2D parameter")
				}
				var err error
				if arr, err = c.array(&m, t.tex); err != nil {
					return err
				}
				arrays = append(arrays, arr)
				made[o[0]] = arr
			}
			obj, err := c.texObject(&m, arr, sampArg[o[1]], o[1] < 0)
			if err != nil {
				return err
			}
			objs = append(objs, obj)
		}
	}

	// kernelParams points at each entry point parameter's value.
	nparams := len(binds) + len(objs)
	if p.params > 0 {
		nparams++
	}
	kp := m.alloc(8 * max(nparams, 1))
	vals := m.alloc(8 * max(len(binds)+len(objs), 1))
	for i, b := range binds {
		put64(vals, uintptr(8*i), uint64(b.dptr))
		putp(kp, uintptr(8*i), unsafe.Add(vals, 8*i))
	}
	for j, o := range objs {
		i := len(binds) + j
		put64(vals, uintptr(8*i), uint64(o))
		putp(kp, uintptr(8*i), unsafe.Add(vals, 8*i))
	}
	if p.params > 0 {
		pb := m.alloc(p.params)
		copy(unsafe.Slice((*byte)(pb), p.params), block[:p.params])
		putp(kp, uintptr(8*(len(binds)+len(objs))), pb)
	}
	if r := cCall(f.launchKernel, fn, uintptr(groups.X), uintptr(groups.Y), uintptr(groups.Z), uintptr(wg[0]), uintptr(wg[1]), uintptr(wg[2]), 0, 0, uintptr(kp), 0); cuResult(r) != cuSuccess {
		return c.fail("launching "+p.name+" (cuLaunchKernel)", r)
	}
	if r := cCall(f.ctxSynchronize); cuResult(r) != cuSuccess {
		return c.fail("running "+p.name+" (cuCtxSynchronize)", r)
	}
	for _, b := range binds {
		if b.n == 0 {
			continue
		}
		tmp := m.alloc(b.n)
		if r := cCall(f.memcpyDtoH, uintptr(tmp), b.dptr, uintptr(b.n)); cuResult(r) != cuSuccess {
			return c.fail("cuMemcpyDtoH", r)
		}
		copy(unsafe.Slice((*byte)(b.host), b.n), unsafe.Slice((*byte)(tmp), b.n))
	}
	return nil
}

// array creates a CUDA array holding the texels of t, four 8-bit
// channels each. c.mu is held and c's context is current.
func (c *cudaDevice) array(m *cmem, t *texture) (uintptr, error) {
	desc := m.alloc(cuArrayDescriptorSize)
	put64(desc, 0, uint64(t.w))      // Width
	put64(desc, 8, uint64(t.h))      // Height
	put32(desc, 16, cuADFormatUint8) // Format
	put32(desc, 20, 4)               // NumChannels
	arr := (*uintptr)(m.alloc(8))
	if r := cCall(c.f.arrayCreate, uintptr(unsafe.Pointer(arr)), uintptr(desc)); cuResult(r) != cuSuccess {
		return 0, c.fail("creating a texture (cuArrayCreate)", r)
	}
	row := 4 * t.w
	pix := m.alloc(row * t.h)
	copy(unsafe.Slice((*byte)(pix), row*t.h), t.pix)
	cp := m.alloc(cuMemcpy2DSize)
	put32(cp, 16, cuMemoryTypeHost)  // srcMemoryType
	putp(cp, 24, pix)                // srcHost
	put64(cp, 48, uint64(row))       // srcPitch
	put32(cp, 72, cuMemoryTypeArray) // dstMemoryType
	put64(cp, 96, uint64(*arr))      // dstArray
	put64(cp, 112, uint64(row))      // WidthInBytes
	put64(cp, 120, uint64(t.h))      // Height
	if r := cCall(c.f.memcpy2D, uintptr(cp)); cuResult(r) != cuSuccess {
		cCall(c.f.arrayDestroy, *arr)
		return 0, c.fail("uploading a texture (cuMemcpy2D)", r)
	}
	return *arr, nil
}

// texObject creates a texture object reading the CUDA array arr with
// the state of s, or, when texel is set, with point filtering at
// unnormalized coordinates and a zero border, for Load and TextureSize.
// c.mu is held and c's context is current.
func (c *cudaDevice) texObject(m *cmem, arr uintptr, s Sampler, texel bool) (uintptr, error) {
	res := m.alloc(cuResourceDescSize)
	put32(res, 0, cuResourceTypeArray) // resType
	put64(res, 8, uint64(arr))         // res.array.hArray
	tex := m.alloc(cuTextureDescSize)
	addr, filter, flags := uint32(cuAddressBorder), uint32(cuFilterPoint), uint32(0)
	if !texel {
		addr = map[AddressMode]uint32{ClampToEdge: cuAddressClamp, Repeat: cuAddressWrap, MirrorRepeat: cuAddressMirror}[s.Address]
		if s.Filter == Linear {
			filter = cuFilterLinear
		}
		flags = cuTexNormalizedCoords
	}
	for d := range 3 {
		put32(tex, uintptr(4*d), addr) // addressMode
	}
	put32(tex, 12, filter) // filterMode
	put32(tex, 16, flags)  // flags; 8-bit texels read as floats in [0, 1]
	obj := (*uint64)(m.alloc(8))
	if r := cCall(c.f.texObjectCreate, uintptr(unsafe.Pointer(obj)), uintptr(res), uintptr(tex), 0); cuResult(r) != cuSuccess {
		return 0, c.fail("creating a texture object (cuTexObjectCreate)", r)
	}
	return uintptr(*obj), nil
}
