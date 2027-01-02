// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build (linux && cgo) || windows

package gpu

import (
	"errors"
	"runtime"
	"strconv"
	"sync"
	"unsafe"
)

// The Vulkan device loads the Vulkan loader at run time (libvulkan.so.1,
// vulkan-1.dll), so a program that never asks for Vulkan does not need
// it installed. vkLoad and vkCall, in vulkan_linux.go and
// vulkan_windows.go, find vkGetInstanceProcAddr and call C functions;
// everything else, including every Vulkan struct, is built here. The
// struct offsets are those of 64-bit platforms, the only ones Vulkan()
// supports.

// Vulkan structure types, enums and flags used below.
const (
	vkSuccess             = 0
	vkNotReady            = 1
	vkTimeout             = 2
	vkIncomplete          = 5
	vkErrIncompatibleDrv  = -9
	vkAPIVersion11        = 1<<22 | 1<<12
	vkQueueCompute        = 0x2
	vkMemHostVisible      = 0x2
	vkMemHostCoherent     = 0x4
	vkBufferStorage       = 0x20
	vkDescStorageBuffer   = 7
	vkStageCompute        = 0x20
	vkBindPointCompute    = 1
	vkPipeStageCompute    = 0x800
	vkPipeStageHost       = 0x4000
	vkAccessShaderWrite   = 0x40
	vkAccessHostRead      = 0x2000
	vkCmdPoolReset        = 0x2
	vkWholeSize           = ^uintptr(0)
	vkDeviceTypeIntegrate = 1
	vkDeviceTypeDiscrete  = 2
	vkDeviceTypeVirtual   = 3
	vkDeviceTypeCPU       = 4
)

const (
	stApplicationInfo        = 0
	stInstanceCreateInfo     = 1
	stDeviceQueueCreateInfo  = 2
	stDeviceCreateInfo       = 3
	stSubmitInfo             = 4
	stMemoryAllocateInfo     = 5
	stFenceCreateInfo        = 8
	stBufferCreateInfo       = 12
	stShaderModuleCreateInfo = 16
	stShaderStageCreateInfo  = 18
	stComputePipelineInfo    = 29
	stPipelineLayoutInfo     = 30
	stDescSetLayoutInfo      = 32
	stDescPoolInfo           = 33
	stDescSetAllocateInfo    = 34
	stWriteDescriptorSet     = 35
	stCommandPoolCreateInfo  = 39
	stCommandBufferAllocInfo = 40
	stCommandBufferBeginInfo = 42
	stMemoryBarrier          = 46
)

// cmem is memory handed to Vulkan: Go memory that stays in place, and
// alive, until free is called.
type cmem struct {
	pin runtime.Pinner
}

// alloc returns n zeroed bytes, 8-byte aligned.
func (m *cmem) alloc(n int) unsafe.Pointer {
	b := make([]uint64, (n+7)/8+1)
	m.pin.Pin(&b[0])
	return unsafe.Pointer(&b[0])
}

func (m *cmem) cstr(s string) unsafe.Pointer {
	p := m.alloc(len(s) + 1)
	copy(unsafe.Slice((*byte)(p), len(s)), s)
	return p
}

func (m *cmem) free() { m.pin.Unpin() }

func put32(p unsafe.Pointer, off uintptr, v uint32) { *(*uint32)(unsafe.Add(p, off)) = v }
func put64(p unsafe.Pointer, off uintptr, v uint64) { *(*uint64)(unsafe.Add(p, off)) = v }
func putp(p unsafe.Pointer, off uintptr, v unsafe.Pointer) {
	*(*uintptr)(unsafe.Add(p, off)) = uintptr(v)
}
func get32(p unsafe.Pointer, off uintptr) uint32 { return *(*uint32)(unsafe.Add(p, off)) }
func getp(p unsafe.Pointer, off uintptr) uintptr { return *(*uintptr)(unsafe.Add(p, off)) }

// vkResult is the VkResult a Vulkan function returned in r.
func vkResult(r uintptr) int32 { return int32(uint32(r)) }

func vkError(what string, r uintptr) error {
	return errors.New("gpu: Vulkan " + what + " failed: VkResult " + strconv.Itoa(int(vkResult(r))))
}

type vkFuncs struct {
	// instance
	destroyInstance, enumeratePhysicalDevices, getPhysicalDeviceProperties,
	getPhysicalDeviceQueueFamilyProperties, getPhysicalDeviceMemoryProperties,
	createDevice, getDeviceProcAddr uintptr
	// device
	getDeviceQueue, createBuffer, destroyBuffer, getBufferMemoryRequirements,
	allocateMemory, freeMemory, bindBufferMemory, mapMemory, unmapMemory,
	createShaderModule, destroyShaderModule, createDescriptorSetLayout,
	createPipelineLayout, createComputePipelines, createDescriptorPool,
	destroyDescriptorPool, allocateDescriptorSets, updateDescriptorSets,
	createCommandPool, allocateCommandBuffers, resetCommandBuffer,
	beginCommandBuffer, endCommandBuffer, cmdBindPipeline,
	cmdBindDescriptorSets, cmdDispatch, cmdPipelineBarrier, queueSubmit,
	createFence, resetFences, waitForFences,
	// drawing
	createImage, destroyImage, getImageMemoryRequirements, bindImageMemory,
	createImageView, destroyImageView, createSampler, destroySampler,
	createRenderPass, createFramebuffer, destroyFramebuffer,
	createGraphicsPipelines, cmdBeginRenderPass, cmdEndRenderPass, cmdDraw,
	cmdBindVertexBuffers, cmdCopyBufferToImage, cmdCopyImageToBuffer,
	cmdSetViewport, cmdSetScissor uintptr
}

type vkPipeline struct {
	setLayout, layout, pipeline uintptr
	nbind                       int // number of bindings
}

type vulkanDevice struct {
	f        vkFuncs
	instance uintptr
	phys     uintptr
	dev      uintptr
	queue    uintptr
	family   uint32
	memType  uint32    // a host-visible, host-coherent memory type
	memFlags []uint32  // the property flags of every memory type
	canDraw  bool      // the queue can draw
	maxCount [3]uint32 // maxComputeWorkGroupCount
	maxSize  [3]uint32 // maxComputeWorkGroupSize
	maxInvoc uint32    // maxComputeWorkGroupInvocations

	mu        sync.Mutex // guards everything below and the queue
	pipelines map[*program]*vkPipeline
	gfx       map[vkGraphicsKey]*vkGraphics
	rpass     uintptr // the render pass of every draw, made by the first
	rpassZ    uintptr // the same with a depth attachment
	cmdPool   uintptr
	cmdBuf    uintptr
	fence     uintptr
}

var (
	vulkanOnce sync.Once
	vulkanDev  *Device
	vulkanErr  error
)

// Vulkan returns a Vulkan device: the first discrete GPU, or else the
// first integrated, virtual or CPU device, that supports Vulkan 1.1
// and compute. It draws too when the device has a queue family that
// does both graphics and compute, as every GPU does. It loads the Vulkan
// loader (libvulkan.so.1 on Linux, vulkan-1.dll on Windows) the first
// time it is called, and returns an error if there is no loader or no
// such device. On Linux it needs cgo, because a Vulkan driver runs as C
// code inside the process.
func Vulkan() (*Device, error) {
	vulkanOnce.Do(func() {
		vulkanDev, vulkanErr = openVulkan()
	})
	return vulkanDev, vulkanErr
}

func openVulkan() (*Device, error) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		return nil, errors.New("gpu: Vulkan is only supported on 64-bit platforms")
	}
	gipa, err := vkLoad()
	if err != nil {
		return nil, err
	}
	var m cmem
	defer m.free()
	proc := func(inst uintptr, name string) uintptr {
		return vkCall(gipa, inst, uintptr(m.cstr(name)))
	}

	// The loader must support Vulkan 1.1, which SPIR-V 1.3 needs.
	if ev := proc(0, "vkEnumerateInstanceVersion"); ev != 0 {
		ver := (*uint32)(m.alloc(4))
		if r := vkCall(ev, uintptr(unsafe.Pointer(ver))); vkResult(r) != vkSuccess || *ver < vkAPIVersion11 {
			return nil, errors.New("gpu: the Vulkan loader does not support Vulkan 1.1")
		}
	} else {
		return nil, errors.New("gpu: the Vulkan loader does not support Vulkan 1.1")
	}
	createInstance := proc(0, "vkCreateInstance")
	if createInstance == 0 {
		return nil, errors.New("gpu: no vkCreateInstance in the Vulkan loader")
	}
	app := m.alloc(48)
	put32(app, 0, stApplicationInfo)
	putp(app, 32, m.cstr("forgo"))
	put32(app, 44, vkAPIVersion11)
	ici := m.alloc(64)
	put32(ici, 0, stInstanceCreateInfo)
	putp(ici, 24, app)
	instp := (*uintptr)(m.alloc(8))
	if r := vkCall(createInstance, uintptr(ici), 0, uintptr(unsafe.Pointer(instp))); vkResult(r) != vkSuccess {
		if vkResult(r) == vkErrIncompatibleDrv {
			return nil, errors.New("gpu: no Vulkan driver")
		}
		return nil, vkError("vkCreateInstance", r)
	}
	v := &vulkanDevice{instance: *instp, pipelines: map[*program]*vkPipeline{}, gfx: map[vkGraphicsKey]*vkGraphics{}}
	ok := false
	defer func() {
		if !ok && v.f.destroyInstance != 0 {
			vkCall(v.f.destroyInstance, v.instance, 0)
		}
	}()
	f := &v.f
	for _, e := range []struct {
		p    *uintptr
		name string
	}{
		{&f.destroyInstance, "vkDestroyInstance"},
		{&f.enumeratePhysicalDevices, "vkEnumeratePhysicalDevices"},
		{&f.getPhysicalDeviceProperties, "vkGetPhysicalDeviceProperties"},
		{&f.getPhysicalDeviceQueueFamilyProperties, "vkGetPhysicalDeviceQueueFamilyProperties"},
		{&f.getPhysicalDeviceMemoryProperties, "vkGetPhysicalDeviceMemoryProperties"},
		{&f.createDevice, "vkCreateDevice"},
		{&f.getDeviceProcAddr, "vkGetDeviceProcAddr"},
	} {
		if *e.p = proc(v.instance, e.name); *e.p == 0 {
			return nil, errors.New("gpu: no " + e.name + " in the Vulkan loader")
		}
	}

	name, err := v.pickDevice(&m)
	if err != nil {
		return nil, err
	}

	// One queue, which can draw too when the device has such a family.
	prio := (*float32)(m.alloc(4))
	*prio = 1
	qci := m.alloc(40)
	put32(qci, 0, stDeviceQueueCreateInfo)
	put32(qci, 20, v.family)
	put32(qci, 24, 1)
	putp(qci, 32, unsafe.Pointer(prio))
	dci := m.alloc(72)
	put32(dci, 0, stDeviceCreateInfo)
	put32(dci, 20, 1)
	putp(dci, 24, qci)
	devp := (*uintptr)(m.alloc(8))
	if r := vkCall(f.createDevice, v.phys, uintptr(dci), 0, uintptr(unsafe.Pointer(devp))); vkResult(r) != vkSuccess {
		return nil, vkError("vkCreateDevice", r)
	}
	v.dev = *devp
	dproc := func(name string) uintptr {
		return vkCall(f.getDeviceProcAddr, v.dev, uintptr(m.cstr(name)))
	}
	for _, e := range []struct {
		p    *uintptr
		name string
	}{
		{&f.getDeviceQueue, "vkGetDeviceQueue"},
		{&f.createBuffer, "vkCreateBuffer"},
		{&f.destroyBuffer, "vkDestroyBuffer"},
		{&f.getBufferMemoryRequirements, "vkGetBufferMemoryRequirements"},
		{&f.allocateMemory, "vkAllocateMemory"},
		{&f.freeMemory, "vkFreeMemory"},
		{&f.bindBufferMemory, "vkBindBufferMemory"},
		{&f.mapMemory, "vkMapMemory"},
		{&f.unmapMemory, "vkUnmapMemory"},
		{&f.createShaderModule, "vkCreateShaderModule"},
		{&f.destroyShaderModule, "vkDestroyShaderModule"},
		{&f.createDescriptorSetLayout, "vkCreateDescriptorSetLayout"},
		{&f.createPipelineLayout, "vkCreatePipelineLayout"},
		{&f.createComputePipelines, "vkCreateComputePipelines"},
		{&f.createDescriptorPool, "vkCreateDescriptorPool"},
		{&f.destroyDescriptorPool, "vkDestroyDescriptorPool"},
		{&f.allocateDescriptorSets, "vkAllocateDescriptorSets"},
		{&f.updateDescriptorSets, "vkUpdateDescriptorSets"},
		{&f.createCommandPool, "vkCreateCommandPool"},
		{&f.allocateCommandBuffers, "vkAllocateCommandBuffers"},
		{&f.resetCommandBuffer, "vkResetCommandBuffer"},
		{&f.beginCommandBuffer, "vkBeginCommandBuffer"},
		{&f.endCommandBuffer, "vkEndCommandBuffer"},
		{&f.cmdBindPipeline, "vkCmdBindPipeline"},
		{&f.cmdBindDescriptorSets, "vkCmdBindDescriptorSets"},
		{&f.cmdDispatch, "vkCmdDispatch"},
		{&f.cmdPipelineBarrier, "vkCmdPipelineBarrier"},
		{&f.queueSubmit, "vkQueueSubmit"},
		{&f.createFence, "vkCreateFence"},
		{&f.resetFences, "vkResetFences"},
		{&f.waitForFences, "vkWaitForFences"},
		{&f.createImage, "vkCreateImage"},
		{&f.destroyImage, "vkDestroyImage"},
		{&f.getImageMemoryRequirements, "vkGetImageMemoryRequirements"},
		{&f.bindImageMemory, "vkBindImageMemory"},
		{&f.createImageView, "vkCreateImageView"},
		{&f.destroyImageView, "vkDestroyImageView"},
		{&f.createSampler, "vkCreateSampler"},
		{&f.destroySampler, "vkDestroySampler"},
		{&f.createRenderPass, "vkCreateRenderPass"},
		{&f.createFramebuffer, "vkCreateFramebuffer"},
		{&f.destroyFramebuffer, "vkDestroyFramebuffer"},
		{&f.createGraphicsPipelines, "vkCreateGraphicsPipelines"},
		{&f.cmdBeginRenderPass, "vkCmdBeginRenderPass"},
		{&f.cmdEndRenderPass, "vkCmdEndRenderPass"},
		{&f.cmdDraw, "vkCmdDraw"},
		{&f.cmdBindVertexBuffers, "vkCmdBindVertexBuffers"},
		{&f.cmdCopyBufferToImage, "vkCmdCopyBufferToImage"},
		{&f.cmdCopyImageToBuffer, "vkCmdCopyImageToBuffer"},
		{&f.cmdSetViewport, "vkCmdSetViewport"},
		{&f.cmdSetScissor, "vkCmdSetScissor"},
	} {
		if *e.p = dproc(e.name); *e.p == 0 {
			return nil, errors.New("gpu: no " + e.name + " in the Vulkan driver")
		}
	}
	qp := (*uintptr)(m.alloc(8))
	vkCall(f.getDeviceQueue, v.dev, uintptr(v.family), 0, uintptr(unsafe.Pointer(qp)))
	v.queue = *qp

	// A command pool, one reusable command buffer and a fence.
	cpi := m.alloc(24)
	put32(cpi, 0, stCommandPoolCreateInfo)
	put32(cpi, 16, vkCmdPoolReset)
	put32(cpi, 20, v.family)
	h := (*uintptr)(m.alloc(8))
	if r := vkCall(f.createCommandPool, v.dev, uintptr(cpi), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
		return nil, vkError("vkCreateCommandPool", r)
	}
	v.cmdPool = *h
	cai := m.alloc(32)
	put32(cai, 0, stCommandBufferAllocInfo)
	put64(cai, 16, uint64(v.cmdPool))
	put32(cai, 28, 1)
	if r := vkCall(f.allocateCommandBuffers, v.dev, uintptr(cai), uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
		return nil, vkError("vkAllocateCommandBuffers", r)
	}
	v.cmdBuf = *h
	fci := m.alloc(24)
	put32(fci, 0, stFenceCreateInfo)
	if r := vkCall(f.createFence, v.dev, uintptr(fci), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
		return nil, vkError("vkCreateFence", r)
	}
	v.fence = *h
	ok = true
	d := &Device{name: "vulkan: " + name, run: v.run, compile: v.compile, textures: true}
	if v.canDraw {
		d.draw = v.draw
	}
	return d, nil
}

// pickDevice chooses the physical device, its compute queue family
// (preferring one that can draw too) and a host-visible, coherent memory
// type, and returns the device's name.
func (v *vulkanDevice) pickDevice(m *cmem) (string, error) {
	f := &v.f
	n := (*uint32)(m.alloc(4))
	if r := vkCall(f.enumeratePhysicalDevices, v.instance, uintptr(unsafe.Pointer(n)), 0); vkResult(r) != vkSuccess && vkResult(r) != vkIncomplete {
		return "", vkError("vkEnumeratePhysicalDevices", r)
	}
	if *n == 0 {
		return "", errors.New("gpu: no Vulkan device")
	}
	devs := m.alloc(8 * int(*n))
	if r := vkCall(f.enumeratePhysicalDevices, v.instance, uintptr(unsafe.Pointer(n)), uintptr(devs)); vkResult(r) != vkSuccess && vkResult(r) != vkIncomplete {
		return "", vkError("vkEnumeratePhysicalDevices", r)
	}
	rank := map[uint32]int{vkDeviceTypeDiscrete: 4, vkDeviceTypeIntegrate: 3, vkDeviceTypeVirtual: 2, vkDeviceTypeCPU: 1}
	best, bestRank := -1, -1
	var bestName string
	props := m.alloc(1024) // VkPhysicalDeviceProperties is 824 bytes
	qn := (*uint32)(m.alloc(4))
	mem := m.alloc(520) // VkPhysicalDeviceMemoryProperties
	for i := 0; i < int(*n); i++ {
		pd := getp(devs, uintptr(8*i))
		vkCall(f.getPhysicalDeviceProperties, pd, uintptr(props))
		if get32(props, 0) < vkAPIVersion11 {
			continue
		}
		r := rank[get32(props, 16)]
		if r <= bestRank {
			continue
		}
		vkCall(f.getPhysicalDeviceQueueFamilyProperties, pd, uintptr(unsafe.Pointer(qn)), 0)
		qf := m.alloc(24 * int(*qn))
		vkCall(f.getPhysicalDeviceQueueFamilyProperties, pd, uintptr(unsafe.Pointer(qn)), uintptr(qf))
		family, graphics := -1, false
		for q := 0; q < int(*qn); q++ {
			flags := get32(qf, uintptr(24*q))
			if flags&vkQueueCompute == 0 || get32(qf, uintptr(24*q+4)) == 0 {
				continue
			}
			if family < 0 {
				family = q
			}
			if flags&vkQueueGraphics != 0 {
				family, graphics = q, true
				break
			}
		}
		if family < 0 {
			continue
		}
		vkCall(f.getPhysicalDeviceMemoryProperties, pd, uintptr(mem))
		memType := -1
		for t := 0; t < int(get32(mem, 0)) && t < 32; t++ {
			const want = vkMemHostVisible | vkMemHostCoherent
			if get32(mem, uintptr(4+8*t))&want == want {
				memType = t
				break
			}
		}
		if memType < 0 {
			continue
		}
		best, bestRank = i, r
		v.phys = pd
		v.family = uint32(family)
		v.memType = uint32(memType)
		v.canDraw = graphics
		v.memFlags = v.memFlags[:0]
		for t := 0; t < int(get32(mem, 0)) && t < 32; t++ {
			v.memFlags = append(v.memFlags, get32(mem, uintptr(4+8*t)))
		}
		// VkPhysicalDeviceLimits starts at offset 296.
		const limits = 296
		for d := range 3 {
			v.maxCount[d] = get32(props, uintptr(limits+220+4*d))
			v.maxSize[d] = get32(props, uintptr(limits+236+4*d))
		}
		v.maxInvoc = get32(props, limits+232)
		name := unsafe.Slice((*byte)(unsafe.Add(props, 20)), 256)
		for j, c := range name {
			if c == 0 {
				name = name[:j]
				break
			}
		}
		bestName = string(name)
	}
	if best < 0 {
		return "", errors.New("gpu: no Vulkan 1.1 device with compute")
	}
	return bestName, nil
}

// shaderModule creates a shader module from p's SPIR-V.
func (v *vulkanDevice) shaderModule(p *program, m *cmem) (uintptr, error) {
	code := p.fields["spirv"]
	if len(code) == 0 || len(code)%4 != 0 {
		return 0, errors.New("gpu: no SPIR-V for " + p.name)
	}
	words := m.alloc(len(code))
	copy(unsafe.Slice((*byte)(words), len(code)), code)
	smi := m.alloc(40)
	put32(smi, 0, stShaderModuleCreateInfo)
	put64(smi, 24, uint64(len(code)))
	putp(smi, 32, words)
	h := (*uintptr)(m.alloc(8))
	if r := vkCall(v.f.createShaderModule, v.dev, uintptr(smi), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
		return 0, errors.New("gpu: compiling " + p.name + " for Vulkan: vkCreateShaderModule returned VkResult " + strconv.Itoa(int(vkResult(r))))
	}
	return *h, nil
}

func (v *vulkanDevice) compile(p *program) error {
	var m cmem
	defer m.free()
	sm, err := v.shaderModule(p, &m)
	if err == nil {
		vkCall(v.f.destroyShaderModule, v.dev, sm, 0)
	}
	return err
}

// pipeline returns p's compute pipeline. v.mu is held.
func (v *vulkanDevice) pipeline(p *program) (*vkPipeline, error) {
	if pl := v.pipelines[p]; pl != nil {
		return pl, nil
	}
	var m cmem
	defer m.free()
	f := &v.f
	// A kernel's bindings are in set 0: a storage buffer for each
	// Buffer parameter, a sampled image for each Texture2D and a sampler
	// for each Sampler, then the read-only parameter block, a storage
	// buffer too.
	type binding struct{ at, typ int }
	var bindings []binding
	for _, l := range p.args {
		switch {
		case l.buffer:
			bindings = append(bindings, binding{l.binding, vkDescStorageBuffer})
		case l.kind == 't':
			bindings = append(bindings, binding{l.binding, vkDescSampledImage})
		case l.kind == 'm':
			bindings = append(bindings, binding{l.binding, vkDescSampler})
		}
	}
	if p.params > 0 {
		bindings = append(bindings, binding{p.paramsAt, vkDescStorageBuffer})
	}
	lb := m.alloc(24 * max(len(bindings), 1))
	for i, b := range bindings {
		put32(lb, uintptr(24*i), uint32(b.at))
		put32(lb, uintptr(24*i+4), uint32(b.typ))
		put32(lb, uintptr(24*i+8), 1)
		put32(lb, uintptr(24*i+12), vkStageCompute)
	}
	dli := m.alloc(32)
	put32(dli, 0, stDescSetLayoutInfo)
	put32(dli, 20, uint32(len(bindings)))
	putp(dli, 24, lb)
	pl := &vkPipeline{nbind: len(bindings)}
	h := (*uintptr)(m.alloc(8))
	if r := vkCall(f.createDescriptorSetLayout, v.dev, uintptr(dli), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
		return nil, vkError("vkCreateDescriptorSetLayout", r)
	}
	pl.setLayout = *h
	pli := m.alloc(48)
	put32(pli, 0, stPipelineLayoutInfo)
	put32(pli, 20, 1)
	sl := m.alloc(8)
	put64(sl, 0, uint64(pl.setLayout))
	putp(pli, 24, sl)
	if r := vkCall(f.createPipelineLayout, v.dev, uintptr(pli), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
		return nil, vkError("vkCreatePipelineLayout", r)
	}
	pl.layout = *h
	sm, err := v.shaderModule(p, &m)
	if err != nil {
		return nil, err
	}
	defer vkCall(f.destroyShaderModule, v.dev, sm, 0)
	cpi := m.alloc(96)
	put32(cpi, 0, stComputePipelineInfo)
	put32(cpi, 24, stShaderStageCreateInfo) // stage.sType
	put32(cpi, 24+20, vkStageCompute)       // stage.stage
	put64(cpi, 24+24, uint64(sm))           // stage.module
	putp(cpi, 24+32, m.cstr(p.entry))       // stage.pName
	put64(cpi, 72, uint64(pl.layout))
	put32(cpi, 88, ^uint32(0)) // basePipelineIndex = -1
	if r := vkCall(f.createComputePipelines, v.dev, 0, 1, uintptr(cpi), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
		return nil, errors.New("gpu: creating the Vulkan pipeline for " + p.name + ": VkResult " + strconv.Itoa(int(vkResult(r))))
	}
	pl.pipeline = *h
	v.pipelines[p] = pl
	return pl, nil
}

// vkBuffer is a host-visible storage buffer and its mapped memory.
type vkBuffer struct {
	buf, mem uintptr
	data     unsafe.Pointer
	size     int
}

// newBuffer returns a host-visible buffer of size bytes for usage.
func (v *vulkanDevice) newBuffer(size int, usage uint32, m *cmem) (*vkBuffer, error) {
	f := &v.f
	size = max(size, 16)
	bci := m.alloc(56)
	put32(bci, 0, stBufferCreateInfo)
	put64(bci, 24, uint64(size))
	put32(bci, 32, usage)
	h := (*uintptr)(m.alloc(8))
	if r := vkCall(f.createBuffer, v.dev, uintptr(bci), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
		return nil, vkError("vkCreateBuffer", r)
	}
	b := &vkBuffer{buf: *h, size: size}
	req := m.alloc(24)
	vkCall(f.getBufferMemoryRequirements, v.dev, b.buf, uintptr(req))
	if get32(req, 16)&(1<<v.memType) == 0 {
		v.freeBuffer(b)
		return nil, errors.New("gpu: no host-visible Vulkan memory for a buffer")
	}
	mai := m.alloc(32)
	put32(mai, 0, stMemoryAllocateInfo)
	put64(mai, 16, *(*uint64)(req))
	put32(mai, 24, v.memType)
	if r := vkCall(f.allocateMemory, v.dev, uintptr(mai), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
		v.freeBuffer(b)
		return nil, vkError("vkAllocateMemory", r)
	}
	b.mem = *h
	if r := vkCall(f.bindBufferMemory, v.dev, b.buf, b.mem, 0); vkResult(r) != vkSuccess {
		v.freeBuffer(b)
		return nil, vkError("vkBindBufferMemory", r)
	}
	if r := vkCall(f.mapMemory, v.dev, b.mem, 0, vkWholeSize, 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
		v.freeBuffer(b)
		return nil, vkError("vkMapMemory", r)
	}
	b.data = unsafe.Pointer(*h)
	return b, nil
}

func (v *vulkanDevice) freeBuffer(b *vkBuffer) {
	if b.data != nil {
		vkCall(v.f.unmapMemory, v.dev, b.mem)
	}
	if b.buf != 0 {
		vkCall(v.f.destroyBuffer, v.dev, b.buf, 0)
	}
	if b.mem != 0 {
		vkCall(v.f.freeMemory, v.dev, b.mem, 0)
	}
}

func (v *vulkanDevice) run(p *program, groups Size, args []arg, call func()) error {
	wg := p.workgroup
	if wg[0] > v.maxSize[0] || wg[1] > v.maxSize[1] || wg[2] > v.maxSize[2] || wg[0]*wg[1]*wg[2] > v.maxInvoc {
		return errors.New("gpu: " + p.name + "'s workgroup is larger than this Vulkan device supports")
	}
	if groups.X > v.maxCount[0] || groups.Y > v.maxCount[1] || groups.Z > v.maxCount[2] {
		return errors.New("gpu: launching " + p.name + " needs more workgroups than this Vulkan device supports")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	pl, err := v.pipeline(p)
	if err != nil {
		return err
	}
	f := &v.f
	var m cmem
	defer m.free()

	// One buffer per Buffer argument, plus the parameter block.
	type binding struct {
		at  int
		buf *vkBuffer
		dst unsafe.Pointer // the host slice to copy results back to
		n   int
	}
	var (
		binds    []binding
		textures []vkTexture
		samplers []uintptr
		images   []imageBinding // the textures' and samplers' bindings
	)
	defer func() {
		for _, s := range samplers {
			vkCall(f.destroySampler, v.dev, s, 0)
		}
		for _, tu := range textures {
			if tu.img != nil {
				v.freeImage(tu.img)
			}
			if tu.buf != nil {
				v.freeBuffer(tu.buf)
			}
		}
		for _, b := range binds {
			v.freeBuffer(b.buf)
		}
	}()
	block := make([]byte, max(p.params, 16))
	nbuf := 0
	for i, l := range p.args {
		a := args[i]
		switch l.kind {
		case 't':
			tex := (*Texture2D)(a.p).tex
			if tex == nil {
				return errors.New("gpu: parameter " + strconv.Itoa(i) + " of " + p.name + " needs a texture made by NewTexture2D")
			}
			tu, err := v.newTexture(tex, &m)
			if tu.buf != nil || tu.img != nil {
				textures = append(textures, tu)
			}
			if err != nil {
				return err
			}
			images = append(images, imageBinding{l.binding, vkDescSampledImage, tu.info(&m)})
			continue
		case 'm':
			s, err := v.newSampler(*(*Sampler)(a.p), &m)
			if err != nil {
				return err
			}
			samplers = append(samplers, s)
			images = append(images, imageBinding{l.binding, vkDescSampler, samplerInfo(s, &m)})
			continue
		}
		if l.buffer {
			h := (*sliceHeader)(a.p)
			n := h.len * l.elemSize
			b, err := v.newBuffer(n, vkBufferStorage, &m)
			if err != nil {
				return err
			}
			copy(unsafe.Slice((*byte)(b.data), n), unsafe.Slice((*byte)(h.data), n))
			binds = append(binds, binding{l.binding, b, h.data, n})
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
		b, err := v.newBuffer(p.params, vkBufferStorage, &m)
		if err != nil {
			return err
		}
		copy(unsafe.Slice((*byte)(b.data), p.params), block[:p.params])
		binds = append(binds, binding{at: p.paramsAt, buf: b})
	}

	// A descriptor set pointing at them.
	h := (*uintptr)(m.alloc(8))
	var set uintptr
	if nw := len(binds) + len(images); nw > 0 {
		counts := map[int]int{}
		if len(binds) > 0 {
			counts[vkDescStorageBuffer] = len(binds)
		}
		for _, ib := range images {
			counts[ib.typ]++
		}
		ps := m.alloc(8 * len(counts))
		n := 0
		for typ, c := range counts {
			put32(ps, uintptr(8*n), uint32(typ))
			put32(ps, uintptr(8*n+4), uint32(c))
			n++
		}
		dpi := m.alloc(40)
		put32(dpi, 0, stDescPoolInfo)
		put32(dpi, 20, 1)
		put32(dpi, 24, uint32(n))
		putp(dpi, 32, ps)
		if r := vkCall(f.createDescriptorPool, v.dev, uintptr(dpi), 0, uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
			return vkError("vkCreateDescriptorPool", r)
		}
		pool := *h
		defer vkCall(f.destroyDescriptorPool, v.dev, pool, 0)
		sl := m.alloc(8)
		put64(sl, 0, uint64(pl.setLayout))
		dsi := m.alloc(40)
		put32(dsi, 0, stDescSetAllocateInfo)
		put64(dsi, 16, uint64(pool))
		put32(dsi, 24, 1)
		putp(dsi, 32, sl)
		if r := vkCall(f.allocateDescriptorSets, v.dev, uintptr(dsi), uintptr(unsafe.Pointer(h))); vkResult(r) != vkSuccess {
			return vkError("vkAllocateDescriptorSets", r)
		}
		set = *h
		infos := m.alloc(24 * max(len(binds), 1))
		writes := m.alloc(64 * nw)
		for i, b := range binds {
			info := unsafe.Add(infos, 24*i)
			put64(info, 0, uint64(b.buf.buf))
			put64(info, 16, uint64(vkWholeSize))
			w := unsafe.Add(writes, 64*i)
			put32(w, 0, stWriteDescriptorSet)
			put64(w, 16, uint64(set))
			put32(w, 24, uint32(b.at))
			put32(w, 32, 1)
			put32(w, 36, vkDescStorageBuffer)
			putp(w, 48, info)
		}
		for i, ib := range images {
			w := unsafe.Add(writes, 64*(len(binds)+i))
			put32(w, 0, stWriteDescriptorSet)
			put64(w, 16, uint64(set))
			put32(w, 24, uint32(ib.at))
			put32(w, 32, 1)
			put32(w, 36, uint32(ib.typ))
			putp(w, 40, ib.info)
		}
		vkCall(f.updateDescriptorSets, v.dev, uintptr(nw), uintptr(writes), 0, 0)
	}

	// Record, submit and wait.
	cb, err := v.begin(&m)
	if err != nil {
		return err
	}
	v.uploadTextures(cb, textures, vkPipeStageCompute, &m)
	vkCall(f.cmdBindPipeline, cb, vkBindPointCompute, pl.pipeline)
	if set != 0 {
		sets := m.alloc(8)
		put64(sets, 0, uint64(set))
		vkCall(f.cmdBindDescriptorSets, cb, vkBindPointCompute, pl.layout, 0, 1, uintptr(sets), 0, 0)
	}
	vkCall(f.cmdDispatch, cb, uintptr(groups.X), uintptr(groups.Y), uintptr(groups.Z))
	// Make the kernel's writes visible to the host.
	mb := m.alloc(24)
	put32(mb, 0, stMemoryBarrier)
	put32(mb, 16, vkAccessShaderWrite)
	put32(mb, 20, vkAccessHostRead)
	vkCall(f.cmdPipelineBarrier, cb, vkPipeStageCompute, vkPipeStageHost, 0, 1, uintptr(mb), 0, 0, 0, 0)
	if err := v.submit(cb, "running "+p.name, &m); err != nil {
		return err
	}
	for _, b := range binds {
		if b.n > 0 {
			copy(unsafe.Slice((*byte)(b.dst), b.n), unsafe.Slice((*byte)(b.buf.data), b.n))
		}
	}
	return nil
}

// imageBinding is a kernel's Texture2D or Sampler argument: its binding,
// its descriptor type and its VkDescriptorImageInfo.
type imageBinding struct {
	at, typ int
	info    unsafe.Pointer
}

// begin resets the device's command buffer and starts recording it.
// v.mu is held.
func (v *vulkanDevice) begin(m *cmem) (uintptr, error) {
	cb := v.cmdBuf
	if r := vkCall(v.f.resetCommandBuffer, cb, 0); vkResult(r) != vkSuccess {
		return 0, vkError("vkResetCommandBuffer", r)
	}
	cbi := m.alloc(32)
	put32(cbi, 0, stCommandBufferBeginInfo)
	put32(cbi, 16, 1) // one-time submit
	if r := vkCall(v.f.beginCommandBuffer, cb, uintptr(cbi)); vkResult(r) != vkSuccess {
		return 0, vkError("vkBeginCommandBuffer", r)
	}
	return cb, nil
}

// submit ends the command buffer cb, submits it and waits for it to
// finish. what names the work in errors. v.mu is held.
func (v *vulkanDevice) submit(cb uintptr, what string, m *cmem) error {
	f := &v.f
	if r := vkCall(f.endCommandBuffer, cb); vkResult(r) != vkSuccess {
		return vkError("vkEndCommandBuffer", r)
	}
	cbs := m.alloc(8)
	put64(cbs, 0, uint64(cb))
	si := m.alloc(72)
	put32(si, 0, stSubmitInfo)
	put32(si, 40, 1)
	putp(si, 48, cbs)
	fences := m.alloc(8)
	put64(fences, 0, uint64(v.fence))
	if r := vkCall(f.resetFences, v.dev, 1, uintptr(fences)); vkResult(r) != vkSuccess {
		return vkError("vkResetFences", r)
	}
	if r := vkCall(f.queueSubmit, v.queue, 1, uintptr(si), v.fence); vkResult(r) != vkSuccess {
		return errors.New("gpu: " + what + " on Vulkan: vkQueueSubmit returned VkResult " + strconv.Itoa(int(vkResult(r))))
	}
	for {
		r := vkCall(f.waitForFences, v.dev, 1, uintptr(fences), 1, ^uintptr(0))
		if vkResult(r) == vkSuccess {
			return nil
		}
		if vkResult(r) != vkTimeout {
			return errors.New("gpu: " + what + " on Vulkan: vkWaitForFences returned VkResult " + strconv.Itoa(int(vkResult(r))))
		}
	}
}
