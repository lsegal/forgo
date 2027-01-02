// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build js && wasm

package gpu

import (
	"errors"
	"strconv"
	"sync"
	"syscall/js"
	"unsafe"
)

// The WebGPU device drives navigator.gpu through syscall/js. WebGPU is
// asynchronous: requestAdapter, requestDevice, popErrorScope and
// GPUBuffer.mapAsync return promises. awaitJS blocks the calling
// goroutine on a channel until the promise settles. While every
// goroutine is blocked, the Go scheduler yields to the JavaScript event
// loop, which settles the promise and resumes the goroutine. That only
// works from a goroutine the event loop is not waiting on, so a launch
// must not run synchronously inside a js.FuncOf callback (see WebGPU).

// WebGPU usage and visibility flags, from the WebGPU specification.
const (
	wgpuBufferMapRead  = 0x0001
	wgpuBufferCopySrc  = 0x0004
	wgpuBufferCopyDst  = 0x0008
	wgpuBufferStorage  = 0x0080
	wgpuMapModeRead    = 0x0001
	wgpuShaderCompute  = 0x4
	wgpuCopyAlignment  = 4
	wgpuParamAlignment = 16
)

var (
	webgpuOnce sync.Once
	webgpuDev  *Device
	webgpuErr  error
)

// WebGPU returns a device that runs kernels and draws with WebGPU,
// through the browser's navigator.gpu. It is only supported on js/wasm,
// and returns an error when the JavaScript host has no WebGPU or no
// adapter. It runs a kernel's WGSL code (Source(k, WGSL)), binding its
// buffers, textures and samplers in order and then the read-only
// parameter block in bind group 0.
//
// WebGPU is asynchronous, and a launch or a draw on this device waits
// for the browser to finish it. The waiting goroutine lets the
// JavaScript event loop run, but a js.FuncOf callback blocks the event
// loop until it returns, so launching or drawing from inside one
// deadlocks. Launch from main, or from a goroutine the callback starts,
// instead. WebGPU itself must be called the same way the first time,
// because it waits for the browser to hand out the adapter and the
// device.
func WebGPU() (*Device, error) {
	webgpuOnce.Do(func() {
		webgpuDev, webgpuErr = openWebGPU()
	})
	return webgpuDev, webgpuErr
}

type webgpuDevice struct {
	mu        sync.Mutex
	dev       js.Value
	queue     js.Value
	maxSize   [3]uint32
	maxInvoc  uint32
	maxCount  uint32
	maxBuffer float64
	pipelines map[*program]*wgpuPipeline
	renders   map[wgpuRenderKey]*wgpuRender
	depthLoad *wgpuRender // the pipeline that loads a Target's depth buffer
}

type wgpuPipeline struct {
	layout   js.Value // GPUBindGroupLayout
	pipeline js.Value // GPUComputePipeline
}

// awaitJS waits for the promise p and returns its value, or its
// rejection as an error.
func awaitJS(p js.Value) (js.Value, error) {
	type result struct {
		v   js.Value
		err error
	}
	ch := make(chan result, 1)
	then := js.FuncOf(func(this js.Value, args []js.Value) any {
		v := js.Undefined()
		if len(args) > 0 {
			v = args[0]
		}
		ch <- result{v: v}
		return nil
	})
	defer then.Release()
	catch := js.FuncOf(func(this js.Value, args []js.Value) any {
		msg := "promise rejected"
		if len(args) > 0 {
			msg = jsMessage(args[0])
		}
		ch <- result{err: errors.New(msg)}
		return nil
	})
	defer catch.Release()
	p.Call("then", then, catch)
	r := <-ch
	return r.v, r.err
}

// jsMessage returns the message of a JavaScript error or GPUError.
func jsMessage(v js.Value) string {
	if v.Type() == js.TypeObject {
		if m := v.Get("message"); m.Type() == js.TypeString {
			return m.String()
		}
	}
	return v.Call("toString").String()
}

func openWebGPU() (dev *Device, err error) {
	defer func() {
		// syscall/js panics with a *js.Error when a JavaScript call throws.
		if r := recover(); r != nil {
			dev, err = nil, errors.New("gpu: WebGPU: "+panicMessage(r))
		}
	}()
	nav := js.Global().Get("navigator")
	if nav.Type() != js.TypeObject {
		return nil, errors.New("gpu: WebGPU is unavailable: there is no navigator")
	}
	g := nav.Get("gpu")
	if g.Type() != js.TypeObject {
		return nil, errors.New("gpu: WebGPU is unavailable: navigator.gpu is not defined")
	}
	opts := js.Global().Get("Object").New()
	opts.Set("powerPreference", "high-performance")
	adapter, err := awaitJS(g.Call("requestAdapter", opts))
	if err != nil {
		return nil, errors.New("gpu: WebGPU: requestAdapter: " + err.Error())
	}
	if adapter.Type() != js.TypeObject {
		return nil, errors.New("gpu: WebGPU is unavailable: no adapter")
	}

	// Ask for the adapter's own compute limits rather than WebGPU's
	// defaults, which allow only 256 invocations per workgroup while
	// kernels may use up to 1024.
	al := adapter.Get("limits")
	limit := func(name string) float64 { return al.Get(name).Float() }
	req := js.Global().Get("Object").New()
	for _, name := range []string{
		"maxComputeWorkgroupSizeX", "maxComputeWorkgroupSizeY", "maxComputeWorkgroupSizeZ",
		"maxComputeInvocationsPerWorkgroup", "maxComputeWorkgroupsPerDimension",
		"maxComputeWorkgroupStorageSize", "maxStorageBuffersPerShaderStage",
		"maxStorageBufferBindingSize", "maxBufferSize",
	} {
		if al.Get(name).Type() == js.TypeNumber {
			req.Set(name, al.Get(name))
		}
	}
	desc := js.Global().Get("Object").New()
	desc.Set("requiredLimits", req)
	d, err := awaitJS(adapter.Call("requestDevice", desc))
	if err != nil {
		return nil, errors.New("gpu: WebGPU: requestDevice: " + err.Error())
	}
	w := &webgpuDevice{
		dev:       d,
		queue:     d.Get("queue"),
		maxSize:   [3]uint32{uint32(limit("maxComputeWorkgroupSizeX")), uint32(limit("maxComputeWorkgroupSizeY")), uint32(limit("maxComputeWorkgroupSizeZ"))},
		maxInvoc:  uint32(limit("maxComputeInvocationsPerWorkgroup")),
		maxCount:  uint32(limit("maxComputeWorkgroupsPerDimension")),
		maxBuffer: min(limit("maxStorageBufferBindingSize"), limit("maxBufferSize")),
		pipelines: map[*program]*wgpuPipeline{},
		renders:   map[wgpuRenderKey]*wgpuRender{},
	}
	name := "webgpu"
	if info := adapter.Get("info"); info.Type() == js.TypeObject {
		for _, k := range []string{"description", "device", "architecture", "vendor"} {
			if s := info.Get(k); s.Type() == js.TypeString && s.String() != "" {
				name = "webgpu (" + s.String() + ")"
				break
			}
		}
	}
	return &Device{name: name, run: w.run, compile: w.compile, draw: w.draw, textures: true}, nil
}

func panicMessage(r any) string {
	switch e := r.(type) {
	case error:
		return e.Error()
	case string:
		return e
	}
	return "unexpected panic"
}

// scoped runs f inside validation and out-of-memory error scopes and
// returns the first error either reports, or f's own error.
func (w *webgpuDevice) scoped(what string, f func() error) (err error) {
	w.dev.Call("pushErrorScope", "out-of-memory")
	w.dev.Call("pushErrorScope", "validation")
	defer func() {
		if r := recover(); r != nil {
			err = errors.New("gpu: WebGPU: " + what + ": " + panicMessage(r))
		}
		// Pop both scopes even when f failed, so they never leak.
		for range 2 {
			e, perr := awaitJS(w.dev.Call("popErrorScope"))
			if err != nil {
				continue
			}
			if perr != nil {
				err = errors.New("gpu: WebGPU: " + what + ": " + perr.Error())
			} else if e.Type() == js.TypeObject {
				err = errors.New("gpu: WebGPU: " + what + ": " + jsMessage(e))
			}
		}
	}()
	return f()
}

// shaderModule compiles the WGSL code of p and reports its compilation
// errors.
func (w *webgpuDevice) shaderModule(p *program) (js.Value, error) {
	desc := js.Global().Get("Object").New()
	desc.Set("label", p.name)
	desc.Set("code", p.fields[backendKeys[WGSL]])
	mod := w.dev.Call("createShaderModule", desc)
	info, err := awaitJS(mod.Call("getCompilationInfo"))
	if err != nil {
		return js.Value{}, errors.New("gpu: WebGPU: compiling " + p.name + ": " + err.Error())
	}
	msgs := info.Get("messages")
	for i := range msgs.Length() {
		m := msgs.Index(i)
		if m.Get("type").String() == "error" {
			return js.Value{}, errors.New("gpu: WebGPU: compiling " + p.name + ": line " + strconv.Itoa(m.Get("lineNum").Int()) + ": " + m.Get("message").String())
		}
	}
	return mod, nil
}

func (w *webgpuDevice) compile(p *program) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.scoped("compiling "+p.name, func() error {
		_, err := w.shaderModule(p)
		return err
	})
}

// pipeline returns the compute pipeline of the kernel p, creating it the
// first time. Its bind group layout is explicit rather than "auto", so
// that bindings the kernel never touches stay in it: every Buffer is a
// storage buffer, every Texture2D a float texture, every Sampler a
// filtering sampler, and the parameter block is a read-only storage
// buffer.
func (w *webgpuDevice) pipeline(p *program) (*wgpuPipeline, error) {
	if pl := w.pipelines[p]; pl != nil {
		return pl, nil
	}
	var pl *wgpuPipeline
	err := w.scoped("creating the pipeline of "+p.name, func() error {
		mod, err := w.shaderModule(p)
		if err != nil {
			return err
		}
		obj := func() js.Value { return js.Global().Get("Object").New() }
		entries := js.Global().Get("Array").New()
		entry := func(binding int, typ string) {
			b := obj()
			b.Set("type", typ)
			e := obj()
			e.Set("binding", binding)
			e.Set("visibility", wgpuShaderCompute)
			e.Set("buffer", b)
			entries.Call("push", e)
		}
		for _, l := range p.args {
			switch {
			case l.buffer:
				entry(l.binding, "storage")
			case l.kind == 't' || l.kind == 'm':
				e := obj()
				e.Set("binding", l.binding)
				e.Set("visibility", wgpuShaderCompute)
				textureLayoutEntry(e, l)
				entries.Call("push", e)
			}
		}
		if p.params > 0 {
			entry(p.paramsAt, "read-only-storage")
		}
		bgl := obj()
		bgl.Set("label", p.name)
		bgl.Set("entries", entries)
		layout := w.dev.Call("createBindGroupLayout", bgl)
		pld := obj()
		pld.Set("label", p.name)
		pld.Set("bindGroupLayouts", js.Global().Get("Array").New(layout))
		compute := obj()
		compute.Set("module", mod)
		compute.Set("entryPoint", p.entry)
		cpd := obj()
		cpd.Set("label", p.name)
		cpd.Set("layout", w.dev.Call("createPipelineLayout", pld))
		cpd.Set("compute", compute)
		pipe, err := awaitJS(w.dev.Call("createComputePipelineAsync", cpd))
		if err != nil {
			return err
		}
		pl = &wgpuPipeline{layout: layout, pipeline: pipe}
		return nil
	})
	if err != nil {
		return nil, err
	}
	w.pipelines[p] = pl
	return pl, nil
}

// alignUp rounds n up to a multiple of a, and to at least a, because
// WebGPU copies sizes in multiples of 4 bytes and cannot bind an empty
// buffer.
func alignUp(n, a int) int {
	return max((n+a-1)/a*a, a)
}

func (w *webgpuDevice) run(p *program, groups Size, args []arg, call func()) error {
	wg := p.workgroup
	if wg[0] > w.maxSize[0] || wg[1] > w.maxSize[1] || wg[2] > w.maxSize[2] || wg[0]*wg[1]*wg[2] > w.maxInvoc {
		return errors.New("gpu: " + p.name + "'s workgroup is larger than this WebGPU device supports")
	}
	if groups.X > w.maxCount || groups.Y > w.maxCount || groups.Z > w.maxCount {
		return errors.New("gpu: launching " + p.name + " needs more workgroups than this WebGPU device supports")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	pl, err := w.pipeline(p)
	if err != nil {
		return err
	}

	// One storage buffer per Buffer argument, plus the parameter block.
	type binding struct {
		at   int
		buf  js.Value
		dst  unsafe.Pointer // the host slice to copy results back to
		n    int            // its size in bytes
		size int            // the GPU buffer's size
	}
	var (
		binds    []binding
		textures []js.Value
	)
	defer func() {
		for _, b := range binds {
			b.buf.Call("destroy")
		}
		for _, t := range textures {
			t.Call("destroy")
		}
	}()
	var readback js.Value
	defer func() {
		if !readback.IsUndefined() {
			readback.Call("destroy")
		}
	}()
	return w.scoped("running "+p.name, func() error {
		newBuffer := func(size, usage int) js.Value {
			d := js.Global().Get("Object").New()
			d.Set("size", size)
			d.Set("usage", usage)
			return w.dev.Call("createBuffer", d)
		}
		upload := func(buf js.Value, data []byte) {
			if len(data) == 0 {
				return
			}
			u8 := js.Global().Get("Uint8Array").New(len(data))
			js.CopyBytesToJS(u8, data)
			w.queue.Call("writeBuffer", buf, 0, u8)
		}
		block := make([]byte, alignUp(max(p.params, 16), wgpuParamAlignment))
		nbuf, total := 0, 0
		entries := js.Global().Get("Array").New()
		entry := func(at int, res js.Value) {
			e := js.Global().Get("Object").New()
			e.Set("binding", at)
			e.Set("resource", res)
			entries.Call("push", e)
		}
		for i, l := range p.args {
			a := args[i]
			switch l.kind {
			case 't':
				tex := (*Texture2D)(a.p).tex
				if tex == nil {
					return errors.New("parameter " + strconv.Itoa(i) + " of " + p.name + " needs a texture made by NewTexture2D")
				}
				t := w.newTexture(tex.w, tex.h, 1, "2d", wgpuTextureBinding, tex.pix)
				textures = append(textures, t)
				entry(l.binding, t.Call("createView"))
				continue
			case 'm':
				entry(l.binding, w.newSampler(*(*Sampler)(a.p), false))
				continue
			}
			if l.buffer {
				h := (*sliceHeader)(a.p)
				n := h.len * l.elemSize
				size := alignUp(n, wgpuCopyAlignment)
				if float64(size) > w.maxBuffer {
					return errors.New("a buffer of " + strconv.Itoa(n) + " bytes is larger than this WebGPU device supports")
				}
				buf := newBuffer(size, wgpuBufferStorage|wgpuBufferCopySrc|wgpuBufferCopyDst)
				binds = append(binds, binding{l.binding, buf, h.data, n, size})
				// writeBuffer copies whole 4-byte words, so pad the
				// last one.
				data := unsafe.Slice((*byte)(h.data), n)
				if n%wgpuCopyAlignment != 0 {
					data = append(make([]byte, 0, size), data...)[:size]
				}
				upload(buf, data)
				total += size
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
			buf := newBuffer(len(block), wgpuBufferStorage|wgpuBufferCopyDst)
			upload(buf, block)
			binds = append(binds, binding{at: p.paramsAt, buf: buf})
		}

		enc := w.dev.Call("createCommandEncoder")
		pass := enc.Call("beginComputePass")
		pass.Call("setPipeline", pl.pipeline)
		for _, b := range binds {
			res := js.Global().Get("Object").New()
			res.Set("buffer", b.buf)
			entry(b.at, res)
		}
		if entries.Length() > 0 {
			bgd := js.Global().Get("Object").New()
			bgd.Set("layout", pl.layout)
			bgd.Set("entries", entries)
			pass.Call("setBindGroup", 0, w.dev.Call("createBindGroup", bgd))
		}
		pass.Call("dispatchWorkgroups", groups.X, groups.Y, groups.Z)
		pass.Call("end")

		// Copy every Buffer into one mappable buffer and read it back.
		if total > 0 {
			readback = newBuffer(total, wgpuBufferMapRead|wgpuBufferCopyDst)
			off := 0
			for _, b := range binds {
				if b.size > 0 {
					enc.Call("copyBufferToBuffer", b.buf, 0, readback, off, b.size)
					off += b.size
				}
			}
		}
		w.queue.Call("submit", js.Global().Get("Array").New(enc.Call("finish")))
		if total == 0 {
			_, err := awaitJS(w.queue.Call("onSubmittedWorkDone"))
			return err
		}
		if _, err := awaitJS(readback.Call("mapAsync", wgpuMapModeRead)); err != nil {
			return err
		}
		mapped := js.Global().Get("Uint8Array").New(readback.Call("getMappedRange"))
		off := 0
		for _, b := range binds {
			if b.size == 0 {
				continue
			}
			if b.n > 0 {
				js.CopyBytesToGo(unsafe.Slice((*byte)(b.dst), b.n), mapped.Call("subarray", off, off+b.n))
			}
			off += b.size
		}
		readback.Call("unmap")
		return nil
	})
}
