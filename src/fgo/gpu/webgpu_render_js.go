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
//
// A Target's depth buffer goes into a depth32float texture, which WebGPU
// can copy out of but not into, so a draw with depth first draws a
// triangle over the whole target that writes each pixel's depth from a
// storage buffer (wgpuDepthLoad), then the caller's triangles.

// WebGPU usage and visibility flags for drawing, from the WebGPU
// specification.
const (
	wgpuBufferVertex            = 0x0020
	wgpuBufferUniform           = 0x0040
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

// wgpuCompares maps Compare to GPUCompareFunction.
var wgpuCompares = [...]string{Never: "never", Less: "less", Equal: "equal", LessEqual: "less-equal", Greater: "greater", NotEqual: "not-equal", GreaterEqual: "greater-equal", Always: "always"}

// wgpuDepthLoad is the shader that loads a depth buffer: its vertex
// shader covers the target with one triangle, and its fragment shader
// writes each pixel's depth from a storage buffer holding the target's
// width and then its depth values, row by row from the top. It writes no
// color.
const wgpuDepthLoad = `@group(0) @binding(0) var<storage, read> depth: array<u32>;

@vertex fn fgo_depth_vertex(@builtin(vertex_index) i: u32) -> @builtin(position) vec4<f32> {
	let p = vec2<f32>(f32((i << 1u) & 2u), f32(i & 2u));
	return vec4<f32>(p * 2.0 - 1.0, 0.0, 1.0);
}

struct DepthOut { @builtin(frag_depth) depth: f32 }

@fragment fn fgo_depth_fragment(@builtin(position) pos: vec4<f32>) -> DepthOut {
	let w = depth[0];
	return DepthOut(bitcast<f32>(depth[1u + u32(pos.y) * w + u32(pos.x)]));
}
`

// wgpuRenderKey identifies a render pipeline: a Pipeline and the depth
// settings it draws with, the zero Depth for a draw without a depth
// attachment (see Depth.key), and the blend mode.
type wgpuRenderKey struct {
	p     *Pipeline
	depth Depth
	blend BlendMode
}

// wgpuBlendFactors maps blendFactor to GPUBlendFactor.
var wgpuBlendFactors = [...]string{blendZero: "zero", blendOne: "one", blendSrcAlpha: "src-alpha", blendOneMinusSrcAlpha: "one-minus-src-alpha"}

// wgpuBlend returns the GPUBlendComponent src*srcFactor + dst*dstFactor.
func wgpuBlend(src, dst blendFactor) js.Value {
	c := jsObject()
	c.Set("operation", "add")
	c.Set("srcFactor", wgpuBlendFactors[src])
	c.Set("dstFactor", wgpuBlendFactors[dst])
	return c
}

// wgpuRender is a Pipeline's render pipeline. Bind group i holds the
// resources of both shaders in group i, by default the vertex shader's
// in group 0 and the fragment shader's in group 1.
type wgpuRender struct {
	layouts  []js.Value // GPUBindGroupLayout
	pipeline js.Value   // GPURenderPipeline
}

func jsObject() js.Value { return js.Global().Get("Object").New() }

// textureLayoutEntry makes the bind group layout entry e that of a
// Texture2D (kind 't') or a Sampler (kind 'm').
func textureLayoutEntry(e js.Value, kind byte) {
	res := jsObject()
	if kind == 't' {
		res.Set("sampleType", "float")
		e.Set("texture", res)
		return
	}
	res.Set("type", "filtering")
	e.Set("sampler", res)
}

// newTexture returns a new tw×th RGBA8 texture for usage holding the
// texels pix. The caller destroys it.
func (w *webgpuDevice) newTexture(tw, th, usage int, pix []byte) js.Value {
	d := jsObject()
	d.Set("size", js.Global().Get("Array").New(tw, th))
	d.Set("format", "rgba8unorm")
	d.Set("usage", usage|wgpuTextureCopyDst)
	tex := w.dev.Call("createTexture", d)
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

// newSampler returns a GPUSampler filtering and addressing as smp says.
func (w *webgpuDevice) newSampler(smp Sampler) js.Value {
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
	return w.dev.Call("createSampler", d)
}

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

// depthStencil returns a GPUDepthStencilState of a depth32float
// attachment.
func depthStencil(write bool, compare Compare) js.Value {
	ds := jsObject()
	ds.Set("format", "depth32float")
	ds.Set("depthWriteEnabled", write)
	ds.Set("depthCompare", wgpuCompares[compare])
	return ds
}

// depthLoader returns the pipeline that loads a depth buffer, creating
// it the first time. w.mu is held.
func (w *webgpuDevice) depthLoader() (*wgpuRender, error) {
	if w.depthLoad != nil {
		return w.depthLoad, nil
	}
	r := &wgpuRender{}
	err := w.scoped("creating the depth-loading pipeline", func() error {
		desc := jsObject()
		desc.Set("code", wgpuDepthLoad)
		mod := w.dev.Call("createShaderModule", desc)
		vertex := jsObject()
		vertex.Set("module", mod)
		vertex.Set("entryPoint", "fgo_depth_vertex")
		target := jsObject()
		target.Set("format", "rgba8unorm")
		target.Set("writeMask", 0)
		fragment := jsObject()
		fragment.Set("module", mod)
		fragment.Set("entryPoint", "fgo_depth_fragment")
		fragment.Set("targets", js.Global().Get("Array").New(target))
		rpd := jsObject()
		rpd.Set("label", "depth load")
		rpd.Set("layout", "auto")
		rpd.Set("vertex", vertex)
		rpd.Set("fragment", fragment)
		rpd.Set("depthStencil", depthStencil(true, Always))
		pipe, err := awaitJS(w.dev.Call("createRenderPipelineAsync", rpd))
		if err != nil {
			return err
		}
		r.pipeline = pipe
		r.layouts = []js.Value{pipe.Call("getBindGroupLayout", 0)}
		return nil
	})
	if err != nil {
		return nil, err
	}
	w.depthLoad = r
	return r, nil
}

// renderPipeline returns the render pipeline of p drawing with the depth
// settings depth (the zero Depth for no depth attachment) and the blend
// mode blend, creating it the first time. Its bind group layouts are
// explicit, like a kernel's. w.mu is held.
func (w *webgpuDevice) renderPipeline(p *Pipeline, depth Depth, blend BlendMode) (*wgpuRender, error) {
	key := wgpuRenderKey{p, depth.key(), blend}
	if r := w.renders[key]; r != nil {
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
		r.layouts = make([]js.Value, p.groups())
		for group := range r.layouts {
			entries := js.Global().Get("Array").New()
			for i, s := range []*program{p.vertex, p.fragment} {
				vis := wgpuShaderVertex
				if i == 1 {
					vis = wgpuShaderFragment
				}
				for _, l := range s.args {
					if !l.isResource() || l.group != group {
						continue
					}
					e := jsObject()
					e.Set("binding", l.bind)
					e.Set("visibility", vis)
					res := jsObject()
					switch l.kind {
					case 'b':
						if i == 0 {
							// WebGPU only lets a vertex shader read buffers.
							res.Set("type", "read-only-storage")
						} else {
							res.Set("type", "storage")
						}
						e.Set("buffer", res)
					case 'c':
						if l.storage {
							res.Set("type", "read-only-storage")
						} else {
							res.Set("type", "uniform")
						}
						e.Set("buffer", res)
					case 't', 'm':
						textureLayoutEntry(e, l.kind)
					default:
						continue
					}
					entries.Call("push", e)
				}
			}
			bgl := jsObject()
			bgl.Set("label", name+" group "+strconv.Itoa(group))
			bgl.Set("entries", entries)
			r.layouts[group] = w.dev.Call("createBindGroupLayout", bgl)
		}
		layouts := js.Global().Get("Array").New()
		for _, l := range r.layouts {
			layouts.Call("push", l)
		}
		pld := jsObject()
		pld.Set("label", name)
		pld.Set("bindGroupLayouts", layouts)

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
		if bs := blend.state(); bs.enabled {
			b := jsObject()
			b.Set("color", wgpuBlend(bs.srcColor, bs.dstColor))
			b.Set("alpha", wgpuBlend(bs.srcAlpha, bs.dstAlpha))
			target.Set("blend", b)
		}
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
		if depth.on() {
			rpd.Set("depthStencil", depthStencil(depth.Write, depth.compare()))
		} else if p.fragment.depth {
			// WebGPU only lets a fragment shader write the depth with a
			// depth attachment; without a depth buffer, draw sets a
			// scratch one up.
			rpd.Set("depthStencil", depthStencil(false, Always))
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
	w.renders[key] = r
	return r, nil
}

func (w *webgpuDevice) draw(dc *drawCall) error {
	if err := onlyTexture2D(dc, "WebGPU"); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	depthOn := dc.depth.on()
	r, err := w.renderPipeline(dc.pipe, dc.depth, dc.blend)
	if err != nil {
		return err
	}
	var loader *wgpuRender
	if depthOn {
		if loader, err = w.depthLoader(); err != nil {
			return err
		}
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
			tex := w.newTexture(tw, th, usage, pix)
			made = append(made, tex)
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
		var depthTex js.Value
		if depthOn {
			d := jsObject()
			d.Set("size", js.Global().Get("Array").New(t.W, t.H))
			d.Set("format", "depth32float")
			d.Set("usage", wgpuTextureRenderAttachment|wgpuTextureCopySrc)
			depthTex = w.dev.Call("createTexture", d)
			made = append(made, depthTex)
			da := jsObject()
			da.Set("view", depthTex.Call("createView"))
			da.Set("depthClearValue", 1)
			da.Set("depthLoadOp", "clear")
			da.Set("depthStoreOp", "store")
			rpd.Set("depthStencilAttachment", da)
		} else if dc.pipe.fragment.depth {
			// The target has no depth buffer, so the depth the fragment
			// shader writes goes to a scratch attachment that is thrown
			// away.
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
		if depthOn {
			// Load the depth buffer: the width, then the depth values.
			data := make([]byte, 4+4*len(t.Depth))
			*(*uint32)(unsafe.Pointer(&data[0])) = uint32(t.W)
			copy(data[4:], unsafe.Slice((*byte)(unsafe.Pointer(&t.Depth[0])), 4*len(t.Depth)))
			e := jsObject()
			e.Set("binding", 0)
			res := jsObject()
			res.Set("buffer", upload(data, wgpuBufferStorage))
			e.Set("resource", res)
			bgd := jsObject()
			bgd.Set("layout", loader.layouts[0])
			bgd.Set("entries", js.Global().Get("Array").New(e))
			pass.Call("setPipeline", loader.pipeline)
			pass.Call("setBindGroup", 0, w.dev.Call("createBindGroup", bgd))
			pass.Call("draw", 3)
		}
		pass.Call("setPipeline", r.pipeline)
		slot := 0
		entries := make([]js.Value, len(r.layouts))
		for i := range entries {
			entries[i] = js.Global().Get("Array").New()
		}
		for _, st := range []struct {
			s    *program
			vals []any
		}{{dc.pipe.vertex, dc.vertex}, {dc.pipe.fragment, dc.fragment}} {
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
					usage := wgpuBufferUniform
					if l.storage {
						usage = wgpuBufferStorage
					}
					res = jsObject()
					res.Set("buffer", upload(block, usage))
				case 't':
					tex := val.(Texture2D).tex
					res = newTexture(tex.w, tex.h, wgpuTextureBinding, tex.pix).Call("createView")
				case 'm':
					res = w.newSampler(val.(Sampler))
				default:
					continue
				}
				e := jsObject()
				e.Set("binding", l.bind)
				e.Set("resource", res)
				entries[l.group].Call("push", e)
			}
		}
		// Every bind group of the layout must be set, even an empty one.
		for i, l := range r.layouts {
			bgd := jsObject()
			bgd.Set("layout", l)
			bgd.Set("entries", entries[i])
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
		readDepth := depthOn && dc.depth.Write
		var depthBack js.Value
		if readDepth {
			depthBack = newBuffer(stride*t.H, wgpuBufferMapRead|wgpuBufferCopyDst)
			src := jsObject()
			src.Set("texture", depthTex)
			src.Set("aspect", "depth-only")
			dst := jsObject()
			dst.Set("buffer", depthBack)
			dst.Set("bytesPerRow", stride)
			dst.Set("rowsPerImage", t.H)
			enc.Call("copyTextureToBuffer", src, dst, js.Global().Get("Array").New(t.W, t.H))
		}
		w.queue.Call("submit", js.Global().Get("Array").New(enc.Call("finish")))
		if _, err := awaitJS(readback.Call("mapAsync", wgpuMapModeRead)); err != nil {
			return err
		}
		if readDepth {
			if _, err := awaitJS(depthBack.Call("mapAsync", wgpuMapModeRead)); err != nil {
				return err
			}
			mapped := js.Global().Get("Uint8Array").New(depthBack.Call("getMappedRange"))
			depth := unsafe.Slice((*byte)(unsafe.Pointer(&t.Depth[0])), 4*len(t.Depth))
			for y := range t.H {
				js.CopyBytesToGo(depth[y*row:(y+1)*row], mapped.Call("subarray", y*stride, y*stride+row))
			}
			depthBack.Call("unmap")
		}
		mapped := js.Global().Get("Uint8Array").New(readback.Call("getMappedRange"))
		for y := range t.H {
			js.CopyBytesToGo(t.Pix[y*row:(y+1)*row], mapped.Call("subarray", y*stride, y*stride+row))
		}
		readback.Call("unmap")
		return nil
	})
}
