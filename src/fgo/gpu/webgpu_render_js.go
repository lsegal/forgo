// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build js && wasm

package gpu

import (
	"strconv"
	"syscall/js"
	"unsafe"
)

// Drawing on WebGPU. A draw writes the Target into an rgba8unorm
// texture, renders into it with a render pass that loads and stores its
// pixels, and copies the result back, so it accumulates draws the way
// the Metal device does. WebGPU's clip space is Metal's: y points up and
// z runs from 0 to w.

// WebGPU usage and visibility flags for drawing, from the WebGPU
// specification.
const (
	wgpuBufferVertex            = 0x0020
	wgpuTextureCopySrc          = 0x01
	wgpuTextureCopyDst          = 0x02
	wgpuTextureBinding          = 0x04
	wgpuTextureRenderAttachment = 0x10
	wgpuShaderVertex            = 0x1
	wgpuShaderFragment          = 0x2
	wgpuRowAlignment            = 256 // bytesPerRow of copyTextureToBuffer
)

// wgpuAddressModes maps AddressMode to GPUAddressMode.
var wgpuAddressModes = [...]string{ClampToEdge: "clamp-to-edge", Repeat: "repeat", MirrorRepeat: "mirror-repeat"}

// wgpuRender is a Pipeline's render pipeline: bind group 0 holds the
// vertex shader's resources and bind group 1 the fragment shader's.
type wgpuRender struct {
	layouts  [2]js.Value // GPUBindGroupLayout
	pipeline js.Value    // GPURenderPipeline
}

func jsObject() js.Value { return js.Global().Get("Object").New() }

// wgpuVertexFormat returns the GPUVertexFormat of a vertex attribute.
func wgpuVertexFormat(l argLayout) string {
	f := "float32"
	switch l.scalar {
	case 'i':
		f = "sint32"
	case 'u':
		f = "uint32"
	}
	if l.comps > 1 {
		f += "x" + strconv.Itoa(l.comps)
	}
	return f
}

// renderPipeline returns the render pipeline of p, creating it the
// first time. Its bind group layouts are explicit, like a kernel's. w.mu
// is held.
func (w *webgpuDevice) renderPipeline(p *Pipeline) (*wgpuRender, error) {
	if r := w.renders[p]; r != nil {
		return r, nil
	}
	name := p.vertex.name + " and " + p.fragment.name
	r := &wgpuRender{}
	err := w.scoped("creating the render pipeline of "+name, func() error {
		vmod, err := w.shaderModule(p.vertex)
		if err != nil {
			return err
		}
		fmod, err := w.shaderModule(p.fragment)
		if err != nil {
			return err
		}
		for i, s := range []*program{p.vertex, p.fragment} {
			vis := wgpuShaderVertex
			if i == 1 {
				vis = wgpuShaderFragment
			}
			entries := js.Global().Get("Array").New()
			for _, l := range s.args {
				e := jsObject()
				e.Set("binding", l.bind)
				e.Set("visibility", vis)
				res := jsObject()
				switch l.kind {
				case 'b':
					// A vertex shader's buffers are read-only in its WGSL,
					// since WebGPU allows no writes in a vertex stage.
					if i == 0 {
						res.Set("type", "read-only-storage")
					} else {
						res.Set("type", "storage")
					}
					e.Set("buffer", res)
				case 'c':
					res.Set("type", "read-only-storage")
					e.Set("buffer", res)
				case 't':
					res.Set("sampleType", "float")
					e.Set("texture", res)
				case 'm':
					res.Set("type", "filtering")
					e.Set("sampler", res)
				default:
					continue
				}
				entries.Call("push", e)
			}
			bgl := jsObject()
			bgl.Set("label", s.name)
			bgl.Set("entries", entries)
			r.layouts[i] = w.dev.Call("createBindGroupLayout", bgl)
		}
		pld := jsObject()
		pld.Set("label", name)
		pld.Set("bindGroupLayouts", js.Global().Get("Array").New(r.layouts[0], r.layouts[1]))

		// Vertex attribute i is read from vertex buffer slot i.
		buffers := js.Global().Get("Array").New()
		for _, l := range p.vertex.args {
			if l.kind != 'a' {
				continue
			}
			attr := jsObject()
			attr.Set("format", wgpuVertexFormat(l))
			attr.Set("offset", 0)
			attr.Set("shaderLocation", l.location)
			lay := jsObject()
			lay.Set("arrayStride", 4*l.comps)
			lay.Set("attributes", js.Global().Get("Array").New(attr))
			buffers.Call("push", lay)
		}
		vertex := jsObject()
		vertex.Set("module", vmod)
		vertex.Set("entryPoint", p.vertex.entry)
		vertex.Set("buffers", buffers)
		target := jsObject()
		target.Set("format", "rgba8unorm")
		fragment := jsObject()
		fragment.Set("module", fmod)
		fragment.Set("entryPoint", p.fragment.entry)
		fragment.Set("targets", js.Global().Get("Array").New(target))
		prim := jsObject()
		prim.Set("topology", "triangle-list")
		rpd := jsObject()
		rpd.Set("label", name)
		rpd.Set("layout", w.dev.Call("createPipelineLayout", pld))
		rpd.Set("vertex", vertex)
		rpd.Set("fragment", fragment)
		rpd.Set("primitive", prim)
		if p.fragment.depth {
			// WebGPU only lets a fragment shader write the depth into a
			// depth attachment; draw sets a scratch one up.
			ds := jsObject()
			ds.Set("format", "depth32float")
			ds.Set("depthWriteEnabled", true)
			ds.Set("depthCompare", "always")
			rpd.Set("depthStencil", ds)
		}
		pipe, err := awaitJS(w.dev.Call("createRenderPipelineAsync", rpd))
		if err != nil {
			return err
		}
		r.pipeline = pipe
		return nil
	})
	if err != nil {
		return nil, err
	}
	w.renders[p] = r
	return r, nil
}

func (w *webgpuDevice) draw(dc *drawCall) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	r, err := w.renderPipeline(dc.pipe)
	if err != nil {
		return err
	}
	var made []js.Value // buffers and textures to destroy
	defer func() {
		for _, v := range made {
			v.Call("destroy")
		}
	}()
	return w.scoped("drawing with "+dc.pipe.vertex.name+" and "+dc.pipe.fragment.name, func() error {
		newBuffer := func(size, usage int) js.Value {
			d := jsObject()
			d.Set("size", size)
			d.Set("usage", usage)
			b := w.dev.Call("createBuffer", d)
			made = append(made, b)
			return b
		}
		// upload returns a new buffer holding data, padded to whole
		// 4-byte words.
		upload := func(data []byte, usage int) js.Value {
			size := alignUp(len(data), wgpuCopyAlignment)
			b := newBuffer(size, usage|wgpuBufferCopyDst)
			if len(data) > 0 {
				u8 := js.Global().Get("Uint8Array").New(size)
				js.CopyBytesToJS(u8, data)
				w.queue.Call("writeBuffer", b, 0, u8)
			}
			return b
		}
		newTexture := func(tw, th, usage int, pix []byte) js.Value {
			d := jsObject()
			d.Set("size", js.Global().Get("Array").New(tw, th))
			d.Set("format", "rgba8unorm")
			d.Set("usage", usage|wgpuTextureCopyDst)
			tex := w.dev.Call("createTexture", d)
			made = append(made, tex)
			dst := jsObject()
			dst.Set("texture", tex)
			layout := jsObject()
			layout.Set("bytesPerRow", 4*tw)
			layout.Set("rowsPerImage", th)
			u8 := js.Global().Get("Uint8Array").New(len(pix))
			js.CopyBytesToJS(u8, pix)
			w.queue.Call("writeTexture", dst, u8, layout, js.Global().Get("Array").New(tw, th))
			return tex
		}

		t := dc.target
		target := newTexture(t.W, t.H, wgpuTextureRenderAttachment|wgpuTextureCopySrc, t.Pix)
		enc := w.dev.Call("createCommandEncoder")
		ca := jsObject()
		ca.Set("view", target.Call("createView"))
		ca.Set("loadOp", "load")
		ca.Set("storeOp", "store")
		rpd := jsObject()
		rpd.Set("colorAttachments", js.Global().Get("Array").New(ca))
		if dc.pipe.fragment.depth {
			// A Target has no depth, so the depth the fragment shader
			// writes goes to a scratch attachment that is thrown away.
			d := jsObject()
			d.Set("size", js.Global().Get("Array").New(t.W, t.H))
			d.Set("format", "depth32float")
			d.Set("usage", wgpuTextureRenderAttachment)
			depth := w.dev.Call("createTexture", d)
			made = append(made, depth)
			da := jsObject()
			da.Set("view", depth.Call("createView"))
			da.Set("depthClearValue", 1)
			da.Set("depthLoadOp", "clear")
			da.Set("depthStoreOp", "discard")
			rpd.Set("depthStencilAttachment", da)
		}
		pass := enc.Call("beginRenderPass", rpd)
		pass.Call("setPipeline", r.pipeline)
		slot := 0
		for i, st := range []struct {
			s    *program
			vals []any
		}{{dc.pipe.vertex, dc.vertex}, {dc.pipe.fragment, dc.fragment}} {
			entries := js.Global().Get("Array").New()
			for j, l := range st.s.args {
				val := st.vals[j]
				var res js.Value
				switch l.kind {
				case 'a':
					data, n := bufferOf(val)
					pass.Call("setVertexBuffer", slot, upload(unsafe.Slice((*byte)(data), n*4*l.comps), wgpuBufferVertex))
					slot++
					continue
				case 'b':
					data, n := bufferOf(val)
					res = jsObject()
					res.Set("buffer", upload(unsafe.Slice((*byte)(data), n*l.elemSize), wgpuBufferStorage))
				case 'c':
					block := make([]byte, alignUp(max(l.size, 16), wgpuParamAlignment))
					src := efaceData(val)
					for _, sg := range l.segs {
						copy(block[sg[1]:sg[1]+sg[2]], unsafe.Slice((*byte)(unsafe.Add(src, sg[0])), sg[2]))
					}
					res = jsObject()
					res.Set("buffer", upload(block, wgpuBufferStorage))
				case 't':
					tex := val.(Texture2D).tex
					res = newTexture(tex.w, tex.h, wgpuTextureBinding, tex.pix).Call("createView")
				case 'm':
					smp := val.(Sampler)
					filter := "nearest"
					if smp.Filter == Linear {
						filter = "linear"
					}
					addr := wgpuAddressModes[ClampToEdge]
					if smp.Address >= 0 && int(smp.Address) < len(wgpuAddressModes) {
						addr = wgpuAddressModes[smp.Address]
					}
					d := jsObject()
					d.Set("magFilter", filter)
					d.Set("minFilter", filter)
					d.Set("addressModeU", addr)
					d.Set("addressModeV", addr)
					res = w.dev.Call("createSampler", d)
				default:
					continue
				}
				e := jsObject()
				e.Set("binding", l.bind)
				e.Set("resource", res)
				entries.Call("push", e)
			}
			// Every bind group of the layout must be set, even an empty one.
			bgd := jsObject()
			bgd.Set("layout", r.layouts[i])
			bgd.Set("entries", entries)
			pass.Call("setBindGroup", i, w.dev.Call("createBindGroup", bgd))
		}
		pass.Call("draw", dc.vertices, dc.instances)
		pass.Call("end")

		// Copy the target into a mappable buffer, whose rows are padded
		// to wgpuRowAlignment bytes, and read it back.
		row := 4 * t.W
		stride := alignUp(row, wgpuRowAlignment)
		readback := newBuffer(stride*t.H, wgpuBufferMapRead|wgpuBufferCopyDst)
		src := jsObject()
		src.Set("texture", target)
		dst := jsObject()
		dst.Set("buffer", readback)
		dst.Set("bytesPerRow", stride)
		dst.Set("rowsPerImage", t.H)
		enc.Call("copyTextureToBuffer", src, dst, js.Global().Get("Array").New(t.W, t.H))
		w.queue.Call("submit", js.Global().Get("Array").New(enc.Call("finish")))
		if _, err := awaitJS(readback.Call("mapAsync", wgpuMapModeRead)); err != nil {
			return err
		}
		mapped := js.Global().Get("Uint8Array").New(readback.Call("getMappedRange"))
		for y := range t.H {
			js.CopyBytesToGo(t.Pix[y*row:(y+1)*row], mapped.Call("subarray", y*stride, y*stride+row))
		}
		readback.Call("unmap")
		return nil
	})
}
