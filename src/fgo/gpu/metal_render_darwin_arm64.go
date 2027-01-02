// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import (
	"errors"
	"strconv"
	"unsafe"
)

// Metal constants used for drawing.
const (
	mtlPixelFormatRGBA8Unorm    = 70
	mtlPixelFormatDepth32Float  = 252
	mtlStorageModePrivate       = 2
	mtlLoadActionClear          = 2
	mtlStoreActionDontCare      = 0
	mtlTextureUsageShaderRead   = 1
	mtlTextureUsageRenderTarget = 4
	mtlStorageModeShared        = 0
	mtlLoadActionLoad           = 1
	mtlStoreActionStore         = 1
	mtlPrimitiveTypeTriangle    = 3
	mtlWindingCounterClockwise  = 1
	mtlVertexStepFunctionVertex = 1
	mtlVertexFormatFloat        = 28 // Float2, Float3, Float4 follow
	mtlVertexFormatInt          = 32 // likewise
	mtlVertexFormatUInt         = 36 // likewise
)

// mtlAddressModes maps AddressMode to MTLSamplerAddressMode.
var mtlAddressModes = [...]uintptr{ClampToEdge: 0, Repeat: 2, MirrorRepeat: 3}

// mtlTextureTypes maps texKind to MTLTextureType.
var mtlTextureTypes = [...]uintptr{tex2D: 2, tex2DArray: 3, texCube: 5, tex3D: 7, texDepth2D: 2}

// metalAttributeBuffer is the Metal buffer index vertex attribute 0 is
// read from; attribute i is read from metalAttributeBuffer-i. It must
// match metalAttributeBuffer in cmd/compile/internal/fgogpu.
const metalAttributeBuffer = 30

// mtlBlendOperationAdd is MTLBlendOperationAdd.
const mtlBlendOperationAdd = 0

// mtlBlendFactors maps blendFactor to MTLBlendFactor.
var mtlBlendFactors = [...]uintptr{blendZero: 0, blendOne: 1, blendSrcAlpha: 4, blendOneMinusSrcAlpha: 5}

// renderPipeline returns the Metal render pipeline state for p, drawing
// with a Depth32Float depth attachment if depth is set and blending
// with the blend mode blend.
func (m *metalDevice) renderPipeline(p *Pipeline, depth bool, blend BlendMode) (uintptr, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := renderKey{p, depth, blend}
	if ps, ok := m.renders[key]; ok {
		return ps, nil
	}
	defer autoreleasePool()()
	vfn, err := m.function(p.vertex)
	if err != nil {
		return 0, err
	}
	defer msg(vfn, "release")
	ffn, err := m.function(p.fragment)
	if err != nil {
		return 0, err
	}
	defer msg(ffn, "release")

	desc := msg(class("MTLRenderPipelineDescriptor"), "new")
	defer msg(desc, "release")
	msg(desc, "setVertexFunction:", vfn)
	msg(desc, "setFragmentFunction:", ffn)
	ca := msg(msg(desc, "colorAttachments"), "objectAtIndexedSubscript:", 0)
	msg(ca, "setPixelFormat:", mtlPixelFormatRGBA8Unorm)
	if bs := blend.state(); bs.enabled {
		msg(ca, "setBlendingEnabled:", 1)
		msg(ca, "setRgbBlendOperation:", mtlBlendOperationAdd)
		msg(ca, "setAlphaBlendOperation:", mtlBlendOperationAdd)
		msg(ca, "setSourceRGBBlendFactor:", mtlBlendFactors[bs.srcColor])
		msg(ca, "setDestinationRGBBlendFactor:", mtlBlendFactors[bs.dstColor])
		msg(ca, "setSourceAlphaBlendFactor:", mtlBlendFactors[bs.srcAlpha])
		msg(ca, "setDestinationAlphaBlendFactor:", mtlBlendFactors[bs.dstAlpha])
	}
	if depth || p.fragment.depth {
		// Metal only lets a fragment shader write the depth into a
		// depth attachment; without a depth buffer, draw sets a
		// scratch one up.
		msg(desc, "setDepthAttachmentPixelFormat:", mtlPixelFormatDepth32Float)
	}
	var vd uintptr
	for _, l := range p.vertex.args {
		if l.kind != 'a' {
			continue
		}
		if vd == 0 {
			vd = msg(class("MTLVertexDescriptor"), "vertexDescriptor")
		}
		format := uintptr(mtlVertexFormatFloat)
		switch l.scalar {
		case 'i':
			format = mtlVertexFormatInt
		case 'u':
			format = mtlVertexFormatUInt
		}
		index := uintptr(metalAttributeBuffer - l.location)
		a := msg(msg(vd, "attributes"), "objectAtIndexedSubscript:", uintptr(l.location))
		msg(a, "setFormat:", format+uintptr(l.comps-1))
		msg(a, "setOffset:", 0)
		msg(a, "setBufferIndex:", index)
		lay := msg(msg(vd, "layouts"), "objectAtIndexedSubscript:", index)
		msg(lay, "setStride:", uintptr(4*l.comps))
		msg(lay, "setStepFunction:", mtlVertexStepFunctionVertex)
		msg(lay, "setStepRate:", 1)
	}
	if vd != 0 {
		msg(desc, "setVertexDescriptor:", vd)
	}
	var errp uintptr
	ps := msg(m.dev, "newRenderPipelineStateWithDescriptor:error:", desc, uintptr(unsafe.Pointer(&errp)))
	if ps == 0 {
		return 0, errors.New("gpu: creating the Metal render pipeline for " + p.vertex.name + " and " + p.fragment.name + ": " + nsError(errp).Error())
	}
	m.renders[key] = ps
	return ps, nil
}

// depthState returns the Metal depth stencil state for d.
func (m *metalDevice) depthState(d Depth) (uintptr, error) {
	key := d.compare()
	if d.Write {
		key += 8
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if ds, ok := m.depths[key]; ok {
		return ds, nil
	}
	desc := msg(class("MTLDepthStencilDescriptor"), "new")
	defer msg(desc, "release")
	msg(desc, "setDepthCompareFunction:", compareOps[d.compare()])
	write := uintptr(0)
	if d.Write {
		write = 1
	}
	msg(desc, "setDepthWriteEnabled:", write)
	ds := msg(m.dev, "newDepthStencilStateWithDescriptor:", desc)
	if ds == 0 {
		return 0, errors.New("gpu: cannot create a Metal depth stencil state")
	}
	m.depths[key] = ds
	return ds, nil
}

// texture returns a new shared RGBA8 Metal texture holding pix.
func (m *metalDevice) texture(w, h int, pix []byte, usage uintptr) (uintptr, error) {
	return m.newTexture(mtlPixelFormatRGBA8Unorm, w, h, unsafe.Pointer(&pix[0]), usage)
}

// newTexture returns a new shared Metal texture of a 4-byte pixel format
// holding the w×h pixels at pix.
func (m *metalDevice) newTexture(format uintptr, w, h int, pix unsafe.Pointer, usage uintptr) (uintptr, error) {
	desc := msg(class("MTLTextureDescriptor"), "texture2DDescriptorWithPixelFormat:width:height:mipmapped:", format, uintptr(w), uintptr(h), 0)
	msg(desc, "setUsage:", usage)
	msg(desc, "setStorageMode:", mtlStorageModeShared)
	tex := msg(m.dev, "newTextureWithDescriptor:", desc)
	if tex == 0 {
		return 0, errors.New("gpu: cannot allocate a " + strconv.Itoa(w) + "×" + strconv.Itoa(h) + " Metal texture")
	}
	// MTLRegion is larger than 16 bytes, so arm64 passes it by reference.
	region := &[6]uint64{0, 0, 0, uint64(w), uint64(h), 1}
	msg(tex, "replaceRegion:mipmapLevel:withBytes:bytesPerRow:", uintptr(unsafe.Pointer(region)), 0, uintptr(pix), uintptr(4*w))
	return tex, nil
}

// readTexture returns a new shared Metal texture holding the texels of
// tex, for shaders to read.
func (m *metalDevice) readTexture(tex *texture) (uintptr, error) {
	if tex.kind == tex2D {
		return m.texture(tex.w, tex.h, tex.pix, mtlTextureUsageShaderRead)
	}
	desc := msg(class("MTLTextureDescriptor"), "new")
	defer msg(desc, "release")
	format, texel := uintptr(mtlPixelFormatRGBA8Unorm), 4
	if tex.kind == texDepth2D {
		format = mtlPixelFormatDepth32Float
	}
	msg(desc, "setTextureType:", mtlTextureTypes[tex.kind])
	msg(desc, "setPixelFormat:", format)
	msg(desc, "setWidth:", uintptr(tex.w))
	msg(desc, "setHeight:", uintptr(tex.h))
	slices, depth := 1, 1
	switch tex.kind {
	case tex2DArray:
		msg(desc, "setArrayLength:", uintptr(tex.d))
		slices = tex.d
	case texCube:
		slices = 6
	case tex3D:
		msg(desc, "setDepth:", uintptr(tex.d))
		depth = tex.d
	}
	msg(desc, "setUsage:", mtlTextureUsageShaderRead)
	msg(desc, "setStorageMode:", mtlStorageModeShared)
	mt := msg(m.dev, "newTextureWithDescriptor:", desc)
	if mt == 0 {
		return 0, errors.New("gpu: cannot allocate a " + strconv.Itoa(tex.w) + "×" + strconv.Itoa(tex.h) + "×" + strconv.Itoa(tex.d) + " Metal texture")
	}
	var data unsafe.Pointer
	if tex.kind == texDepth2D {
		data = unsafe.Pointer(&tex.depth[0])
	} else {
		data = unsafe.Pointer(&tex.pix[0])
	}
	row, image := texel*tex.w, texel*tex.w*tex.h
	region := &[6]uint64{0, 0, 0, uint64(tex.w), uint64(tex.h), uint64(depth)}
	for s := range slices {
		msg(mt, "replaceRegion:mipmapLevel:slice:withBytes:bytesPerRow:bytesPerImage:", uintptr(unsafe.Pointer(region)), 0, uintptr(s), uintptr(unsafe.Add(data, s*image)), uintptr(row), uintptr(image))
	}
	return mt, nil
}

// samplerState returns a new Metal sampler state for smp, a Sampler or
// a ComparisonSampler, which the caller must release.
func (m *metalDevice) samplerState(smp any) (uintptr, error) {
	var filter Filter
	var address AddressMode
	compare := -1
	switch smp := smp.(type) {
	case Sampler:
		filter, address = smp.Filter, smp.Address
	case ComparisonSampler:
		filter, address = smp.Filter, smp.Address
		compare = int(Less)
		if smp.Compare >= 0 && int(smp.Compare) < len(compareOps) {
			compare = int(smp.Compare)
		}
	}
	desc := msg(class("MTLSamplerDescriptor"), "new")
	mtlFilter := uintptr(0)
	if filter == Linear {
		mtlFilter = 1
	}
	addr := uintptr(0)
	if address >= 0 && int(address) < len(mtlAddressModes) {
		addr = mtlAddressModes[address]
	}
	msg(desc, "setMinFilter:", mtlFilter)
	msg(desc, "setMagFilter:", mtlFilter)
	msg(desc, "setSAddressMode:", addr)
	msg(desc, "setTAddressMode:", addr)
	msg(desc, "setRAddressMode:", addr)
	if compare >= 0 {
		msg(desc, "setCompareFunction:", compareOps[compare])
	}
	ss := msg(m.dev, "newSamplerStateWithDescriptor:", desc)
	msg(desc, "release")
	if ss == 0 {
		return 0, errors.New("gpu: cannot create a Metal sampler")
	}
	return ss, nil
}

func (m *metalDevice) draw(dc *drawCall) error {
	depthOn := dc.depth.on()
	ps, err := m.renderPipeline(dc.pipe, depthOn, dc.blend)
	if err != nil {
		return err
	}
	var ds uintptr
	if depthOn {
		if ds, err = m.depthState(dc.depth); err != nil {
			return err
		}
	}
	defer autoreleasePool()()
	var release []uintptr
	defer func() {
		for _, r := range release {
			msg(r, "release")
		}
	}()

	t := dc.target
	target, err := m.texture(t.W, t.H, t.Pix, mtlTextureUsageRenderTarget|mtlTextureUsageShaderRead)
	if err != nil {
		return err
	}
	release = append(release, target)
	rpd := msg(class("MTLRenderPassDescriptor"), "renderPassDescriptor")
	ca := msg(msg(rpd, "colorAttachments"), "objectAtIndexedSubscript:", 0)
	msg(ca, "setTexture:", target)
	msg(ca, "setLoadAction:", mtlLoadActionLoad)
	msg(ca, "setStoreAction:", mtlStoreActionStore)
	var depthTex uintptr
	if depthOn {
		depthTex, err = m.newTexture(mtlPixelFormatDepth32Float, t.W, t.H, unsafe.Pointer(&t.Depth[0]), mtlTextureUsageRenderTarget)
		if err != nil {
			return err
		}
		release = append(release, depthTex)
		da := msg(rpd, "depthAttachment")
		msg(da, "setTexture:", depthTex)
		msg(da, "setLoadAction:", mtlLoadActionLoad)
		msg(da, "setStoreAction:", mtlStoreActionStore)
	} else if dc.pipe.fragment.depth {
		// The target has no depth buffer, so the depth the fragment
		// shader writes goes to a scratch attachment that is thrown
		// away.
		td := msg(class("MTLTextureDescriptor"), "texture2DDescriptorWithPixelFormat:width:height:mipmapped:", mtlPixelFormatDepth32Float, uintptr(t.W), uintptr(t.H), 0)
		msg(td, "setUsage:", mtlTextureUsageRenderTarget)
		msg(td, "setStorageMode:", mtlStorageModePrivate)
		depth := msg(m.dev, "newTextureWithDescriptor:", td)
		if depth == 0 {
			return errors.New("gpu: cannot allocate a " + strconv.Itoa(t.W) + "×" + strconv.Itoa(t.H) + " Metal depth texture")
		}
		release = append(release, depth)
		da := msg(rpd, "depthAttachment")
		msg(da, "setTexture:", depth)
		msg(da, "setLoadAction:", mtlLoadActionClear)
		msg(da, "setStoreAction:", mtlStoreActionDontCare)
	}

	cb := msg(m.queue, "commandBuffer")
	enc := msg(cb, "renderCommandEncoderWithDescriptor:", rpd)
	msg(enc, "setRenderPipelineState:", ps)
	// Counterclockwise triangles face the viewer, as in Vulkan, OpenGL
	// and WebGPU; Metal's default is clockwise.
	msg(enc, "setFrontFacingWinding:", mtlWindingCounterClockwise)
	if depthOn {
		msg(enc, "setDepthStencilState:", ds)
	}
	bindErr := m.bindStage(enc, "Vertex", dc.pipe.vertex, dc.vertex, &release)
	if bindErr == nil {
		bindErr = m.bindStage(enc, "Fragment", dc.pipe.fragment, dc.fragment, &release)
	}
	if bindErr == nil {
		msg(enc, "drawPrimitives:vertexStart:vertexCount:instanceCount:", mtlPrimitiveTypeTriangle, 0, uintptr(dc.vertices), uintptr(dc.instances))
	}
	msg(enc, "endEncoding")
	if bindErr != nil {
		return bindErr
	}
	msg(cb, "commit")
	msg(cb, "waitUntilCompleted")
	if e := msg(cb, "error"); e != 0 {
		return errors.New("gpu: drawing with " + dc.pipe.vertex.name + " and " + dc.pipe.fragment.name + " on Metal: " + nsError(e).Error())
	}
	region := &[6]uint64{0, 0, 0, uint64(t.W), uint64(t.H), 1}
	msg(target, "getBytes:bytesPerRow:fromRegion:mipmapLevel:", uintptr(unsafe.Pointer(&t.Pix[0])), uintptr(4*t.W), uintptr(unsafe.Pointer(region)), 0)
	if depthOn && dc.depth.Write {
		msg(depthTex, "getBytes:bytesPerRow:fromRegion:mipmapLevel:", uintptr(unsafe.Pointer(&t.Depth[0])), uintptr(4*t.W), uintptr(unsafe.Pointer(region)), 0)
	}
	return nil
}

// bindStage binds the arguments vals of the shader s, of the stage
// ("Vertex" or "Fragment"), to the render command encoder enc.
func (m *metalDevice) bindStage(enc uintptr, stage string, s *program, vals []any, release *[]uintptr) error {
	for i, l := range s.args {
		v := vals[i]
		switch l.kind {
		case 'a', 'b':
			data, n := bufferOf(v)
			size := n * l.elemSize
			index := uintptr(l.binding)
			if l.kind == 'a' {
				size = n * 4 * l.comps
				index = uintptr(metalAttributeBuffer - l.location)
			}
			var mb uintptr
			if size == 0 {
				mb = msg(m.dev, "newBufferWithLength:options:", 16, 0)
			} else {
				mb = msg(m.dev, "newBufferWithBytes:length:options:", uintptr(data), uintptr(size), 0)
			}
			if mb == 0 {
				return errors.New("gpu: cannot allocate a Metal buffer")
			}
			*release = append(*release, mb)
			msg(enc, "set"+stage+"Buffer:offset:atIndex:", mb, 0, index)
		case 'c':
			block := make([]byte, max(l.size, 16))
			src := efaceData(v)
			for _, sg := range l.segs {
				copy(block[sg[1]:sg[1]+sg[2]], unsafe.Slice((*byte)(unsafe.Add(src, sg[0])), sg[2]))
			}
			msg(enc, "set"+stage+"Bytes:length:atIndex:", uintptr(unsafe.Pointer(&block[0])), uintptr(max(l.size, 1)), uintptr(l.binding))
		case 't':
			mt, err := m.readTexture(textureOf(v))
			if err != nil {
				return err
			}
			*release = append(*release, mt)
			msg(enc, "set"+stage+"Texture:atIndex:", mt, uintptr(l.binding))
		case 'm':
			ss, err := m.samplerState(v)
			if err != nil {
				return err
			}
			*release = append(*release, ss)
			msg(enc, "set"+stage+"SamplerState:atIndex:", ss, uintptr(l.binding))
		}
	}
	return nil
}
