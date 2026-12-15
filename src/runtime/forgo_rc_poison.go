// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package runtime

import (
	"internal/goarch"
	"unsafe"
)

// GODEBUG=fgorcpoison=1 is a checking mode for nogc reference counting,
// for tests of the compiler's counting (such as its borrow inference,
// see cmd/compile/internal/escape's fgoBorrowable) rather than for
// production use. A freed counted object is filled with a poison pattern
// and never reused: neither by later allocations nor as a reuse token,
// which frees the dying object instead. So a reference dropped too early
// faults loudly when it is followed (its pointer fields hold a pointer
// no address maps to), reads garbage through its scalar fields, and
// changes the poisoned count or memory when it is counted or written,
// which fgoPoisonCheck (on every nogc.Live call, and as the quarantine
// grows) reports with a throw. Memory grows with every free, so use it
// on test programs only. Mixed objects and string buffers are freed as
// usual.

const (
	fgoPoisonByte = 0xfb
	fgoPoisonWord = ^uintptr(0) / 0xff * fgoPoisonByte // 0xfbfb...: maps nowhere
	fgoPoisonRC   = 0x3b9aca00                         // no held or shared bits, and far from zero
)

// fgoPoisonBlock is one block of the quarantine list.
type fgoPoisonBlock struct {
	next *fgoPoisonBlock
	n    uintptr
	objs [255]struct{ p, c uintptr } // object, size class
}

var fgoPoisoned struct {
	lock    mutex
	head    *fgoPoisonBlock
	total   uintptr
	checkAt uintptr
}

// fgoPoison poisons p, an object of size class c being freed, and keeps
// its memory out of the free lists.
func fgoPoison(mp *m, p unsafe.Pointer, c uintptr) {
	h := fgoHdrOf(p)
	body := c*fgoRCAlign - fgoHdr
	for off := uintptr(0); off+unsafe.Sizeof(uintptr(0)) <= body; off += unsafe.Sizeof(uintptr(0)) {
		*(*uintptr)(add(p, off)) = fgoPoisonWord
	}
	h.typ = nil
	h.rc = fgoPoisonRC
	if c <= fgoRCCached {
		fgoRCCacheOf(mp).live--
	} else {
		lock(&fgoRC.lock)
		fgoRC.live--
		unlock(&fgoRC.lock)
	}
	lock(&fgoPoisoned.lock)
	b := fgoPoisoned.head
	if b == nil || b.n == uintptr(len(b.objs)) {
		nb := (*fgoPoisonBlock)(persistentalloc(unsafe.Sizeof(fgoPoisonBlock{}), goarch.PtrSize, &memstats.other_sys))
		nb.next = b
		fgoPoisoned.head = nb
		b = nb
	}
	b.objs[b.n].p, b.objs[b.n].c = uintptr(p), c
	b.n++
	fgoPoisoned.total++
	check := fgoPoisoned.total >= fgoPoisoned.checkAt
	unlock(&fgoPoisoned.lock)
	if check {
		fgoPoisonCheck()
	}
}

// fgoPoisonCheck throws if any poisoned object's count or memory changed
// since it was freed: something used it after its last reference was
// dropped.
func fgoPoisonCheck() {
	if debug.fgorcpoison == 0 {
		return
	}
	lock(&fgoPoisoned.lock)
	for b := fgoPoisoned.head; b != nil; b = b.next {
		for _, o := range b.objs[:b.n] {
			p, c := unsafe.Pointer(o.p), o.c
			h := fgoHdrOf(p)
			bad := h.rc != fgoPoisonRC || h.typ != nil
			for off := uintptr(0); !bad && off+unsafe.Sizeof(uintptr(0)) <= c*fgoRCAlign-fgoHdr; off += unsafe.Sizeof(uintptr(0)) {
				bad = *(*uintptr)(add(p, off)) != fgoPoisonWord
			}
			if bad {
				print("nogc: object ", p, " used after it was freed: count ", h.rc, " (poisoned as ", uintptr(fgoPoisonRC), ")\n")
				throw("nogc: freed object changed (GODEBUG=fgorcpoison)")
			}
		}
	}
	fgoPoisoned.checkAt = 2*fgoPoisoned.total + 1024
	unlock(&fgoPoisoned.lock)
}
