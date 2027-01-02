// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build (linux && cgo) || windows

package gpu

import (
	"errors"
	"math"
	"strconv"
	"unsafe"
)

// Drawing on Vulkan. A draw uploads the Target into an RGBA8 image,
// renders into it with a render pass whose load and store operations
// keep its pixels, and copies the result back, so it accumulates draws
// the way the Metal device does. Vulkan's clip space has y pointing
// down, but the SPIR-V backend negates the y of the position a vertex
// shader returns (see cmd/compile/internal/fgogpu), so the viewport here
// is the ordinary one and the image comes out the same way up as on
// Metal and WebGPU. A Target's depth buffer travels the same way, in a
// D32_SFLOAT image.

// Vulkan enums and flags used for drawing.
const (
	vkQueueGraphics           = 0x1
	vkFormatRGBA8Unorm        = 37
	vkFormatR32Uint           = 98 // R32G32_UINT and so on follow, 3 apart
	vkFormatR32Sint           = 99
	vkFormatR32Sfloat         = 100
	vkFormatD32Sfloat         = 126
	vkImageCubeCompatible     = 0x10
	vkImageUsageTransferSrc   = 0x1
	vkImageUsageTransferDst   = 0x2
	vkImageUsageSampled       = 0x4
	vkImageUsageColor         = 0x10
	vkImageUsageDepth         = 0x20
	vkBufferTransferSrc       = 0x1
	vkBufferTransferDst       = 0x2
	vkBufferVertex            = 0x80
	vkMemDeviceLocal          = 0x1
	vkLayoutUndefined         = 0
	vkLayoutColorAttachment   = 2
	vkLayoutDepthAttachment   = 3
	vkLayoutShaderReadOnly    = 5
	vkLayoutTransferSrc       = 6
	vkLayoutTransferDst       = 7
	vkAspectColor             = 1
	vkAspectDepth             = 2
	vkDescSampler             = 0
	vkDescSampledImage        = 2
	vkDescUniformBuffer       = 6
	vkBufferUniform           = 0x10
	vkStageVertex             = 0x1
	vkStageFragment           = 0x10
	vkBindPointGraphics       = 0
	vkPipeStageTop            = 0x1
	vkPipeStageVertexShader   = 0x8
	vkPipeStageFragmentShader = 0x80
	vkPipeStageFragmentTests  = 0x100 | 0x200 // early and late
	vkPipeStageColorOutput    = 0x400
	vkPipeStageTransfer       = 0x1000
	vkAccessShaderRead        = 0x20
	vkAccessColorRead         = 0x80
	vkAccessColorWrite        = 0x100
	vkAccessDepthRead         = 0x200
	vkAccessDepthWrite        = 0x400
	vkAccessTransferRead      = 0x800
	vkAccessTransferWrite     = 0x1000
	vkQueueFamilyIgnored      = ^uint32(0)
)

const (
	stImageCreateInfo       = 14
	stImageViewCreateInfo   = 15
	stVertexInputState      = 19
	stInputAssemblyState    = 20
	stViewportState         = 22
	stRasterizationState    = 23
	stMultisampleState      = 24
	stDepthStencilState     = 25
	stColorBlendState       = 26
	stDynamicState          = 27
	stGraphicsPipelineInfo  = 28
	stSamplerCreateInfo     = 31
	stFramebufferCreateInfo = 37
	stRenderPassCreateInfo  = 38
	stRenderPassBeginInfo   = 43
	stImageMemoryBarrier    = 45
)

// vkAddressModes maps AddressMode to VkSamplerAddressMode.
var vkAddressModes = [...]uint32{ClampToEdge: 2, Repeat: 0, MirrorRepeat: 1}

// vkGraphicsKey identifies a graphics pipeline: a Pipeline and the
// depth settings it draws with, the zero Depth for a draw without a
// depth attachment (see Depth.key), and the blend mode.
type vkGraphicsKey struct {
	p     *Pipeline
	depth Depth
	blend BlendMode
}

// vkBlendFactors maps blendFactor to VkBlendFactor.
var vkBlendFactors = [...]uint32{blendZero: 0, blendOne: 1, blendSrcAlpha: 6, blendOneMinusSrcAlpha: 7}

// vkGraphics is a Pipeline's graphics pipeline. Descriptor set i holds
// the resources of both shaders in bind group i, by default the vertex
// shader's in set 0 and the fragment shader's in set 1.
type vkGraphics struct {
	setLayouts []uintptr
	layout     uintptr
	pipeline   uintptr
}

// vkImage is an RGBA8 or D32_SFLOAT image, its memory and a view of
// all of it.
type vkImage struct {
	img, mem, view uintptr
	aspect         uint32 // vkAspectColor or vkAspectDepth
	w, h, d        int    // d: the depth of a 3D image, else 1
	layers         int
}

// vkImageShape is how an image is made on Vulkan.
type vkImageShape struct {
	imageType, viewType, format, aspect, flags uint32
}

// vkShapes maps texKind to the shape of the images of its textures.
var vkShapes = [...]vkImageShape{
	tex2D:      {1, 1, vkFormatRGBA8Unorm, vkAspectColor, 0},
	tex2DArray: {1, 5, vkFormatRGBA8Unorm, vkAspectColor, 0},
	texCube:    {1, 3, vkFormatRGBA8Unorm, vkAspectColor, vkImageCubeCompatible},
	tex3D:      {2, 2, vkFormatRGBA8Unorm, vkAspectColor, 0},
	texDepth2D: {1, 1, vkFormatD32Sfloat, vkAspectDepth, 0},
}

// memoryType returns a memory type among bits with the flags want, or
// else any among bits, or -1.
func (v *vulkanDevice) memoryType(bits, want uint32) int {
	for _, pass := range []uint32{want, 0} {
		for t, flags := range v.memFlags {
			if bits&(1<<t) != 0 && flags&pass == pass {
				return t
			}
		}
	}
	return -1
}

func (v *vulkanDevice) newImage(w, h int, usage uint32, m *cmem) (*vkImage, error) {
	return v.newImageOf(vkFormatRGBA8Unorm, vkAspectColor, w, h, usage, m)
}

// newImageOf returns a new w×h 2D image of the format, with a view of
// its aspect.
func (v *vulkanDevice) newImageOf(format, aspect uint32, w, h int, usage uint32, m *cmem) (*vkImage, error) {
	return v.newShapedImage(vkImageShape{1, 1, format, aspect, 0}, w, h, 1, 1, usage, m)
}

// newTextureImage returns a new image for the texture tex, which shaders
// read.
func (v *vulkanDevice) newTextureImage(tex *texture, m *cmem) (*vkImage, error) {
	d, layers := 1, tex.d
	if tex.kind == tex3D {
		d, layers = tex.d, 1
	}
	return v.newShapedImage(vkShapes[tex.kind], tex.w, tex.h, d, layers, vkImageUsageSampled|vkImageUsageTransferDst, m)
}

// newShapedImage returns a new w×h×d image of the shape with layers
// array layers, and a view of all of it.
func (v *vulkanDevice) newShapedImage(sh vkImageShape, w, h, d, layers int, usage uint32, m *cmem) (*vkImage, error) {
	f := &v.f
	ici := m.alloc(88)
	put32(ici, 0, stImageCreateInfo)
	put32(ici, 16, sh.flags)
	put32(ici, 20, sh.imageType)
	put32(ici, 24, sh.format)
	put32(ici, 28, uint32(w))
	put32(ici, 32, uint32(h))
	put32(ici, 36, uint32(d))
	put32(ici, 40, 1) // mipLevels
	put32(ici, 44, uint32(layers))
	put32(ici, 48, 1) // one sample
	put32(ici, 56, usage)
	hp := (*uintptr)(m.alloc(8))
	if r := vkCall(f.createImage, v.dev, uintptr(ici), 0, uintptr(unsafe.Pointer(hp))); vkResult(r) != vkSuccess {
		return nil, errors.New("gpu: cannot create a " + strconv.Itoa(w) + "×" + strconv.Itoa(h) + "×" + strconv.Itoa(d*layers) + " Vulkan image: VkResult " + strconv.Itoa(int(vkResult(r))))
	}
	im := &vkImage{img: *hp, aspect: sh.aspect, w: w, h: h, d: d, layers: layers}
	req := m.alloc(24)
	vkCall(f.getImageMemoryRequirements, v.dev, im.img, uintptr(req))
	t := v.memoryType(get32(req, 16), vkMemDeviceLocal)
	if t < 0 {
		v.freeImage(im)
		return nil, errors.New("gpu: no Vulkan memory for an image")
	}
	mai := m.alloc(32)
	put32(mai, 0, stMemoryAllocateInfo)
	put64(mai, 16, *(*uint64)(req))
	put32(mai, 24, uint32(t))
	if r := vkCall(f.allocateMemory, v.dev, uintptr(mai), 0, uintptr(unsafe.Pointer(hp))); vkResult(r) != vkSuccess {
		v.freeImage(im)
		return nil, vkError("vkAllocateMemory", r)
	}
	im.mem = *hp
	if r := vkCall(f.bindImageMemory, v.dev, im.img, im.mem, 0); vkResult(r) != vkSuccess {
		v.freeImage(im)
		return nil, vkError("vkBindImageMemory", r)
	}
	ivi := m.alloc(80)
	put32(ivi, 0, stImageViewCreateInfo)
	put64(ivi, 24, uint64(im.img))
	put32(ivi, 32, sh.viewType)
	put32(ivi, 36, sh.format)
	put32(ivi, 56, sh.aspect)
	put32(ivi, 64, 1) // levelCount
	put32(ivi, 72, uint32(layers))
	if r := vkCall(f.createImageView, v.dev, uintptr(ivi), 0, uintptr(unsafe.Pointer(hp))); vkResult(r) != vkSuccess {
		v.freeImage(im)
		return nil, vkError("vkCreateImageView", r)
	}
	im.view = *hp
	return im, nil
}

func (v *vulkanDevice) freeImage(im *vkImage) {
	if im.view != 0 {
		vkCall(v.f.destroyImageView, v.dev, im.view, 0)
	}
	if im.img != 0 {
		vkCall(v.f.destroyImage, v.dev, im.img, 0)
	}
	if im.mem != 0 {
		vkCall(v.f.freeMemory, v.dev, im.mem, 0)
	}
}

// imageBarrier records a layout transition of the whole color image img.
func (v *vulkanDevice) imageBarrier(cb, img uintptr, m *cmem, srcStage, dstStage, srcAccess, dstAccess, oldLayout, newLayout uint32) {
	v.aspectBarrier(cb, img, vkAspectColor, m, srcStage, dstStage, srcAccess, dstAccess, oldLayout, newLayout)
}

// aspectBarrier records a layout transition of the aspect of the whole
// image img.
func (v *vulkanDevice) aspectBarrier(cb, img uintptr, aspect uint32, m *cmem, srcStage, dstStage, srcAccess, dstAccess, oldLayout, newLayout uint32) {
	v.layersBarrier(cb, img, aspect, 1, m, srcStage, dstStage, srcAccess, dstAccess, oldLayout, newLayout)
}

// textureBarrier records a layout transition of every layer of the
// texture image im.
func (v *vulkanDevice) textureBarrier(cb uintptr, im *vkImage, m *cmem, srcStage, dstStage, srcAccess, dstAccess, oldLayout, newLayout uint32) {
	v.layersBarrier(cb, im.img, im.aspect, im.layers, m, srcStage, dstStage, srcAccess, dstAccess, oldLayout, newLayout)
}

// layersBarrier records a layout transition of the aspect of the first
// layers layers of the image img.
func (v *vulkanDevice) layersBarrier(cb, img uintptr, aspect uint32, layers int, m *cmem, srcStage, dstStage, srcAccess, dstAccess, oldLayout, newLayout uint32) {
	b := m.alloc(72)
	put32(b, 0, stImageMemoryBarrier)
	put32(b, 16, srcAccess)
	put32(b, 20, dstAccess)
	put32(b, 24, oldLayout)
	put32(b, 28, newLayout)
	put32(b, 32, vkQueueFamilyIgnored)
	put32(b, 36, vkQueueFamilyIgnored)
	put64(b, 40, uint64(img))
	put32(b, 48, aspect)
	put32(b, 56, 1) // levelCount
	put32(b, 64, uint32(layers))
	vkCall(v.f.cmdPipelineBarrier, cb, uintptr(srcStage), uintptr(dstStage), 0, 0, 0, 0, 0, 1, uintptr(b))
}

// copyRegion returns a VkBufferImageCopy of a whole w×h image whose
// rows are packed in the buffer.
func copyRegion(w, h int, m *cmem) unsafe.Pointer {
	return copyAspect(vkAspectColor, w, h, m)
}

// copyAspect is copyRegion for the aspect of an image.
func copyAspect(aspect uint32, w, h int, m *cmem) unsafe.Pointer {
	return copyImage(&vkImage{aspect: aspect, w: w, h: h, d: 1, layers: 1}, m)
}

// copyImage returns a VkBufferImageCopy of every layer or slice of the
// whole image im, whose texels are packed in the buffer row after row,
// then layer after layer or slice after slice.
func copyImage(im *vkImage, m *cmem) unsafe.Pointer {
	r := m.alloc(56)
	put32(r, 16, im.aspect)
	put32(r, 28, uint32(im.layers))
	put32(r, 44, uint32(im.w))
	put32(r, 48, uint32(im.h))
	put32(r, 52, uint32(im.d))
	return r
}

// renderPass returns the render pass every draw uses: one RGBA8 color
// attachment, loaded and stored, in the color attachment layout
// throughout, and with depth a D32_SFLOAT depth attachment, likewise
// loaded and stored. v.mu is held.
func (v *vulkanDevice) renderPass(depth bool) (uintptr, error) {
	cached := &v.rpass
	if depth {
		cached = &v.rpassZ
	}
	if *cached != 0 {
		return *cached, nil
	}
	var m cmem
	defer m.free()
	att := m.alloc(2 * 36)
	put32(att, 4, vkFormatRGBA8Unorm)
	put32(att, 8, 1)  // one sample
	put32(att, 12, 0) // VK_ATTACHMENT_LOAD_OP_LOAD
	put32(att, 16, 0) // VK_ATTACHMENT_STORE_OP_STORE
	put32(att, 20, 2) // stencil: don't care
	put32(att, 24, 1)
	put32(att, 28, vkLayoutColorAttachment)
	put32(att, 32, vkLayoutColorAttachment)
	ref := m.alloc(8)
	put32(ref, 4, vkLayoutColorAttachment)
	sub := m.alloc(72)
	put32(sub, 4, vkBindPointGraphics)
	put32(sub, 24, 1)
	putp(sub, 32, ref)
	natt := uint32(1)
	if depth {
		za := unsafe.Add(att, 36)
		put32(za, 4, vkFormatD32Sfloat)
		put32(za, 8, 1)  // one sample
		put32(za, 12, 0) // VK_ATTACHMENT_LOAD_OP_LOAD
		put32(za, 16, 0) // VK_ATTACHMENT_STORE_OP_STORE
		put32(za, 20, 2) // stencil: don't care
		put32(za, 24, 1)
		put32(za, 28, vkLayoutDepthAttachment)
		put32(za, 32, vkLayoutDepthAttachment)
		zref := m.alloc(8)
		put32(zref, 0, 1)
		put32(zref, 4, vkLayoutDepthAttachment)
		putp(sub, 48, zref)
		natt = 2
	}
	rpi := m.alloc(64)
	put32(rpi, 0, stRenderPassCreateInfo)
	put32(rpi, 20, natt)
	putp(rpi, 24, att)
	put32(rpi, 32, 1)
	putp(rpi, 40, sub)
	h := (*uintptr)(m.alloc(8))
	if r := vkCall(v.f.createRenderPass, v.dev, uintptr(rpi), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
		return 0, vkError("vkCreateRenderPass", r)
	}
	*cached = *h
	return *h, nil
}

// vkTexture is a texture on its way to a shader: a staging buffer
// holding its texels (or depths) and the sampled image they are copied
// into.
type vkTexture struct {
	buf *vkBuffer
	img *vkImage
}

// newTexture returns the staging buffer and the sampled image of tex.
// The caller frees both, whatever the error, when they are not nil.
func (v *vulkanDevice) newTexture(tex *texture, m *cmem) (vkTexture, error) {
	if tex == nil {
		return vkTexture{}, errors.New("gpu: a Texture2D argument needs a texture made by NewTexture2D")
	}
	var tu vkTexture
	data := tex.pix
	if tex.kind == texDepth2D {
		data = unsafe.Slice((*byte)(unsafe.Pointer(&tex.depth[0])), 4*len(tex.depth))
	}
	b, err := v.newBuffer(len(data), vkBufferTransferSrc, m)
	if err != nil {
		return tu, err
	}
	tu.buf = b
	copy(unsafe.Slice((*byte)(b.data), len(data)), data)
	tu.img, err = v.newTextureImage(tex, m)
	return tu, err
}

// info returns the VkDescriptorImageInfo of the texture's image.
func (tu vkTexture) info(m *cmem) unsafe.Pointer {
	info := m.alloc(24)
	put64(info, 8, uint64(tu.img.view))
	put32(info, 16, vkLayoutShaderReadOnly)
	return info
}

// uploadTextures records the copy of each texture's texels into its
// image and the transition of the image to the layout shaders read,
// before the shader stages dstStage.
func (v *vulkanDevice) uploadTextures(cb uintptr, textures []vkTexture, dstStage uint32, m *cmem) {
	for _, tu := range textures {
		v.textureBarrier(cb, tu.img, m, vkPipeStageTop, vkPipeStageTransfer, 0, vkAccessTransferWrite, vkLayoutUndefined, vkLayoutTransferDst)
		vkCall(v.f.cmdCopyBufferToImage, cb, tu.buf.buf, tu.img.img, vkLayoutTransferDst, 1, uintptr(copyImage(tu.img, m)))
		v.textureBarrier(cb, tu.img, m, vkPipeStageTransfer, dstStage, vkAccessTransferWrite, vkAccessShaderRead, vkLayoutTransferDst, vkLayoutShaderReadOnly)
	}
}

// newSampler returns a new VkSampler filtering, addressing and, for a
// ComparisonSampler, comparing as smp, a Sampler or a ComparisonSampler,
// says. The caller destroys it.
func (v *vulkanDevice) newSampler(smp any, m *cmem) (uintptr, error) {
	var (
		filter  Filter
		address AddressMode
		compare = -1
	)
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
	vkFilter := uint32(0)
	if filter == Linear {
		vkFilter = 1
	}
	addr := vkAddressModes[ClampToEdge]
	if address >= 0 && int(address) < len(vkAddressModes) {
		addr = vkAddressModes[address]
	}
	sci := m.alloc(80)
	put32(sci, 0, stSamplerCreateInfo)
	put32(sci, 20, vkFilter)
	put32(sci, 24, vkFilter)
	put32(sci, 32, addr)
	put32(sci, 36, addr)
	put32(sci, 40, addr)
	if compare >= 0 {
		put32(sci, 56, 1) // compareEnable
		put32(sci, 60, uint32(compareOps[compare]))
	}
	h := (*uintptr)(m.alloc(8))
	if r := vkCall(v.f.createSampler, v.dev, uintptr(sci), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
		return 0, vkError("vkCreateSampler", r)
	}
	return *h, nil
}

// samplerInfo returns the VkDescriptorImageInfo of the sampler s.
func samplerInfo(s uintptr, m *cmem) unsafe.Pointer {
	info := m.alloc(24)
	put64(info, 0, uint64(s))
	return info
}

// vkDescType returns the descriptor type of a shader argument, or -1
// for one that is not a resource.
func vkDescType(l argLayout) int {
	switch l.kind {
	case 'c':
		if l.storage {
			// Too big for a uniform buffer: a read-only storage
			// buffer in the SPIR-V.
			return vkDescStorageBuffer
		}
		return vkDescUniformBuffer
	case 'b':
		return vkDescStorageBuffer
	case 't':
		return vkDescSampledImage
	case 'm':
		return vkDescSampler
	}
	return -1
}

// vkAttributeFormat returns the VkFormat of a vertex attribute.
func vkAttributeFormat(l argLayout) uint32 {
	base := uint32(vkFormatR32Sfloat)
	switch l.scalar {
	case 'i':
		base = vkFormatR32Sint
	case 'u':
		base = vkFormatR32Uint
	}
	return base + 3*uint32(l.comps-1)
}

// graphics returns the graphics pipeline of p drawing with the depth
// settings depth (the zero Depth for no depth attachment) and the blend
// mode blend, creating it the first time. v.mu is held.
func (v *vulkanDevice) graphics(p *Pipeline, depth Depth, blend BlendMode) (*vkGraphics, error) {
	key := vkGraphicsKey{p, depth.key(), blend}
	if g := v.gfx[key]; g != nil {
		return g, nil
	}
	rpass, err := v.renderPass(depth.on())
	if err != nil {
		return nil, err
	}
	var m cmem
	defer m.free()
	f := &v.f
	g := &vkGraphics{}
	h := (*uintptr)(m.alloc(8))
	g.setLayouts = make([]uintptr, p.groups())
	for set := range g.setLayouts {
		lb := m.alloc(24 * max(len(p.vertex.args)+len(p.fragment.args), 1))
		n := 0
		for i, s := range []*program{p.vertex, p.fragment} {
			stage := uint32(vkStageVertex)
			if i == 1 {
				stage = vkStageFragment
			}
			for _, l := range s.args {
				t := vkDescType(l)
				if t < 0 || l.group != set {
					continue
				}
				e := unsafe.Add(lb, 24*n)
				put32(e, 0, uint32(l.bind))
				put32(e, 4, uint32(t))
				put32(e, 8, 1)
				put32(e, 12, stage)
				n++
			}
		}
		dli := m.alloc(32)
		put32(dli, 0, stDescSetLayoutInfo)
		put32(dli, 20, uint32(n))
		putp(dli, 24, lb)
		if r := vkCall(f.createDescriptorSetLayout, v.dev, uintptr(dli), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
			return nil, vkError("vkCreateDescriptorSetLayout", r)
		}
		g.setLayouts[set] = *h
	}
	sl := m.alloc(8 * len(g.setLayouts))
	for i, l := range g.setLayouts {
		put64(sl, uintptr(8*i), uint64(l))
	}
	pli := m.alloc(48)
	put32(pli, 0, stPipelineLayoutInfo)
	put32(pli, 20, uint32(len(g.setLayouts)))
	putp(pli, 24, sl)
	if r := vkCall(f.createPipelineLayout, v.dev, uintptr(pli), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
		return nil, vkError("vkCreatePipelineLayout", r)
	}
	g.layout = *h

	vsm, err := v.shaderModule(p.vertex, &m)
	if err != nil {
		return nil, err
	}
	defer vkCall(f.destroyShaderModule, v.dev, vsm, 0)
	fsm, err := v.shaderModule(p.fragment, &m)
	if err != nil {
		return nil, err
	}
	defer vkCall(f.destroyShaderModule, v.dev, fsm, 0)
	stages := m.alloc(96)
	for i, st := range []struct {
		stage  uint32
		module uintptr
		entry  string
	}{{vkStageVertex, vsm, p.vertex.entry}, {vkStageFragment, fsm, p.fragment.entry}} {
		e := unsafe.Add(stages, 48*i)
		put32(e, 0, stShaderStageCreateInfo)
		put32(e, 20, st.stage)
		put64(e, 24, uint64(st.module))
		putp(e, 32, m.cstr(st.entry))
	}

	// Vertex attribute i is read from vertex buffer binding i.
	var attrs []argLayout
	for _, l := range p.vertex.args {
		if l.kind == 'a' {
			attrs = append(attrs, l)
		}
	}
	vb := m.alloc(12 * max(len(attrs), 1))
	va := m.alloc(16 * max(len(attrs), 1))
	for i, l := range attrs {
		b := unsafe.Add(vb, 12*i)
		put32(b, 0, uint32(i))
		put32(b, 4, uint32(4*l.comps))
		a := unsafe.Add(va, 16*i)
		put32(a, 0, uint32(l.location))
		put32(a, 4, uint32(i))
		put32(a, 8, vkAttributeFormat(l))
	}
	vis := m.alloc(48)
	put32(vis, 0, stVertexInputState)
	put32(vis, 20, uint32(len(attrs)))
	putp(vis, 24, vb)
	put32(vis, 32, uint32(len(attrs)))
	putp(vis, 40, va)
	ias := m.alloc(32)
	put32(ias, 0, stInputAssemblyState)
	put32(ias, 20, 3) // VK_PRIMITIVE_TOPOLOGY_TRIANGLE_LIST
	vps := m.alloc(48)
	put32(vps, 0, stViewportState)
	put32(vps, 20, 1)
	put32(vps, 32, 1)
	rs := m.alloc(64)
	put32(rs, 0, stRasterizationState)
	put32(rs, 56, math.Float32bits(1)) // lineWidth
	ms := m.alloc(48)
	put32(ms, 0, stMultisampleState)
	put32(ms, 20, 1) // one sample
	// VkPipelineColorBlendAttachmentState; VK_BLEND_OP_ADD is 0.
	cba := m.alloc(32)
	if bs := blend.state(); bs.enabled {
		put32(cba, 0, 1)
		put32(cba, 4, vkBlendFactors[bs.srcColor])
		put32(cba, 8, vkBlendFactors[bs.dstColor])
		put32(cba, 16, vkBlendFactors[bs.srcAlpha])
		put32(cba, 20, vkBlendFactors[bs.dstAlpha])
	}
	put32(cba, 28, 0xf) // write R, G, B and A
	cbs := m.alloc(56)
	put32(cbs, 0, stColorBlendState)
	put32(cbs, 28, 1)
	putp(cbs, 32, cba)
	dyn := m.alloc(8)
	put32(dyn, 0, 0) // VK_DYNAMIC_STATE_VIEWPORT
	put32(dyn, 4, 1) // VK_DYNAMIC_STATE_SCISSOR
	dss := m.alloc(32)
	put32(dss, 0, stDynamicState)
	put32(dss, 20, 2)
	putp(dss, 24, dyn)
	var zs unsafe.Pointer
	if depth.on() {
		// Without a test, the comparison is Always and depth is still
		// enabled, because Vulkan writes no depth while the test is off.
		zs = m.alloc(104)
		put32(zs, 0, stDepthStencilState)
		put32(zs, 20, 1)
		if depth.Write {
			put32(zs, 24, 1)
		}
		put32(zs, 28, uint32(compareOps[depth.compare()]))
		put32(zs, 100, math.Float32bits(1)) // maxDepthBounds
	}
	gpi := m.alloc(144)
	put32(gpi, 0, stGraphicsPipelineInfo)
	put32(gpi, 20, 2)
	putp(gpi, 24, stages)
	putp(gpi, 32, vis)
	putp(gpi, 40, ias)
	putp(gpi, 56, vps)
	putp(gpi, 64, rs)
	putp(gpi, 72, ms)
	putp(gpi, 80, zs)
	putp(gpi, 88, cbs)
	putp(gpi, 96, dss)
	put64(gpi, 104, uint64(g.layout))
	put64(gpi, 112, uint64(rpass))
	put32(gpi, 136, ^uint32(0)) // basePipelineIndex = -1
	if r := vkCall(f.createGraphicsPipelines, v.dev, 0, 1, uintptr(gpi), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
		return nil, errors.New("gpu: creating the Vulkan pipeline for " + p.vertex.name + " and " + p.fragment.name + ": VkResult " + strconv.Itoa(int(vkResult(r))))
	}
	g.pipeline = *h
	v.gfx[key] = g
	return g, nil
}

func (v *vulkanDevice) draw(dc *drawCall) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	depthOn := dc.depth.on()
	g, err := v.graphics(dc.pipe, dc.depth, dc.blend)
	if err != nil {
		return err
	}
	rpass, err := v.renderPass(depthOn)
	if err != nil {
		return err
	}
	f := &v.f
	var m cmem
	defer m.free()
	var (
		bufs     []*vkBuffer
		imgs     []*vkImage
		samplers []uintptr
		pool     uintptr
		fb       uintptr
	)
	defer func() {
		if fb != 0 {
			vkCall(f.destroyFramebuffer, v.dev, fb, 0)
		}
		if pool != 0 {
			vkCall(f.destroyDescriptorPool, v.dev, pool, 0)
		}
		for _, s := range samplers {
			vkCall(f.destroySampler, v.dev, s, 0)
		}
		for _, im := range imgs {
			v.freeImage(im)
		}
		for _, b := range bufs {
			v.freeBuffer(b)
		}
	}()
	// upload returns a new host-visible buffer holding data.
	upload := func(data []byte, usage uint32) (*vkBuffer, error) {
		b, err := v.newBuffer(len(data), usage, &m)
		if err != nil {
			return nil, err
		}
		bufs = append(bufs, b)
		copy(unsafe.Slice((*byte)(b.data), len(data)), data)
		return b, nil
	}
	h := (*uintptr)(m.alloc(8))

	// The target, and a staging buffer that carries its pixels both ways.
	t := dc.target
	stage, err := upload(t.Pix, vkBufferTransferSrc|vkBufferTransferDst)
	if err != nil {
		return err
	}
	target, err := v.newImage(t.W, t.H, vkImageUsageColor|vkImageUsageTransferSrc|vkImageUsageTransferDst, &m)
	if err != nil {
		return err
	}
	imgs = append(imgs, target)
	view := m.alloc(16)
	put64(view, 0, uint64(target.view))
	nview := uint32(1)
	// The depth buffer, and its own staging buffer.
	var (
		depthStage *vkBuffer
		depthImg   *vkImage
	)
	if depthOn {
		depthStage, err = upload(unsafe.Slice((*byte)(unsafe.Pointer(&t.Depth[0])), 4*len(t.Depth)), vkBufferTransferSrc|vkBufferTransferDst)
		if err != nil {
			return err
		}
		depthImg, err = v.newImageOf(vkFormatD32Sfloat, vkAspectDepth, t.W, t.H, vkImageUsageDepth|vkImageUsageTransferSrc|vkImageUsageTransferDst, &m)
		if err != nil {
			return err
		}
		imgs = append(imgs, depthImg)
		put64(view, 8, uint64(depthImg.view))
		nview = 2
	}
	fbi := m.alloc(64)
	put32(fbi, 0, stFramebufferCreateInfo)
	put64(fbi, 24, uint64(rpass))
	put32(fbi, 32, nview)
	putp(fbi, 40, view)
	put32(fbi, 48, uint32(t.W))
	put32(fbi, 52, uint32(t.H))
	put32(fbi, 56, 1)
	if r := vkCall(f.createFramebuffer, v.dev, uintptr(fbi), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
		return vkError("vkCreateFramebuffer", r)
	}
	fb = *h

	// The resources of both stages, and the descriptor writes for them.
	var (
		textures []vkTexture
		vertex   []uintptr // vertex buffers, in binding order
		counts   = map[int]int{}
		writes   = make([][]func(set uintptr) unsafe.Pointer, len(g.setLayouts))
	)
	for _, st := range []struct {
		s    *program
		vals []any
	}{{dc.pipe.vertex, dc.vertex}, {dc.pipe.fragment, dc.fragment}} {
		for j, l := range st.s.args {
			val := st.vals[j]
			var (
				typ     = vkDescType(l)
				bufInfo unsafe.Pointer
				imgInfo unsafe.Pointer
			)
			switch l.kind {
			case 'a':
				data, n := bufferOf(val)
				b, err := upload(unsafe.Slice((*byte)(data), n*4*l.comps), vkBufferVertex)
				if err != nil {
					return err
				}
				vertex = append(vertex, b.buf)
				continue
			case 'b':
				data, n := bufferOf(val)
				b, err := upload(unsafe.Slice((*byte)(data), n*l.elemSize), vkBufferStorage)
				if err != nil {
					return err
				}
				bufInfo = m.alloc(24)
				put64(bufInfo, 0, uint64(b.buf))
				put64(bufInfo, 16, uint64(vkWholeSize))
			case 'c':
				block := make([]byte, max(l.size, 16))
				src := efaceData(val)
				for _, sg := range l.segs {
					copy(block[sg[1]:sg[1]+sg[2]], unsafe.Slice((*byte)(unsafe.Add(src, sg[0])), sg[2]))
				}
				usage := uint32(vkBufferUniform)
				if l.storage {
					usage = vkBufferStorage
				}
				b, err := upload(block, usage)
				if err != nil {
					return err
				}
				bufInfo = m.alloc(24)
				put64(bufInfo, 0, uint64(b.buf))
				put64(bufInfo, 16, uint64(vkWholeSize))
			case 't':
				tu, err := v.newTexture(textureOf(val), &m)
				if tu.buf != nil {
					bufs = append(bufs, tu.buf)
				}
				if tu.img != nil {
					imgs = append(imgs, tu.img)
				}
				if err != nil {
					return err
				}
				textures = append(textures, tu)
				imgInfo = tu.info(&m)
			case 'm':
				s, err := v.newSampler(val, &m)
				if err != nil {
					return err
				}
				samplers = append(samplers, s)
				imgInfo = samplerInfo(s, &m)
			default:
				continue
			}
			counts[typ]++
			binding := l.bind
			writes[l.group] = append(writes[l.group], func(set uintptr) unsafe.Pointer {
				w := m.alloc(64)
				put32(w, 0, stWriteDescriptorSet)
				put64(w, 16, uint64(set))
				put32(w, 24, uint32(binding))
				put32(w, 32, 1)
				put32(w, 36, uint32(typ))
				putp(w, 40, imgInfo)
				putp(w, 48, bufInfo)
				return w
			})
		}
	}

	// A descriptor set for each bind group that has resources.
	sets := make([]uintptr, len(g.setLayouts))
	if len(counts) > 0 {
		ps := m.alloc(8 * len(counts))
		n := 0
		for typ, c := range counts {
			put32(ps, uintptr(8*n), uint32(typ))
			put32(ps, uintptr(8*n+4), uint32(c))
			n++
		}
		dpi := m.alloc(40)
		put32(dpi, 0, stDescPoolInfo)
		put32(dpi, 20, uint32(len(sets)))
		put32(dpi, 24, uint32(n))
		putp(dpi, 32, ps)
		if r := vkCall(f.createDescriptorPool, v.dev, uintptr(dpi), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
			return vkError("vkCreateDescriptorPool", r)
		}
		pool = *h
		for i := range sets {
			if len(writes[i]) == 0 {
				continue
			}
			sl := m.alloc(8)
			put64(sl, 0, uint64(g.setLayouts[i]))
			dsi := m.alloc(40)
			put32(dsi, 0, stDescSetAllocateInfo)
			put64(dsi, 16, uint64(pool))
			put32(dsi, 24, 1)
			putp(dsi, 32, sl)
			if r := vkCall(f.allocateDescriptorSets, v.dev, uintptr(dsi), uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
				return vkError("vkAllocateDescriptorSets", r)
			}
			sets[i] = *h
			ws := m.alloc(64 * len(writes[i]))
			for k, w := range writes[i] {
				copy(unsafe.Slice((*byte)(unsafe.Add(ws, 64*k)), 64), unsafe.Slice((*byte)(w(sets[i])), 64))
			}
			vkCall(f.updateDescriptorSets, v.dev, uintptr(len(writes[i])), uintptr(ws), 0, 0)
		}
	}

	// Record: upload the textures and the target, draw, copy the target
	// back into the staging buffer.
	cb, err := v.begin(&m)
	if err != nil {
		return err
	}
	v.uploadTextures(cb, textures, vkPipeStageVertexShader|vkPipeStageFragmentShader, &m)
	v.imageBarrier(cb, target.img, &m, vkPipeStageTop, vkPipeStageTransfer, 0, vkAccessTransferWrite, vkLayoutUndefined, vkLayoutTransferDst)
	vkCall(f.cmdCopyBufferToImage, cb, stage.buf, target.img, vkLayoutTransferDst, 1, uintptr(copyRegion(t.W, t.H, &m)))
	v.imageBarrier(cb, target.img, &m, vkPipeStageTransfer, vkPipeStageColorOutput, vkAccessTransferWrite, vkAccessColorRead|vkAccessColorWrite, vkLayoutTransferDst, vkLayoutColorAttachment)
	if depthOn {
		v.aspectBarrier(cb, depthImg.img, vkAspectDepth, &m, vkPipeStageTop, vkPipeStageTransfer, 0, vkAccessTransferWrite, vkLayoutUndefined, vkLayoutTransferDst)
		vkCall(f.cmdCopyBufferToImage, cb, depthStage.buf, depthImg.img, vkLayoutTransferDst, 1, uintptr(copyAspect(vkAspectDepth, t.W, t.H, &m)))
		v.aspectBarrier(cb, depthImg.img, vkAspectDepth, &m, vkPipeStageTransfer, vkPipeStageFragmentTests, vkAccessTransferWrite, vkAccessDepthRead|vkAccessDepthWrite, vkLayoutTransferDst, vkLayoutDepthAttachment)
	}

	rbi := m.alloc(64)
	put32(rbi, 0, stRenderPassBeginInfo)
	put64(rbi, 16, uint64(rpass))
	put64(rbi, 24, uint64(fb))
	put32(rbi, 40, uint32(t.W))
	put32(rbi, 44, uint32(t.H))
	vkCall(f.cmdBeginRenderPass, cb, uintptr(rbi), 0)
	vkCall(f.cmdBindPipeline, cb, vkBindPointGraphics, g.pipeline)
	vp := m.alloc(24)
	put32(vp, 8, math.Float32bits(float32(t.W)))
	put32(vp, 12, math.Float32bits(float32(t.H)))
	put32(vp, 20, math.Float32bits(1)) // maxDepth
	vkCall(f.cmdSetViewport, cb, 0, 1, uintptr(vp))
	sc := m.alloc(16)
	put32(sc, 8, uint32(t.W))
	put32(sc, 12, uint32(t.H))
	vkCall(f.cmdSetScissor, cb, 0, 1, uintptr(sc))
	for i, set := range sets {
		if set != 0 {
			sp := m.alloc(8)
			put64(sp, 0, uint64(set))
			vkCall(f.cmdBindDescriptorSets, cb, vkBindPointGraphics, g.layout, uintptr(i), 1, uintptr(sp), 0, 0)
		}
	}
	if len(vertex) > 0 {
		vbs := m.alloc(8 * len(vertex))
		offs := m.alloc(8 * len(vertex))
		for i, b := range vertex {
			put64(vbs, uintptr(8*i), uint64(b))
		}
		vkCall(f.cmdBindVertexBuffers, cb, 0, uintptr(len(vertex)), uintptr(vbs), uintptr(offs))
	}
	vkCall(f.cmdDraw, cb, uintptr(dc.vertices), uintptr(dc.instances), 0, 0)
	vkCall(f.cmdEndRenderPass, cb)

	v.imageBarrier(cb, target.img, &m, vkPipeStageColorOutput, vkPipeStageTransfer, vkAccessColorWrite, vkAccessTransferRead, vkLayoutColorAttachment, vkLayoutTransferSrc)
	vkCall(f.cmdCopyImageToBuffer, cb, target.img, vkLayoutTransferSrc, stage.buf, 1, uintptr(copyRegion(t.W, t.H, &m)))
	if depthOn {
		v.aspectBarrier(cb, depthImg.img, vkAspectDepth, &m, vkPipeStageFragmentTests, vkPipeStageTransfer, vkAccessDepthWrite, vkAccessTransferRead, vkLayoutDepthAttachment, vkLayoutTransferSrc)
		vkCall(f.cmdCopyImageToBuffer, cb, depthImg.img, vkLayoutTransferSrc, depthStage.buf, 1, uintptr(copyAspect(vkAspectDepth, t.W, t.H, &m)))
	}
	mb := m.alloc(24)
	put32(mb, 0, stMemoryBarrier)
	put32(mb, 16, vkAccessTransferWrite)
	put32(mb, 20, vkAccessHostRead)
	vkCall(f.cmdPipelineBarrier, cb, vkPipeStageTransfer, vkPipeStageHost, 0, 1, uintptr(mb), 0, 0, 0, 0)
	if err := v.submit(cb, "drawing with "+dc.pipe.vertex.name+" and "+dc.pipe.fragment.name, &m); err != nil {
		return err
	}
	copy(t.Pix, unsafe.Slice((*byte)(stage.data), len(t.Pix)))
	if depthOn && dc.depth.Write {
		copy(t.Depth, unsafe.Slice((*float32)(depthStage.data), len(t.Depth)))
	}
	return nil
}
