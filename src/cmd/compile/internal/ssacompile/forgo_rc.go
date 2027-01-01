// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssacompile

import (
	"maps"
	"math/bits"
	"slices"
	"strings"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/ssa"
	"cmd/compile/internal/ssa/block"
	"cmd/compile/internal/ssa/ssaop"
	"cmd/compile/internal/types"
	"cmd/internal/obj"
	"cmd/internal/src"
)

// fgoRC inserts reference counting for nogc pointers (pointers to
// structs, in nogc code: see cmd/compile/internal/noder's forgo_nogc.go),
// Perceus style: each owned value is
// released right after its last use, and a release that is followed by
// an allocation of the same size in the same block hands its memory to
// that allocation when it was the last reference.
//
// Conventions: parameters are borrowed (the caller keeps them alive for
// the whole call) and results are owned (+1). A value loaded from a
// field is borrowed from the object holding it:
//   - if every use of the load reads fields under the same memory state,
//     nothing can free it before those uses, so it needs no count;
//   - if the field is never reassigned after construction, the holder
//     keeps it alive for as long as the holder is alive, so it needs no
//     count either, and the holder's lifetime is extended over its uses;
//   - otherwise it is counted (+1) right after the load.
//
// The pass runs before call expansion, so calls still carry their
// arguments directly, and it finishes by rebuilding the memory chain
// around the calls it inserts.
func fgoRC(f *ssa.Func) {
	if !fgoRCNeeded(f) {
		return
	}
	p := &fgoRCPass{f: f}
	p.run()
}

func fgoRCNeeded(f *ssa.Func) bool {
	if fn := f.Fe.Func(); fn == nil || !fn.FgoNogc() {
		return false
	}
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if fgoCounted(f, v.Type) || fgoStructRefs(v.Type) {
				return true
			}
			if v.Op == ssaop.OpStore && (fgoCounted(f, v.Aux.(*types.Type)) || fgoStructRefs(v.Aux.(*types.Type))) {
				return true
			}
			if fgoIsCall(v) {
				// A nogc result the caller ignores still needs releasing.
				aux := v.Aux.(*ssa.AuxCall)
				for i := int64(0); i < aux.NResults(); i++ {
					if t := aux.TypeOfResult(i); fgoCounted(f, t) || fgoStructRefs(t) {
						return true
					}
				}
			}
		}
	}
	return false
}

const fgoEnd = 1 << 30 // position of the block's end (control, results)

type fgoKind uint8

const (
	fgoOwned   fgoKind = iota + 1 // call result, phi, or counted load
	fgoParam                      // borrowed parameter
	fgoElided                     // load used only under its own memory state
	fgoDerived                    // load from an immutable field, kept alive by owner
)

type fgoDef struct {
	v     *ssa.Value
	kind  fgoKind
	owner *fgoDef // fgoDerived: the def keeping this one alive (owned or param)
	uses  []fgoUse
	extra []fgoUse // uses of values derived from this one (owned only)
	block *ssa.Block
	slot  int // slot right after the definition (owned only)
	pos   int // position of the definition (owned only)
}

// fgoElem is where an element of a slice of nogc pointers came from: the
// object holding the slice, and whether its field is never reassigned
// (the elements of such a slice never change).
type fgoElem struct {
	root      *ssa.Value
	immutable bool
}

type fgoUse struct {
	b         *ssa.Block
	pos       int
	consuming bool // ownership moves to the user (store, result, phi)
	noreturn  bool // argument of a call that never returns
	call      bool // argument of a call
	moved     bool
}

type fgoReq struct {
	b      *ssa.Block
	slot   int
	order  int // within a slot: see the fgoOrder constants
	inc    bool
	clone  bool   // copy string or slice v onto the GC heap, and use the copy instead
	dup    *ssa.Value // clone: copy v for this fgoStrSet or fgoSliceSet call to take instead
	v      *ssa.Value
	reuse  *ssa.Value // allocation call this release hands its memory to
	reuseB *ssa.Block // and where that call is: block, slot just before it
	reuseS int
	tok    *ssa.Value
	tokOf  *fgoReq  // shadow set: store tokOf's reuse token
	clear  *fgoReq  // release: the request forgetting its shadow slot
	shadow *ir.Name // set (v != nil), clear (v == nil), or keep alive this slot
	keep   bool
	escape bool            // hand v's object to the GC (fgoRCHandoff)
	keepOf int64           // release: words of v's object whose loads take its references (planKeep)
	fused  bool            // inc: done by a release's keepOf instead
	sunkTo map[*ssa.Block]bool // release: blocks planSink moved it through
}

// Order of inserted operations within one slot.
const (
	fgoOrderZero    = -3 // clear shadow slots at function entry
	fgoOrderOwn     = -2 // record a value just owned (call result, phi, param) in its shadow slot
	fgoOrderClone   = -1 // copy a string or slice, before anything at the slot uses the copy
	fgoOrderInc     = 0
	fgoOrderSet     = 1 // record a counted load, reuse token or string copy in its shadow slot
	fgoOrderClear   = 2 // forget it, just before releasing it or handing it on
	fgoOrderRelease = 3
	fgoOrderKeep    = 4 // keep shadow slots alive to the return
)

type fgoRCPass struct {
	f    *ssa.Func
	syms struct {
		new, newAt, inc, dec, dropReuse  *obj.LSym
		decKeep, dropReuseKeep           *obj.LSym
		decAll, dropReuseAll             *obj.LSym
		newInit, newAtInit               *obj.LSym
		newMixed, escape, ptrsClone      *obj.LSym
		strClone, strSet, strDup, strPut *obj.LSym
		sliceClone, sliceSet, sliceDup   *obj.LSym
		take, appendN                    *obj.LSym
		slicePut                         *obj.LSym
		store, storeGC, vet              *obj.LSym
		storeTag, storeTagGC             *obj.LSym
	}
	nogcABI bool              // the function follows the nogc calling convention
	strict  bool              // //fgo:nogc strict: hand-offs are errors
	cur     *ssa.Value            // the use being looked at
	names   map[*ssa.Value]string // value -> a variable it is held in
	refused map[src.XPos]bool // strict errors already reported
	vets    []fgoVet

	withEnds   map[*ssa.Value]*ssa.Value // with statement scope end marker call -> the object it frees
	withBegins map[*ssa.Value]*ssa.Value // with statement scope begin marker call -> its result
	withRoots  map[*ssa.Value]bool   // the objects with statements free

	chain   map[*ssa.Block][]*ssa.Value // memory values in order
	idx     map[*ssa.Value]int      // memory value -> 1-based index in its block's chain
	callMem map[*ssa.Value]*ssa.Value   // call -> its memory result
	callRes map[*ssa.Value]*ssa.Value   // call -> its single nogc pointer result
	tupMem  map[*ssa.Value]*ssa.Value   // tuple op (an atomic) -> its memory
	defs    map[*ssa.Value]*fgoDef
	users   map[*ssa.Value][]*ssa.Value
	elems   map[*ssa.Value]fgoElem // nogc pointer loaded from a view of a slice field
	order   []*fgoDef
	reqs    []*fgoReq
	initMem *ssa.Value
	failed  bool

	shadow map[*fgoDef]*ir.Name // stack slot holding each owned value while owned
	tokens []*ir.Name           // stack slots holding reuse tokens across code
	bufs   []*ir.Name           // stack slots holding string copies on their way to a store
	sp     *ssa.Value
}

func (p *fgoRCPass) errorf(pos src.XPos, format string, args ...any) {
	base.ErrorfAt(pos, 0, "nogc: "+format, args...)
	p.failed = true
}

func (p *fgoRCPass) lookup(name string) *obj.LSym {
	return p.f.Config.Ctxt.LookupABI("runtime."+name, obj.ABIInternal)
}

func (p *fgoRCPass) run() {
	f := p.f
	p.syms.new = p.lookup("fgoRCNew")
	p.syms.newAt = p.lookup("fgoRCNewAt")
	p.syms.newMixed = p.lookup("fgoRCNewMixed")
	p.syms.escape = p.lookup("fgoRCHandoff")
	p.syms.store = p.lookup("fgoRCStore")
	p.syms.storeGC = p.lookup("fgoRCStoreGC")
	p.syms.storeTag = p.lookup("fgoRCStoreTag")
	p.syms.storeTagGC = p.lookup("fgoRCStoreTagGC")
	p.syms.vet = p.lookup("fgoRCVet")
	p.nogcABI = f.Fe.Func().FgoNogcABI()
	p.strict = f.Fe.Func().FgoNogcStrict()
	p.syms.ptrsClone = p.lookup("fgoPtrsClone")
	p.syms.inc = p.lookup("fgoRCInc")
	p.syms.dec = p.lookup("fgoRCDec")
	p.syms.dropReuse = p.lookup("fgoRCDropReuse")
	p.syms.decKeep = p.lookup("fgoRCDecKeep")
	p.syms.dropReuseKeep = p.lookup("fgoRCDropReuseKeep")
	p.syms.decAll = p.lookup("fgoRCDecAll")
	p.syms.dropReuseAll = p.lookup("fgoRCDropReuseAll")
	p.syms.newInit = p.lookup("fgoRCNewInit")
	p.syms.newAtInit = p.lookup("fgoRCNewAtInit")
	p.syms.strClone = p.lookup("fgoStrClone")
	p.syms.strSet = p.lookup("fgoStrSet")
	p.syms.strDup = p.lookup("fgoStrDup")
	p.syms.strPut = p.lookup("fgoStrPut")
	p.syms.sliceClone = p.lookup("fgoSliceClone")
	p.syms.sliceSet = p.lookup("fgoSliceSet")
	p.syms.sliceDup = p.lookup("fgoSliceDup")
	p.syms.slicePut = p.lookup("fgoSlicePut")
	p.syms.take = p.lookup("fgoPtrsTake")
	p.syms.appendN = p.lookup("fgoPtrsAppendN")

	p.splitCritical()
	p.stripFreshZero()
	p.findWithEnds()
	if p.failed {
		return
	}
	p.splitStructs()
	p.lowerStores()
	p.discardedResults()
	p.takeElems()
	p.hoistImmutable()
	p.hoistLoads()
	p.buildChains()
	if p.failed {
		return
	}
	p.collectDefs()
	p.borrowDescents()
	p.checkWithRoots()
	p.collectUses()
	if p.failed {
		return
	}
	p.classifyLoads()
	if p.failed {
		return
	}
	p.planStores()
	p.planDefs()
	if p.failed {
		return
	}
	p.planReuse()
	p.planReuseAcross()
	p.planSink()
	p.sinkIncs()
	p.planKeep()
	p.planTokens()
	p.planShadows()
	p.materialize()
	for _, v := range p.vets {
		p.vetIf(v.objs, v.m, v.masks, v.keep)
	}
	p.inlineDrops()
	p.inlineCounts()
	p.inlineStores()
	p.removeWithEnds()
	if len(p.shadow)+len(p.tokens)+len(p.bufs) > 0 {
		var owned []*ir.Name
		for _, n := range p.shadow {
			owned = append(owned, n)
		}
		ssa.FgoShadowSlots.Store(f.Fe.Func(), ssa.FgoShadow{Owned: owned, Tokens: p.tokens, Bufs: p.bufs})
	}
	f.InvalidateCFG()
}

// splitCritical splits every edge from a block with several successors
// to a block with several predecessors, so a release needed on one edge
// always has a block of its own to go in.
func (p *fgoRCPass) splitCritical() {
	f := p.f
	for i := 0; i < len(f.Blocks); i++ {
		b := f.Blocks[i]
		if len(b.Succs) < 2 {
			continue
		}
		for si := range b.Succs {
			e := b.Succs[si]
			s := e.B
			if len(s.Preds) < 2 {
				continue
			}
			d := f.NewBlock(block.BlockPlain)
			d.Pos = s.Pos
			d.Preds = append(d.Preds, ssa.Edge{B: b, I: si})
			d.Succs = append(d.Succs, ssa.Edge{B: s, I: e.I})
			b.Succs[si] = ssa.Edge{B: d, I: 0}
			s.Preds[e.I] = ssa.Edge{B: d, I: 0}
		}
	}
	f.InvalidateCFG()
}

// stripFreshZero removes the zeroing that composite literals emit right
// after allocating: the allocator already returns zeroed memory. (The
// generic rules only drop it after runtime.newobject.)
func (p *fgoRCPass) stripFreshZero() {
	for _, b := range p.f.Blocks {
		for _, v := range b.Values {
			if v.Op != ssaop.OpZero {
				continue
			}
			base, off := fgoAddrBase(v.Args[0])
			if base == nil || off != 0 || v.AuxInt != base.Type.Elem().Size() {
				continue
			}
			m := v.MemoryArg()
			if base.Op == ssaop.OpSelectN && fgoIsCall(base.Args[0]) && p.isNew(base.Args[0].Aux.(*ssa.AuxCall).Fn) &&
				m.Op == ssaop.OpSelectN && m.Args[0] == base.Args[0] {
				v.CopyOf(m)
			}
		}
	}
}

// fgoStructRefs reports whether t is a struct type holding nogc pointers
// in its fields, or nested in its struct fields: the counting pass
// follows each of those pointers in a value of t on its own (see
// splitStructs). Pointers in arrays are not followed, nor those in
// structs too large to be SSA values, which live in memory.
func fgoStructRefs(t *types.Type) bool {
	if !t.IsStruct() || t.IsFuncArgStruct() || !ssa.CanSSA(t) {
		return false
	}
	for _, f := range t.Fields() {
		if f.Type.FgoIsRCPtr() || fgoStructRefs(f.Type) {
			return true
		}
	}
	return false
}

// splitStructs makes each nogc pointer held in a struct value a value of
// its own, which the pass counts like any other: a struct value holding
// nogc pointers counts them, as a counted object does.
//
// A struct value comes from a call result, a parameter, or a StructMake
// (loads and phis of struct values are already split into those of their
// fields). Every field read from one (StructSelect) is made once, right
// where the value is made, and every other use of a value that is not a
// StructMake gets one built from those fields instead. So the pointers a
// struct value holds are always StructSelects of a call result or
// parameter, or arguments of a StructMake, and a store of a struct value
// becomes stores of its fields. A call result of a nogc function owns
// its pointers (as a nogc pointer result does), so they are all read,
// even those the caller ignores, to be released. Parameters borrow them.
func (p *fgoRCPass) splitStructs() {
	f := p.f
	type key struct {
		x *ssa.Value
		i int64
	}
	sels := map[key]*ssa.Value{}
	// sel returns field i of struct value x, made where x is.
	sel := func(x *ssa.Value, i int64) *ssa.Value {
		k := key{x, i}
		if v := sels[k]; v != nil {
			return v
		}
		v := x.Block.NewValue1I(x.Pos.WithNotStmt(), ssaop.OpStructSelect, x.Type.FieldType(int(i)), i, x)
		sels[k] = v
		return v
	}
	// canon returns the value v stands for: StructSelects of the same
	// field are one value, and fields of a StructMake its arguments.
	var canon func(v *ssa.Value) *ssa.Value
	canon = func(v *ssa.Value) *ssa.Value {
		for v.Op == ssaop.OpCopy {
			v = v.Args[0]
		}
		if v.Op != ssaop.OpStructSelect || !fgoStructRefs(v.Args[0].Type) {
			return v
		}
		x := canon(v.Args[0])
		var c *ssa.Value
		if x.Op == ssaop.OpStructMake {
			c = canon(x.Args[v.AuxInt])
		} else {
			c = sel(x, v.AuxInt)
		}
		if c != v {
			v.CopyOf(c)
		}
		return c
	}
	// explode builds a StructMake of the fields of struct value x, in b.
	var explode func(x *ssa.Value, b *ssa.Block, pos src.XPos) *ssa.Value
	explode = func(x *ssa.Value, b *ssa.Block, pos src.XPos) *ssa.Value {
		t := x.Type
		m := b.NewValue0(pos, ssaop.OpStructMake, t)
		for i := range t.NumFields() {
			e := sel(x, int64(i))
			if fgoStructRefs(e.Type) {
				e = explode(e, b, pos)
			}
			m.AddArg(e)
		}
		return m
	}
	for _, b := range f.Blocks {
		for _, v := range slices.Clone(b.Values) {
			if v.Op == ssaop.OpStructSelect {
				canon(v)
			}
		}
	}
	// Whole uses of struct values that are not StructMakes.
	for _, b := range f.Blocks {
		for _, u := range slices.Clone(b.Values) {
			if u.Op == ssaop.OpStructSelect || u.Op == ssaop.OpCopy {
				continue
			}
			for i, a := range u.Args {
				if !fgoStructRefs(a.Type) {
					continue
				}
				x := canon(a)
				if x.Op == ssaop.OpDereference {
					continue // in memory
				}
				if x.Op == ssaop.OpStructMake {
					if x != a {
						u.SetArg(i, x)
					}
					continue
				}
				at := b
				if u.Op == ssaop.OpPhi {
					at = b.Preds[i].B
				}
				u.SetArg(i, explode(x, at, u.Pos.WithNotStmt()))
			}
		}
	}
	// Stores of struct values store their fields instead.
	var storeFields func(b *ssa.Block, pos src.XPos, t *types.Type, dst, val, mem *ssa.Value) *ssa.Value
	storeFields = func(b *ssa.Block, pos src.XPos, t *types.Type, dst, val, mem *ssa.Value) *ssa.Value {
		for i := range t.NumFields() {
			ft := t.FieldType(i)
			if ft.Size() == 0 {
				continue
			}
			addr := b.NewValue1I(pos, ssaop.OpOffPtr, types.NewPtr(ft), t.FieldOff(i), dst)
			fv := val.Args[i]
			if fgoStructRefs(ft) && fv.Op == ssaop.OpStructMake {
				mem = storeFields(b, pos, ft, addr, fv, mem)
				continue
			}
			mem = b.NewValue3A(pos, ssaop.OpStore, types.TypeMem, ft, addr, fv, mem)
		}
		return mem
	}
	for _, b := range f.Blocks {
		for _, st := range slices.Clone(b.Values) {
			if st.Op != ssaop.OpStore || !fgoStructRefs(st.Aux.(*types.Type)) || st.Args[1].Op != ssaop.OpStructMake {
				continue
			}
			st.CopyOf(storeFields(b, st.Pos, st.Aux.(*types.Type), st.Args[0], st.Args[1], st.Args[2]))
		}
	}
	// The pointers in results of nogc functions are owned: read them all.
	var leaves func(x *ssa.Value)
	leaves = func(x *ssa.Value) {
		for i := range x.Type.NumFields() {
			if ft := x.Type.FieldType(i); ft.FgoIsRCPtr() {
				sel(x, int64(i))
			} else if fgoStructRefs(ft) {
				leaves(sel(x, int64(i)))
			}
		}
	}
	for _, b := range f.Blocks {
		for _, call := range slices.Clone(b.Values) {
			if !fgoIsCall(call) || !p.ownedResults(call) {
				continue
			}
			aux := call.Aux.(*ssa.AuxCall)
			for i := int64(0); i < aux.NResults(); i++ {
				t := aux.TypeOfResult(i)
				if !fgoStructRefs(t) {
					continue
				}
				var res *ssa.Value
				for _, v := range b.Values {
					if v.Op == ssaop.OpSelectN && v.Args[0] == call && v.AuxInt == i {
						res = v
						break
					}
				}
				if res == nil {
					res = b.NewValue1I(call.Pos, ssaop.OpSelectN, t, i, call)
				}
				leaves(res)
			}
		}
	}
}

// lowerStores turns each store into a nogc pointer field, other than
// those initializing a new object, into an fgoRCStore call: the object
// may be a counted one, which takes the stored reference, or anything
// else, which holds it as a GC value. A store into a field through which
// the object can reach itself again calls fgoRCStoreGC, which hands the
// object to the GC first. The stores initializing new objects stay, with
// no write barrier (nothing else can see the object yet), and an
// fgoRCVet call after them hands the object off if any stored a pointer
// it cannot count.
func (p *fgoRCPass) lowerStores() {
	f := p.f
	memOf := map[*ssa.Value]*ssa.Value{}
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if v.Op == ssaop.OpSelectN && v.Type.IsMemory() && fgoIsCall(v.Args[0]) {
				memOf[v.Args[0]] = v
			}
		}
	}
	fresh := func(st *ssa.Value) *ssa.Value {
		base, off := fgoAddrBase(st.Args[0])
		if base == nil || off < 0 || base.Op != ssaop.OpSelectN {
			return nil
		}
		call := base.Args[0]
		if !fgoIsCall(call) || !p.isNew(call.Aux.(*ssa.AuxCall).Fn) {
			return nil
		}
		// Storing the object into its own field makes a cycle: the
		// store hands it off like any recursive one (an earlier such
		// store, or one into another new object, is caught below).
		if v := st.Args[1]; fgoAlias(v) == base || fgoAddrBaseOrNil(v) == base {
			return nil
		}
		// Everything since the allocation must only have written into
		// the object (or allocated and filled in others): nothing else
		// has seen it yet.
		for m := st.MemoryArg(); ; m = m.MemoryArg() {
			if m == memOf[call] {
				return base
			}
			if m.Block != st.Block {
				return nil
			}
			switch m.Op {
			case ssaop.OpCopy:
				continue
			case ssaop.OpStore, ssaop.OpMove, ssaop.OpZero:
				// Into the object, or into another new one.
				b2, off2 := fgoAddrBase(m.Args[0])
				if b2 != base && !(b2 != nil && b2.Op == ssaop.OpSelectN && fgoIsCall(b2.Args[0]) && p.isNew(b2.Args[0].Aux.(*ssa.AuxCall).Fn)) {
					return nil
				}
				if m.Op == ssaop.OpStore && fgoAlias(m.Args[1]) == base || m.Op == ssaop.OpMove && fgoAddrBaseOrNil(m.Args[1]) == base {
					return nil
				}
				if b2 == base && m.Op != ssaop.OpZero && !(m.Op == ssaop.OpStore && m.Args[1].Op == ssaop.OpConstNil) {
					// An earlier store into the same field leaves a
					// reference there for this one to release.
					var size int64
					if m.Op == ssaop.OpStore {
						size = m.Aux.(*types.Type).Size()
					} else {
						size = m.AuxInt
					}
					if off2 < 0 || off2 < off+f.Config.PtrSize && off < off2+size {
						return nil
					}
				}
				continue
			case ssaop.OpSelectN:
				if !fgoIsCall(m.Args[0]) {
					return nil
				}
				continue
			case ssaop.OpStaticLECall, ssaop.OpClosureLECall, ssaop.OpInterLECall:
				c := m
				if fgoFillCall(c) {
					continue // it does not keep the object
				}
				for _, a := range c.Args {
					if a.Type.IsPtrShaped() && fgoAddrBaseOrNil(a) == base {
						return nil // it may keep the object
					}
				}
				continue
			}
			return nil
		}
	}
	// Fresh stores of pointers the object may not be able to count are
	// vetted before anything that can run the GC (a call), and after
	// the object's last such store.
	untrusted := map[*ssa.Value]int64{} // store -> its word, for vetting
	objOf := map[*ssa.Value]*ssa.Value{}    // store -> its object
	lastOf := map[*ssa.Value]*ssa.Value{}   // object -> its last fresh store
	var objs []*ssa.Value
	ptr := int64(f.Config.PtrSize)
	for _, b := range f.Blocks {
		for _, st := range slices.Clone(b.Values) {
			if st.Op != ssaop.OpStore || !st.Aux.(*types.Type).FgoIsRCPtr() || !fgoRCFieldAt(st.Args[0]) {
				continue
			}
			if t := st.Aux.(*types.Type); !fgoCounted(f, t) && st.Args[1].Op != ssaop.OpConstNil {
				// A pointer of a type this function leaves uncounted:
				// nothing holds a reference for the store to take, so
				// take one (which does nothing for an object on the GC
				// heap, as it nearly always is).
				_, mem, _ := p.callAt(b, st.Pos, p.syms.inc, []*ssa.Value{st.Args[1]}, nil, st.MemoryArg())
				st.SetArg(2, mem)
			}
			base, off := fgoAddrBase(st.Args[0])
			v := fgoAlias(st.Args[1])
			trusted := v.Op == ssaop.OpConstNil || v.Op == ssaop.OpSelectN && fgoIsCall(v.Args[0]) && p.isNew(v.Args[0].Aux.(*ssa.AuxCall).Fn)
			// The vetting masks cover an object's first 64 words: a
			// pointer it may not count stored past them goes through
			// fgoRCStore instead.
			if obj := fresh(st); obj != nil && (trusted || off/ptr < 64) {
				if f.FgoNoWB == nil {
					f.FgoNoWB = map[ssa.ID]bool{}
				}
				f.FgoNoWB[st.ID] = true
				if _, ok := lastOf[obj]; !ok {
					lastOf[obj] = nil
					objs = append(objs, obj)
				}
				objOf[st] = obj
				if !trusted {
					untrusted[st] = 1 << (off / ptr)
				}
				continue
			}
			fn := p.syms.store
			var fld *types.Field
			if base != nil && off >= 0 {
				fld, _ = fgoRCLeaf(base.Type.Elem(), off) // maybe nested in a field or array element
			}
			if tf := fgoTaggedAddr(st.Args[0]); tf != nil {
				fld = tf // maybe nested in a field or array element
			}
			tagged := fld != nil && types.FgoTagged(fld)
			if base == nil {
				base = st.Args[0] // a tagged field of memory nogc code does not count
			}
			fromNogc := p.fromNogc(base, map[*ssa.Value]bool{})
			// Whether the object can reach itself through the field
			// (maybe nested, or an array element at an index not known
			// here), from the type of the pointer stored.
			recursive := (fld != nil || off < 0 && fgoIsRef(base)) && base.Type.Elem().IsStruct() &&
				types.FgoRecursivePtr(base.Type.Elem(), st.Aux.(*types.Type))
			if recursive {
				fn = p.syms.storeGC
				if tagged {
					fn = p.syms.storeTagGC // counted unless base is a counted object
				}
				if p.strict && st.Args[1].Op != ssaop.OpConstNil && (!tagged || fromNogc) {
					what := "an array element"
					if fld != nil {
						what = "field " + fld.Sym.Name
					}
					p.refuseAt(st.Pos, st.Args[1], "assigned to "+what+", through which the object can reach itself (reference cycles are the GC's)")
				}
			} else if tagged {
				// Counted wherever base is: a GC object holds the
				// reference itself.
				fn = p.syms.storeTag
			} else if p.strict && st.Args[1].Op != ssaop.OpConstNil && !fromNogc {
				p.refuseAt(st.Pos, st.Args[1], "stored in an object nogc code did not allocate, which may be garbage collected (tag the field `fgo:\"nogc\"` to count it there)")
			}
			_, mem, _ := p.callAt(b, st.Pos, fn, []*ssa.Value{base, st.Args[0], st.Args[1]}, nil, st.MemoryArg())
			st.CopyOf(mem)
		}
	}
	if len(untrusted) == 0 {
		return
	}
	// The next memory operation after each memory state, in each block.
	next := map[*ssa.Value]*ssa.Value{}
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if v.Op == ssaop.OpPhi {
				continue
			}
			if m := v.MemoryArg(); m != nil && (v.Type.IsMemory() || fgoIsCall(v)) {
				next[m] = v
			}
		}
	}
	for st, obj := range objOf {
		if l := lastOf[obj]; l == nil || p.chainAfter(next, l, st) {
			lastOf[obj] = st
		}
	}
	type vetPoint struct {
		obj, m *ssa.Value // vet obj right after memory state m
		mask   int64
		vals   []*ssa.Value // the values stored, to keep alive until then
		calls  bool     // whether calls come between the stores and m
	}
	var points []vetPoint
	for _, obj := range objs {
		call := obj.Args[0]
		var pt vetPoint
		pt.obj = obj
		vetAt := func(m *ssa.Value) {
			pt.m = m
			points = append(points, pt)
			pt = vetPoint{obj: obj}
		}
		for m := memOf[call]; m != nil; {
			op := next[m]
			if op == nil {
				break
			}
			if fgoIsCall(op) {
				if pt.mask != 0 {
					if !p.isNew(op.Aux.(*ssa.AuxCall).Fn) {
						vetAt(m) // before a call that may keep obj
					} else {
						pt.calls = true
					}
				}
				m = p.memOfCall(op)
				continue
			}
			if objOf[op] == obj {
				if bit := untrusted[op]; bit != 0 {
					pt.mask |= bit
					pt.vals = append(pt.vals, op.Args[1])
				}
				if op == lastOf[obj] {
					if pt.mask != 0 {
						vetAt(op)
					}
					break
				}
			}
			m = op
		}
	}
	// Move each check past what follows it of the same composite literal
	// (stores into new objects, and their allocations), so that a nested
	// literal gets one check at its end and stays in one block.
	at := map[*ssa.Value]int{}
	for _, pt := range points {
		m := pt.m
		for {
			n := next[m]
			if n == nil {
				break
			}
			if fgoIsCall(n) && p.isNew(n.Aux.(*ssa.AuxCall).Fn) {
				pt.calls = true
				m = p.memOfCall(n)
				continue
			}
			if n.Op != ssaop.OpStore && n.Op != ssaop.OpCopy || n.Op == ssaop.OpStore && objOf[n] == nil {
				break
			}
			m = n
		}
		i, ok := at[m]
		if !ok {
			i = len(p.vets)
			at[m] = i
			p.vets = append(p.vets, fgoVet{m: m})
		}
		v := &p.vets[i]
		v.objs = append(v.objs, pt.obj)
		v.masks = append(v.masks, pt.mask)
		if pt.calls {
			v.keep = append(v.keep, pt.vals...)
		}
	}
}

// fgoArenaSize is the size of the runtime's nogc arena
// (runtime.fgoArenaSize).
const fgoArenaSize = 64 << 30

// fgoVet is a check that new objects hold only pointers they can count,
// made once counting is planned (so that it does not split the blocks
// the pass looks at).
type fgoVet struct {
	m     *ssa.Value // right after this memory state
	objs  []*ssa.Value
	masks []int64
	keep  []*ssa.Value // stored values to keep alive until the check
}

// vetIf calls fgoRCVet(obj, mask) right after memory state m if any of
// obj's words in mask may hold a pointer obj cannot count: not nil and
// not a nogc object. The check is inline: a pointer into a chunk of the
// arena that holds no handed-off objects is a counted object (see
// runtime.fgoState). The call, which checks exactly, happens only for
// others.
func (p *fgoRCPass) vetIf(objs []*ssa.Value, m *ssa.Value, masks []int64, keep []*ssa.Value) {
	f := p.f
	b := m.Block
	pos := m.Pos.WithNotStmt()
	type use struct {
		v *ssa.Value
		i int
	}
	var uses []use
	for _, bb := range f.Blocks {
		for _, v := range bb.Values {
			for i, a := range v.Args {
				if a == m {
					uses = append(uses, use{v, i})
				}
			}
		}
	}
	// Calls came between some stores and here: the GC must still see
	// what they stored.
	m0 := m
	var kept []*ssa.Value
	for _, v := range keep {
		m = b.NewValue2(pos, ssaop.OpKeepAlive, types.TypeMem, v, m)
		kept = append(kept, m)
	}
	vets := func(b *ssa.Block, mem *ssa.Value) *ssa.Value {
		for i, obj := range objs {
			_, mem, _ = p.callAt(b, pos, p.syms.vet, []*ssa.Value{obj, p.uintptrConst(masks[i])}, nil, mem)
		}
		return mem
	}
	if f.Config.PtrSize != 8 {
		mem := vets(b, m)
		for _, u := range uses {
			u.v.SetArg(u.i, mem)
		}
		return
	}
	ts := f.Config.Types
	ours := map[*ssa.Value]bool{}
	nv := func(v *ssa.Value) *ssa.Value { ours[v] = true; return v }
	for _, k := range kept {
		ours[k] = true
	}
	sb := nv(b.NewValue0(pos, ssaop.OpSB, ts.Uintptr))
	arena := nv(b.NewValue1A(pos, ssaop.OpAddr, ts.UintptrPtr, f.Config.Ctxt.Lookup("runtime.fgoArena"), sb))
	ld := func(off int64, t *types.Type) *ssa.Value {
		a := nv(b.NewValue1I(pos, ssaop.OpOffPtr, types.NewPtr(t), off, arena))
		return nv(b.NewValue2(pos, ssaop.OpLoad, t, a, m))
	}
	lo, size, chunks := ld(0, ts.Uintptr), ld(8, ts.Uintptr), ld(16, ts.Uintptr)
	var bad *ssa.Value
	for i, obj := range objs {
		for k := masks[i]; k != 0; k &= k - 1 {
			// The word as stored, read back as an integer, which the
			// counting pass does not follow.
			off := int64(bits.TrailingZeros64(uint64(k))) * 8
			u := nv(b.NewValue2(pos, ssaop.OpLoad, ts.Uintptr, nv(b.NewValue1I(pos, ssaop.OpOffPtr, ts.UintptrPtr, off, obj)), m))
			d := nv(b.NewValue2(pos, ssaop.OpSub64, ts.Uintptr, u, lo))
			in := nv(b.NewValue2(pos, ssaop.OpLess64U, ts.Bool, d, size))
			in64 := nv(b.NewValue1(pos, ssaop.OpZeroExt8to64, ts.Uintptr, nv(b.NewValue1(pos, ssaop.OpCvtBoolToUint8, ts.UInt8, in))))
			idx := nv(b.NewValue2(pos, ssaop.OpMul64, ts.Uintptr, nv(b.NewValue2(pos, ssaop.OpLsh64x64, ts.Uintptr, nv(b.NewValue2(pos, ssaop.OpRsh64Ux64, ts.Uintptr, d, p.uintptrConst(16))), p.uintptrConst(2))), in64))
			cp := nv(b.NewValue2(pos, ssaop.OpAdd64, ts.Uintptr, chunks, idx))
			flag := nv(b.NewValue2(pos, ssaop.OpLoad, ts.UInt32, nv(b.NewValue2(pos, ssaop.OpConvert, ts.UInt32Ptr, cp, m)), m))
			plain := nv(b.NewValue2(pos, ssaop.OpEq32, ts.Bool, flag, nv(f.ConstInt32(ts.UInt32, 0))))
			ok := nv(b.NewValue2(pos, ssaop.OpAndB, ts.Bool, in, plain))
			nonNil := nv(b.NewValue2(pos, ssaop.OpNeq64, ts.Bool, u, p.uintptrConst(0)))
			bv := nv(b.NewValue2(pos, ssaop.OpAndB, ts.Bool, nonNil, nv(b.NewValue1(pos, ssaop.OpNot, ts.Bool, ok))))
			if bad == nil {
				bad = bv
			} else {
				bad = nv(b.NewValue2(pos, ssaop.OpOrB, ts.Bool, bad, bv))
			}
		}
	}

	// b: ...; if bad { vet } ; cont: the rest of b.
	cont := p.splitAt(b, ours, m0)
	b.Kind = block.BlockIf
	b.SetControl(bad)
	b.Likely = ssa.BranchUnlikely
	then, els := f.NewBlock(block.BlockPlain), f.NewBlock(block.BlockPlain)
	then.Pos, els.Pos = pos, pos
	b.AddEdgeTo(then)
	b.AddEdgeTo(els)
	then.AddEdgeTo(cont)
	els.AddEdgeTo(cont)
	vmem := vets(then, m)
	mphi := cont.NewValue2(pos, ssaop.OpPhi, types.TypeMem, vmem, m)
	for _, u := range uses {
		u.v.SetArg(u.i, mphi)
	}
	f.InvalidateCFG()
}

// splitAt moves the values of b that use a seed, and those depending on
// them (other than skip's), into a new block that takes over b's kind,
// controls and successors, and returns it. b is left with no successors.
func (p *fgoRCPass) splitAt(b *ssa.Block, skip map[*ssa.Value]bool, seeds ...*ssa.Value) *ssa.Block {
	f := p.f
	cont := f.NewBlock(b.Kind)
	cont.Pos, cont.Likely, cont.AuxInt, cont.Aux = b.Pos, b.Likely, b.AuxInt, b.Aux
	for i, e := range b.Succs {
		cont.Succs = append(cont.Succs, e)
		e.B.Preds[e.I] = ssa.Edge{B: cont, I: i}
	}
	cont.CopyControls(b)
	b.ResetControls()
	b.Succs = b.Succs[:0]
	moved := map[*ssa.Value]bool{}
	for changed := true; changed; {
		changed = false
		for _, v := range b.Values {
			if moved[v] || skip[v] || v.Op == ssaop.OpPhi {
				continue
			}
			for _, a := range v.Args {
				if moved[a] || slices.Contains(seeds, a) {
					moved[v] = true
					changed = true
					break
				}
			}
		}
	}
	stay := b.Values[:0]
	for _, v := range b.Values {
		if moved[v] {
			v.Block = cont
			cont.Values = append(cont.Values, v)
		} else {
			stay = append(stay, v)
		}
	}
	clear(b.Values[len(stay):])
	b.Values = stay
	return cont
}

// inlineCounts turns the fgoRCInc and fgoRCDec calls the pass made into
// inline code for counted objects, the common case: a nogc pointer into
// a chunk of the arena that holds no handed-off objects (see
// runtime.fgoState) has its count right before it, which only this
// goroutine changes. Anything else still calls the runtime.
func (p *fgoRCPass) inlineCounts() {
	f := p.f
	if f.Config.PtrSize != 8 {
		return
	}
	var calls []*ssa.Value
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if v.Op == ssaop.OpStaticLECall {
				if fn := v.Aux.(*ssa.AuxCall).Fn; fn == p.syms.inc || fn == p.syms.dec {
					calls = append(calls, v)
				}
			}
		}
	}
	if len(calls) == 0 {
		return
	}
	ts := f.Config.Types
	release := p.lookup("fgoRCRelease")
	for _, call := range calls {
		b := call.Block
		pos := call.Pos.WithNotStmt()
		ptr, m := call.Args[0], call.Args[1]
		mo := p.memOfCall(call)
		inc := call.Aux.(*ssa.AuxCall).Fn == p.syms.inc
		ours := map[*ssa.Value]bool{}
		nv := func(v *ssa.Value) *ssa.Value { ours[v] = true; return v }

		// in := ptr is in the arena; fast := and in a chunk with no
		// handed-off objects (read in nn, once in is known).
		nn := f.NewBlock(block.BlockIf)
		sb := nv(b.NewValue0(pos, ssaop.OpSB, ts.Uintptr))
		arena := nv(b.NewValue1A(pos, ssaop.OpAddr, ts.UintptrPtr, f.Config.Ctxt.Lookup("runtime.fgoArena"), sb))
		lo := nv(b.NewValue2(pos, ssaop.OpLoad, ts.Uintptr, arena, m))
		u := nv(b.NewValue2(pos, ssaop.OpConvert, ts.Uintptr, ptr, m))
		d := nv(b.NewValue2(pos, ssaop.OpSub64, ts.Uintptr, u, lo))
		in := nv(b.NewValue2(pos, ssaop.OpLess64U, ts.Bool, d, p.uintptrConst(fgoArenaSize)))
		chunks := nn.NewValue2(pos, ssaop.OpLoad, ts.Uintptr, nn.NewValue1I(pos, ssaop.OpOffPtr, ts.UintptrPtr, 16, arena), m)
		idx := nn.NewValue2(pos, ssaop.OpLsh64x64, ts.Uintptr, nn.NewValue2(pos, ssaop.OpRsh64Ux64, ts.Uintptr, d, p.uintptrConst(16)), p.uintptrConst(2))
		flag := nn.NewValue2(pos, ssaop.OpLoad, ts.UInt32, nn.NewValue2(pos, ssaop.OpConvert, ts.UInt32Ptr, nn.NewValue2(pos, ssaop.OpAdd64, ts.Uintptr, chunks, idx), m), m)
		fast := nn.NewValue2(pos, ssaop.OpEq32, ts.Bool, flag, f.ConstInt32(ts.UInt32, 0))

		// Users of the call's memory now follow the new blocks.
		type use struct {
			v *ssa.Value
			i int
		}
		var uses []use
		for _, bb := range f.Blocks {
			for _, v := range bb.Values {
				for i, a := range v.Args {
					if a == mo {
						uses = append(uses, use{v, i})
					}
				}
			}
			for i, c := range bb.ControlValues() {
				if c == mo {
					uses = append(uses, use{nil, i})
					_ = bb
				}
			}
		}
		skip := map[*ssa.Value]bool{call: true, mo: true}
		for v := range ours {
			skip[v] = true
		}
		cont := p.splitAt(b, skip, mo)

		// b: if ptr is in the arena { nn } else { cont }: nil, and the
		// pointers nogc code does not count (the GC's, the stack's, and
		// globals), skip the call.
		// nn: if fast { fastB } else { slow }
		fastB, slow, skipB := f.NewBlock(block.BlockPlain), f.NewBlock(block.BlockPlain), f.NewBlock(block.BlockPlain)
		for _, x := range []*ssa.Block{nn, fastB, slow, skipB} {
			x.Pos = pos
		}
		b.Kind = block.BlockIf
		b.SetControl(in)
		b.AddEdgeTo(nn)
		b.AddEdgeTo(skipB)
		nn.SetControl(fast)
		nn.Likely = ssa.BranchLikely
		nn.AddEdgeTo(fastB)
		nn.AddEdgeTo(slow)

		_, smem, _ := p.callAt(slow, pos, call.Aux.(*ssa.AuxCall).Fn, []*ssa.Value{ptr}, nil, m)
		slow.AddEdgeTo(cont)
		skipB.AddEdgeTo(cont)

		hdr := fastB.NewValue1I(pos, ssaop.OpOffPtr, ts.UintptrPtr, -16, ptr)
		rc := fastB.NewValue2(pos, ssaop.OpLoad, ts.Uintptr, hdr, m)
		var mems []*ssa.Value
		if inc {
			st := fastB.NewValue3A(pos, ssaop.OpStore, types.TypeMem, ts.Uintptr, hdr, fastB.NewValue2(pos, ssaop.OpAdd64, ts.Uintptr, rc, p.uintptrConst(1)), m)
			fastB.AddEdgeTo(cont)
			mems = []*ssa.Value{st, smem, m}
		} else {
			nrc := fastB.NewValue2(pos, ssaop.OpSub64, ts.Uintptr, rc, p.uintptrConst(1))
			st := fastB.NewValue3A(pos, ssaop.OpStore, types.TypeMem, ts.Uintptr, hdr, nrc, m)
			fastB.Kind = block.BlockIf
			fastB.SetControl(fastB.NewValue2(pos, ssaop.OpEq64, ts.Bool, nrc, p.uintptrConst(0)))
			fastB.Likely = ssa.BranchUnlikely
			rel, keep := f.NewBlock(block.BlockPlain), f.NewBlock(block.BlockPlain)
			rel.Pos, keep.Pos = pos, pos
			fastB.AddEdgeTo(rel)
			fastB.AddEdgeTo(keep)
			_, rmem, _ := p.callAt(rel, pos, release, []*ssa.Value{ptr, f.ConstBool(ts.Bool, true)}, nil, st)
			rel.AddEdgeTo(cont)
			keep.AddEdgeTo(cont)
			mems = []*ssa.Value{smem, m, rmem, st}
		}
		// cont's predecessors, in order: for inc fastB, slow, skipB; for
		// dec slow, skipB, rel, keep.
		mphi := cont.NewValue0(pos, ssaop.OpPhi, types.TypeMem)
		for _, e := range cont.Preds {
			var mem *ssa.Value
			switch e.B {
			case slow:
				mem = smem
			case skipB:
				mem = m
			default:
				mem = mems[0]
				if !inc {
					if e.B.Preds[0].B == fastB && e.B == fastB.Succs[0].B {
						mem = mems[2] // rel
					} else {
						mem = mems[3] // keep
					}
				}
			}
			mphi.AddArg(mem)
		}
		for _, u := range uses {
			if u.v == nil {
				continue
			}
			u.v.SetArg(u.i, mphi)
		}
		// The call is gone: its memory result becomes the merged memory.
		for i, v := range b.Values {
			if v == call {
				b.Values = append(b.Values[:i], b.Values[i+1:]...)
				break
			}
		}
		for i, v := range b.Values {
			if v == mo {
				b.Values = append(b.Values[:i], b.Values[i+1:]...)
				break
			}
		}
		mo.ResetArgs()
		mo.Op = ssaop.OpCopy
		mo.AuxInt = 0
		mo.Block = cont
		mo.AddArg(mphi)
		cont.Values = append(cont.Values, mo)
		call.ResetArgs()
		call.Op = ssaop.OpInvalid
		call.Aux = nil
		f.FreeValue(call)
	}
	f.InvalidateCFG()
}

// inlineStores turns the fgoRCStore and fgoRCStoreGC calls lowerStores
// made into inline code for stores in which neither the object nor the
// stored pointer is in the nogc arena: nil, or pointers nogc code does
// not count, such as the objects it allocates on the GC heap
// (types.FgoAllocGC). Those are ordinary stores, which get a write
// barrier like any other. Anything else still calls the runtime.
func (p *fgoRCPass) inlineStores() {
	f := p.f
	if f.Config.PtrSize != 8 {
		return
	}
	var calls []*ssa.Value
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if v.Op == ssaop.OpStaticLECall {
				if fn := v.Aux.(*ssa.AuxCall).Fn; fn == p.syms.store || fn == p.syms.storeGC {
					calls = append(calls, v)
				}
			}
		}
	}
	ts := f.Config.Types
	for _, call := range calls {
		b := call.Block
		pos := call.Pos.WithNotStmt()
		base, slot, val, m := call.Args[0], call.Args[1], call.Args[2], call.Args[3]
		mo := p.memOfCall(call)
		ours := map[*ssa.Value]bool{}
		nv := func(v *ssa.Value) *ssa.Value { ours[v] = true; return v }

		// outside := neither base nor val is in the arena.
		sb := nv(b.NewValue0(pos, ssaop.OpSB, ts.Uintptr))
		arena := nv(b.NewValue1A(pos, ssaop.OpAddr, ts.UintptrPtr, f.Config.Ctxt.Lookup("runtime.fgoArena"), sb))
		lo := nv(b.NewValue2(pos, ssaop.OpLoad, ts.Uintptr, arena, m))
		out := func(x *ssa.Value) *ssa.Value {
			u := nv(b.NewValue2(pos, ssaop.OpConvert, ts.Uintptr, x, m))
			d := nv(b.NewValue2(pos, ssaop.OpSub64, ts.Uintptr, u, lo))
			return nv(b.NewValue2(pos, ssaop.OpLeq64U, ts.Bool, p.uintptrConst(fgoArenaSize), d))
		}
		outside := nv(b.NewValue2(pos, ssaop.OpAndB, ts.Bool, out(base), out(val)))

		type use struct {
			v *ssa.Value
			i int
		}
		var uses []use
		for _, bb := range f.Blocks {
			for _, v := range bb.Values {
				for i, a := range v.Args {
					if a == mo {
						uses = append(uses, use{v, i})
					}
				}
			}
		}
		skip := map[*ssa.Value]bool{call: true, mo: true}
		for v := range ours {
			skip[v] = true
		}
		cont := p.splitAt(b, skip, mo)

		// b: if outside { plain } else { slow }
		plain, slow := f.NewBlock(block.BlockPlain), f.NewBlock(block.BlockPlain)
		plain.Pos, slow.Pos = pos, pos
		b.Kind = block.BlockIf
		b.SetControl(outside)
		b.AddEdgeTo(plain)
		b.AddEdgeTo(slow)
		st := plain.NewValue3A(pos, ssaop.OpStore, types.TypeMem, val.Type, slot, val, m)
		plain.AddEdgeTo(cont)
		_, smem, _ := p.callAt(slow, pos, call.Aux.(*ssa.AuxCall).Fn, []*ssa.Value{base, slot, val}, nil, m)
		slow.AddEdgeTo(cont)

		mphi := cont.NewValue2(pos, ssaop.OpPhi, types.TypeMem, st, smem)
		for _, u := range uses {
			u.v.SetArg(u.i, mphi)
		}
		for i, v := range b.Values {
			if v == call {
				b.Values = append(b.Values[:i], b.Values[i+1:]...)
				break
			}
		}
		for i, v := range b.Values {
			if v == mo {
				b.Values = append(b.Values[:i], b.Values[i+1:]...)
				break
			}
		}
		mo.ResetArgs()
		mo.Op = ssaop.OpCopy
		mo.AuxInt = 0
		mo.Block = cont
		mo.AddArg(mphi)
		cont.Values = append(cont.Values, mo)
		call.ResetArgs()
		call.Op = ssaop.OpInvalid
		call.Aux = nil
		f.FreeValue(call)
	}
	f.InvalidateCFG()
}

// countedAt adds to b, through nv, the check that ptr is a counted
// object: a pointer into the arena, in a chunk with no handed-off objects
// (the chunk flag read is from chunk 0 otherwise). It is runtime.fgoQuick
// returning fgoCounted, for a pointer that is nil or a nogc object.
func (p *fgoRCPass) countedAt(b *ssa.Block, pos src.XPos, ptr, m *ssa.Value, nv func(*ssa.Value) *ssa.Value) *ssa.Value {
	f := p.f
	ts := f.Config.Types
	sb := nv(b.NewValue0(pos, ssaop.OpSB, ts.Uintptr))
	arena := nv(b.NewValue1A(pos, ssaop.OpAddr, ts.UintptrPtr, f.Config.Ctxt.Lookup("runtime.fgoArena"), sb))
	ld := func(off int64) *ssa.Value {
		a := nv(b.NewValue1I(pos, ssaop.OpOffPtr, ts.UintptrPtr, off, arena))
		return nv(b.NewValue2(pos, ssaop.OpLoad, ts.Uintptr, a, m))
	}
	lo, chunks := ld(0), ld(16)
	u := nv(b.NewValue2(pos, ssaop.OpConvert, ts.Uintptr, ptr, m))
	d := nv(b.NewValue2(pos, ssaop.OpSub64, ts.Uintptr, u, lo))
	in := nv(b.NewValue2(pos, ssaop.OpLess64U, ts.Bool, d, p.uintptrConst(fgoArenaSize)))
	in64 := nv(b.NewValue1(pos, ssaop.OpZeroExt8to64, ts.Uintptr, nv(b.NewValue1(pos, ssaop.OpCvtBoolToUint8, ts.UInt8, in))))
	idx := nv(b.NewValue2(pos, ssaop.OpMul64, ts.Uintptr, nv(b.NewValue2(pos, ssaop.OpLsh64x64, ts.Uintptr, nv(b.NewValue2(pos, ssaop.OpRsh64Ux64, ts.Uintptr, d, p.uintptrConst(16))), p.uintptrConst(2))), in64))
	flag := nv(b.NewValue2(pos, ssaop.OpLoad, ts.UInt32, nv(b.NewValue2(pos, ssaop.OpConvert, ts.UInt32Ptr, nv(b.NewValue2(pos, ssaop.OpAdd64, ts.Uintptr, chunks, idx)), m)), m))
	return nv(b.NewValue2(pos, ssaop.OpAndB, ts.Bool, in, nv(b.NewValue2(pos, ssaop.OpEq32, ts.Bool, flag, nv(f.ConstInt32(ts.UInt32, 0))))))
}

// inlineDrops turns the drop calls that keep fields (fgoRCDecKeep,
// fgoRCDecAll, fgoRCDropReuseKeep, fgoRCDropReuseAll) and fgoRCDropReuse
// into inline code for their common case, a counted object (see
// inlineCounts) whose count is above one, so that nothing is freed: count
// the kept fields and decrement the count, as runtime.fgoDecKept does. A
// reuse token is then nil. Anything else still calls the runtime.
func (p *fgoRCPass) inlineDrops() {
	f := p.f
	if f.Config.PtrSize != 8 {
		return
	}
	var calls []*ssa.Value
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if v.Op != ssaop.OpStaticLECall {
				continue
			}
			switch v.Aux.(*ssa.AuxCall).Fn {
			case p.syms.decKeep, p.syms.decAll, p.syms.dropReuse, p.syms.dropReuseKeep, p.syms.dropReuseAll:
				if len(v.Args) == 2 || v.Args[1].Op == ssaop.OpConst64 {
					calls = append(calls, v)
				}
			}
		}
	}
	ts := f.Config.Types
	incSlow := p.lookup("fgoRCIncSlow")
	for _, call := range calls {
		b := call.Block
		pos := call.Pos.WithNotStmt()
		fn := call.Aux.(*ssa.AuxCall).Fn
		args := slices.Clone(call.Args[:len(call.Args)-1])
		ptr, m := args[0], call.Args[len(call.Args)-1]
		var keep uint64
		if len(args) == 2 {
			keep = uint64(args[1].AuxInt)
		}
		mo := p.memOfCall(call)
		var tok *ssa.Value
		var results []*types.Type
		for _, v := range b.Values {
			if v.Op == ssaop.OpSelectN && v.Args[0] == call && !v.Type.IsMemory() {
				tok = v
			}
		}
		if fn == p.syms.dropReuse || fn == p.syms.dropReuseKeep || fn == p.syms.dropReuseAll {
			results = []*types.Type{ts.BytePtr}
		}
		ours := map[*ssa.Value]bool{}
		nv := func(v *ssa.Value) *ssa.Value { ours[v] = true; return v }
		fast := p.countedAt(b, pos, ptr, m, nv)

		var uses []*ssa.Value
		for _, bb := range f.Blocks {
			for _, v := range bb.Values {
				if slices.Contains(v.Args, mo) {
					uses = append(uses, v)
				}
			}
		}
		skip := map[*ssa.Value]bool{call: true, mo: true}
		if tok != nil {
			skip[tok] = true
		}
		for v := range ours {
			skip[v] = true
		}
		cont := p.splitAt(b, skip, mo, tok)

		// b: if fast { chk } else { slow }
		// chk: if rc > 1 { shared } else { slow }
		chk, shared, slow := f.NewBlock(block.BlockIf), f.NewBlock(block.BlockPlain), f.NewBlock(block.BlockPlain)
		chk.Pos, shared.Pos, slow.Pos = pos, pos, pos
		b.Kind = block.BlockIf
		b.SetControl(fast)
		b.Likely = ssa.BranchLikely
		b.AddEdgeTo(chk)
		b.AddEdgeTo(slow)
		hdr := chk.NewValue1I(pos, ssaop.OpOffPtr, ts.UintptrPtr, -16, ptr)
		rc := chk.NewValue2(pos, ssaop.OpLoad, ts.Uintptr, hdr, m)
		chk.SetControl(chk.NewValue2(pos, ssaop.OpLess64U, ts.Bool, p.uintptrConst(1), rc))
		chk.Likely = ssa.BranchLikely
		chk.AddEdgeTo(shared)
		chk.AddEdgeTo(slow)

		_, smem, sres := p.callAt(slow, pos, fn, args, results, m)
		slow.AddEdgeTo(cont)

		// Count the kept fields, as runtime.fgoIncObj does: a counted
		// object's nogc pointer fields hold only nogc objects (or nil), so
		// a field needs no arena check, and only one whose count is
		// held or shared (marked in its top two bits) changes it
		// atomically, in fgoRCIncSlow.
		mem := m
		for k := keep; k != 0; k &= k - 1 {
			off := int64(bits.TrailingZeros64(k)) * 8
			fld := shared.NewValue2(pos, ssaop.OpLoad, ts.BytePtr, shared.NewValue1I(pos, ssaop.OpOffPtr, ts.BytePtrPtr, off, ptr), mem)
			nn, plain, atomic, next := f.NewBlock(block.BlockIf), f.NewBlock(block.BlockPlain), f.NewBlock(block.BlockPlain), f.NewBlock(block.BlockPlain)
			nn.Pos, plain.Pos, atomic.Pos, next.Pos = pos, pos, pos, pos
			shared.Kind = block.BlockIf
			shared.SetControl(shared.NewValue1(pos, ssaop.OpIsNonNil, ts.Bool, fld))
			shared.AddEdgeTo(nn)
			shared.AddEdgeTo(next)
			fh := nn.NewValue1I(pos, ssaop.OpOffPtr, ts.UintptrPtr, -16, fld)
			frc := nn.NewValue2(pos, ssaop.OpLoad, ts.Uintptr, fh, mem)
			marked := nn.NewValue2(pos, ssaop.OpAnd64, ts.Uintptr, frc, p.uintptrConst(-1<<62))
			nn.SetControl(nn.NewValue2(pos, ssaop.OpEq64, ts.Bool, marked, p.uintptrConst(0)))
			nn.Likely = ssa.BranchLikely
			nn.AddEdgeTo(plain)
			nn.AddEdgeTo(atomic)
			pmem := plain.NewValue3A(pos, ssaop.OpStore, types.TypeMem, ts.Uintptr, fh, plain.NewValue2(pos, ssaop.OpAdd64, ts.Uintptr, frc, p.uintptrConst(1)), mem)
			plain.AddEdgeTo(next)
			_, amem, _ := p.callAt(atomic, pos, incSlow, []*ssa.Value{fld}, nil, mem)
			atomic.AddEdgeTo(next)
			// next's predecessors: shared, plain, atomic.
			mem = next.NewValue3(pos, ssaop.OpPhi, types.TypeMem, mem, pmem, amem)
			shared = next
		}
		mem = shared.NewValue3A(pos, ssaop.OpStore, types.TypeMem, ts.Uintptr, hdr, shared.NewValue2(pos, ssaop.OpSub64, ts.Uintptr, rc, p.uintptrConst(1)), mem)
		shared.AddEdgeTo(cont)

		// cont's predecessors: slow, shared.
		mphi := cont.NewValue2(pos, ssaop.OpPhi, types.TypeMem, smem, mem)
		for _, u := range uses {
			for i, a := range u.Args {
				if a == mo {
					u.SetArg(i, mphi)
				}
			}
		}
		b.Values = slices.DeleteFunc(b.Values, func(v *ssa.Value) bool { return v == call || v == mo || v == tok })
		mo.ResetArgs()
		mo.Op = ssaop.OpCopy
		mo.AuxInt = 0
		mo.Block = cont
		mo.AddArg(mphi)
		cont.Values = append(cont.Values, mo)
		if tok != nil {
			tok.ResetArgs()
			tok.Op = ssaop.OpPhi
			tok.AuxInt = 0
			tok.Block = cont
			tok.AddArg2(sres[0], f.ConstNil(ts.BytePtr))
			cont.Values = append(cont.Values, tok)
		}
		call.ResetArgs()
		call.Op = ssaop.OpInvalid
		call.Aux = nil
		f.FreeValue(call)
	}
	f.InvalidateCFG()
}

// chainAfter reports whether memory op y comes after x in their block's
// memory chain.
func (p *fgoRCPass) chainAfter(next map[*ssa.Value]*ssa.Value, x, y *ssa.Value) bool {
	for v := next[x]; v != nil; {
		if v == y {
			return true
		}
		if fgoIsCall(v) {
			v = next[p.memOfCall(v)]
			continue
		}
		v = next[v]
	}
	return false
}

func (p *fgoRCPass) memOfCall(call *ssa.Value) *ssa.Value {
	for _, v := range call.Block.Values {
		if v.Op == ssaop.OpSelectN && v.Args[0] == call && v.Type.IsMemory() {
			return v
		}
	}
	return nil
}

// fgoAddrBaseOrNil is fgoAddrBase's base alone.
func fgoAddrBaseOrNil(v *ssa.Value) *ssa.Value {
	b, _ := fgoAddrBase(v)
	return b
}

// fgoFillCall reports whether call is one the compiler emits to fill in
// part of an object (copying a value into a field) or to allocate one.
func fgoFillCall(call *ssa.Value) bool {
	if call.Op != ssaop.OpStaticLECall {
		return false
	}
	switch call.Aux.(*ssa.AuxCall).Fn.Name {
	case "runtime.typedmemmove", "runtime.wbMove", "runtime.memmove", "runtime.typedmemclr", "runtime.memclrNoHeapPointers",
		"runtime.fgoStrSet", "runtime.fgoSliceSet", "runtime.fgoPtrsPut", "runtime.fgoPtrsPutRec", "runtime.fgoStrPut", "runtime.fgoSlicePut",
		"runtime.fgoRCNew", "runtime.fgoRCNewMixed":
		return true
	}
	return false
}

// hoistImmutable moves loads of fields that never change after
// construction as early as they can go: into a dominating block that
// already loads from the same object (so it is known to be a valid,
// non-nil object there), and then to the start of their block. The value
// read cannot differ, and the object then needs to stay alive only up to
// that earlier point, so it is released (and its memory offered for
// reuse) before calls that would otherwise see it still shared.
func (p *fgoRCPass) hoistImmutable() {
	sdom := p.f.Sdom()
	type move struct {
		v   *ssa.Value
		i   int
		dst *ssa.Block
		mem *ssa.Value
	}
	derefs := map[*ssa.Value][]*ssa.Value{} // object -> loads from it
	var loads []*ssa.Value
	for _, b := range p.f.Blocks {
		for _, v := range b.Values {
			if v.Op != ssaop.OpLoad {
				continue
			}
			base, off := fgoAddrBase(v.Args[0])
			if base == nil || off < 0 {
				continue
			}
			derefs[base] = append(derefs[base], v)
			if fgoImmutableAt(base.Type.Elem(), off, v.Type) {
				loads = append(loads, v)
			}
		}
	}
	var moves []move
	for _, L := range loads {
		base, off := fgoAddrBase(L.Args[0])
		var best *ssa.Value
		for _, d := range derefs[base] {
			if d.Block != L.Block && sdom.IsAncestorEq(d.Block, L.Block) && (best == nil || sdom.IsAncestorEq(d.Block, best.Block)) {
				best = d
			}
		}
		if best == nil {
			continue
		}
		for i, v := range L.Block.Values {
			if v == L {
				addr := best.Block.NewValue1I(L.Pos, ssaop.OpOffPtr, L.Args[0].Type, off, base)
				L.SetArg(0, addr)
				moves = append(moves, move{L, i, best.Block, best.MemoryArg()})
				break
			}
		}
	}
	// Apply moves from the highest index down, as moveTo swaps in the last value.
	slices.SortFunc(moves, func(x, y move) int { return y.i - x.i })
	for _, m := range moves {
		for i, v := range m.v.Block.Values {
			if v == m.v {
				m.v.MoveTo(m.dst, i)
				break
			}
		}
		m.v.SetArg(1, m.mem)
	}
	// Within a block, read as early as the first load from the same
	// object, which has already shown it is non-nil there.
	depth := func(m *ssa.Value, b *ssa.Block) int {
		n := 0
		for m.Block == b && m.Op != ssaop.OpPhi && m.Op != ssaop.OpInitMem {
			in := fgoMemIn(fgoHolder(m))
			if in == nil {
				break
			}
			m = in
			n++
		}
		return n
	}
	for _, L := range loads {
		base, off := fgoAddrBase(L.Args[0])
		b := L.Block
		var first *ssa.Value
		for _, d := range derefs[base] {
			if d != L && d.Block == b && depth(d.MemoryArg(), b) < depth(L.MemoryArg(), b) &&
				(first == nil || depth(d.MemoryArg(), b) < depth(first.MemoryArg(), b)) {
				first = d
			}
		}
		if first == nil {
			continue
		}
		L.SetArg(0, b.NewValue1I(L.Pos, ssaop.OpOffPtr, L.Args[0].Type, off, base))
		L.SetArg(1, first.MemoryArg())
	}
	// Loads hoisted out of different branches now read the same field
	// under the same memory: keep one, so the field is counted once rather
	// than once per branch on every path.
	type key struct {
		base, mem *ssa.Value
		off       int64
		t         *types.Type
	}
	seen := map[key]*ssa.Value{}
	for _, L := range loads {
		base, off := fgoAddrBase(L.Args[0])
		k := key{base, L.MemoryArg(), off, L.Type}
		if first := seen[k]; first != nil && first.Block == L.Block && types.Identical(first.Type, L.Type) {
			L.CopyOf(first)
			continue
		}
		seen[k] = L
	}
}

// fgoImmutableAt reports whether the field of struct type t at offset off,
// loaded as type lt, is never reassigned after construction.
func fgoImmutableAt(t *types.Type, off int64, lt *types.Type) bool {
	for _, fld := range t.Fields() {
		if fld.Offset == off && types.Identical(fld.Type, lt) {
			return types.FgoFieldImmutable(t, fld)
		}
	}
	return fgoNestedImmutable(t, off, lt)
}

// fgoNestedImmutable reports whether the nogc pointer of type lt nested
// in a struct field or array element of struct type t, at offset off, is
// never reassigned after construction.
func fgoNestedImmutable(t *types.Type, off int64, lt *types.Type) bool {
	path, pt := types.FgoRCPtrPath(t, off)
	if path == nil || !types.Identical(pt, lt) || len(path) == 1 && path[0].Field.Type.FgoIsRCPtr() {
		return false // not nested (fgoImmutableAt looks at those)
	}
	return types.FgoPathImmutable(t, path, pt)
}

// hoistLoads lets loads (and nil checks) from an existing nogc object read
// the memory from before allocations of other nogc objects and the stores
// initializing them, which cannot alias it. Composite literals allocate
// before evaluating their fields, so this is what lets the object a field
// was read from die before the allocation, and hand its memory over.
func (p *fgoRCPass) hoistLoads() {
	for _, b := range p.f.Blocks {
		for _, v := range b.Values {
			if v.Op != ssaop.OpLoad && v.Op != ssaop.OpNilCheck {
				continue
			}
			base, _ := fgoAddrBase(v.Args[0])
			if base == nil || base.Block == b && base.Op != ssaop.OpPhi && base.Op != ssaop.OpArg {
				continue
			}
			m := v.MemoryArg()
			for m.Block == b {
				if next := p.skippable(m, base); next != nil {
					m = next
					continue
				}
				break
			}
			v.SetArg(len(v.Args)-1, m)
		}
	}
}

// skippable returns the memory before m if m cannot change base's object.
func (p *fgoRCPass) skippable(m, base *ssa.Value) *ssa.Value {
	switch m.Op {
	case ssaop.OpCopy:
		return m.Args[0]
	case ssaop.OpStore, ssaop.OpZero:
		b2, _ := fgoAddrBase(m.Args[0])
		if b2 != nil && b2 != base && p.isAlloc(b2) {
			return m.MemoryArg()
		}
	case ssaop.OpSelectN:
		if c := m.Args[0]; fgoIsCall(c) && p.isNew(c.Aux.(*ssa.AuxCall).Fn) {
			return c.MemoryArg()
		}
	}
	return nil
}

func (p *fgoRCPass) isAlloc(v *ssa.Value) bool {
	return v.Op == ssaop.OpSelectN && fgoIsCall(v.Args[0]) && p.isNew(v.Args[0].Aux.(*ssa.AuxCall).Fn)
}

func fgoIsCall(v *ssa.Value) bool {
	switch v.Op {
	case ssaop.OpStaticLECall, ssaop.OpInterLECall, ssaop.OpClosureLECall, ssaop.OpTailLECall:
		return true
	}
	return false
}

// fgoHolder returns the value whose last argument is m's input memory.
func fgoHolder(m *ssa.Value) *ssa.Value {
	if m.Op == ssaop.OpSelectN || m.Op == ssaop.OpSelect1 {
		return m.Args[0]
	}
	return m
}

func fgoMemIn(h *ssa.Value) *ssa.Value {
	if len(h.Args) == 0 {
		return nil
	}
	a := h.Args[len(h.Args)-1]
	if a.Type != types.TypeMem {
		return nil
	}
	return a
}

func (p *fgoRCPass) buildChains() {
	f := p.f
	p.chain = map[*ssa.Block][]*ssa.Value{}
	p.idx = map[*ssa.Value]int{}
	p.callMem = map[*ssa.Value]*ssa.Value{}
	p.callRes = map[*ssa.Value]*ssa.Value{}
	p.tupMem = map[*ssa.Value]*ssa.Value{}
	for _, b := range f.Blocks {
		var mems []*ssa.Value
		in := map[*ssa.Value]bool{}
		for _, v := range b.Values {
			switch {
			case v.Op == ssaop.OpInitMem:
				p.initMem = v
			case v.Type == types.TypeMem && v.Op != ssaop.OpPhi:
				mems = append(mems, v)
				in[v] = true
				if v.Op == ssaop.OpSelect1 {
					p.tupMem[v.Args[0]] = v
				}
			}
			if v.Op == ssaop.OpSelectN && len(v.Args) == 1 && fgoIsCall(v.Args[0]) {
				if v.Type == types.TypeMem {
					p.callMem[v.Args[0]] = v
				} else if v.Type.FgoIsRCPtr() {
					p.callRes[v.Args[0]] = v
				}
			}
		}
		if len(mems) == 0 {
			continue
		}
		next := map[*ssa.Value]*ssa.Value{}
		var first *ssa.Value
		for _, m := range mems {
			src := fgoMemIn(fgoHolder(m))
			if src != nil && in[src] {
				if next[src] != nil {
					f.Fatalf("fgo rc: memory forks at %v in %v:\n%s", src, b, fgoDump(b))
				}
				next[src] = m
				continue
			}
			if first != nil {
				f.Fatalf("fgo rc: two memory chains in %v (%v, %v):\n%s", b, first, m, fgoDump(b))
			}
			first = m
		}
		var ch []*ssa.Value
		for m := first; m != nil; m = next[m] {
			ch = append(ch, m)
			p.idx[m] = len(ch)
		}
		if len(ch) != len(mems) {
			f.Fatalf("fgo rc: memory chain in %v is not linear", b)
		}
		p.chain[b] = ch
	}
	if p.initMem == nil {
		f.Fatalf("fgo rc: no initial memory")
	}
}

// memPos is the position of a reader of memory m in block b.
func (p *fgoRCPass) memPos(b *ssa.Block, m *ssa.Value) int {
	if m != nil && m.Block == b {
		return 2*p.idx[m] + 1
	}
	return 1
}

// opPos is the position of a memory-producing value (or call) v.
func (p *fgoRCPass) opPos(v *ssa.Value) int {
	if fgoIsCall(v) {
		m := p.callMem[v]
		if m == nil {
			return fgoEnd
		}
		return 2 * p.idx[m]
	}
	if m := p.tupMem[v]; m != nil {
		return 2 * p.idx[m]
	}
	return 2 * p.idx[v]
}

func (p *fgoRCPass) endSlot(b *ssa.Block) int { return len(p.chain[b]) }

// slotAfter is the insertion slot right after position pos.
func (p *fgoRCPass) slotAfter(b *ssa.Block, pos int) int {
	if pos >= fgoEnd {
		return p.endSlot(b)
	}
	return pos / 2
}

// slotBefore is the insertion slot right before a consuming use at pos.
func (p *fgoRCPass) slotBefore(b *ssa.Block, pos int) int {
	if pos >= fgoEnd {
		return p.endSlot(b)
	}
	return pos/2 - 1
}

func fgoAlias(v *ssa.Value) *ssa.Value {
	for (v.Op == ssaop.OpCopy || v.Op == ssaop.OpNilCheck) && v.Type.FgoIsRCPtr() && v.Args[0].Type.FgoIsRCPtr() &&
		fgoCounted(v.Block.Func, v.Type) == fgoCounted(v.Block.Func, v.Args[0].Type) {
		v = v.Args[0]
	}
	return v
}

// fgoIsRef reports whether v is a nogc pointer the pass counts: a
// pointer to a struct that is not an address computed into some other
// object, a global or the stack. SelectNAddr is the stack slot of a
// call result passed in memory (amd64 has fewer result registers than
// arm64, so more structs go there), which the caller copies right away.
//
// Nor is the data pointer of a slice of pointer-free structs
// (fgoSliceArray), nor a pointer of a type left uncounted (fgoCounted).
func fgoIsRef(v *ssa.Value) bool {
	if !fgoCounted(v.Block.Func, v.Type) {
		return false
	}
	if fgoAddrOp(fgoAlias(v).Op) {
		return false
	}
	return !fgoSliceArray(v, nil)
}

// fgoCounted reports whether f counts the pointers of type t: nogc
// pointers, except those to the types nogc code that is not strict
// allocates on the GC heap (types.FgoUncounted), which it treats like
// any other GC pointer. Strict code counts them all, as it allocates
// them as counted objects.
func fgoCounted(f *ssa.Func, t *types.Type) bool {
	if !t.FgoIsRCPtr() {
		return false
	}
	if !types.FgoUncounted(t.Elem()) {
		return true
	}
	fn := f.Fe.Func()
	return fn != nil && fn.FgoNogcStrict()
}

// fgoAddrOp reports whether op computes an address into some other
// object, a global or the stack, which fgoIsRef never counts.
func fgoAddrOp(op ssaop.Op) bool {
	switch op {
	case ssaop.OpOffPtr, ssaop.OpAddPtr, ssaop.OpPtrIndex, ssaop.OpAddr, ssaop.OpLocalAddr, ssaop.OpSelectNAddr, ssaop.OpSP, ssaop.OpSB, ssaop.OpGetClosurePtr:
		return true
	}
	return false
}

// fgoSliceArray reports whether v, a pointer to a struct without
// pointers, is the array of a slice: a slice's data pointer, an array
// growslice made for append, or a phi of those (and of nil and stack
// arrays, which append uses for small slices that do not escape). Nogc code allocates
// structs one at a time (&T{}, new(T)), never as a slice's array, which
// lives in GC managed memory or in a buffer a nogc object owns (see
// view); and a nogc object made into a slice's array (unsafe.Slice) is
// handed to the GC when the slice is made. So counting such a pointer
// only costs time (#171).
func fgoSliceArray(v *ssa.Value, seen map[*ssa.Value]bool) bool {
	if v.Type.Elem().HasPointers() {
		return false
	}
	v = fgoAlias(v)
	switch v.Op {
	case ssaop.OpSlicePtr, ssaop.OpSlicePtrUnchecked:
		return true
	case ssaop.OpSelectN:
		if !fgoIsCall(v.Args[0]) || v.AuxInt != 0 {
			return false
		}
		aux, ok := v.Args[0].Aux.(*ssa.AuxCall)
		return ok && aux.Fn != nil && aux.Fn.Name == "runtime.growslice"
	case ssaop.OpPhi:
		if seen[v] {
			return true // a loop: decided by the phi's other arguments
		}
		if seen == nil {
			seen = map[*ssa.Value]bool{}
		}
		seen[v] = true
		for _, a := range v.Args {
			if a.Op != ssaop.OpConstNil && !fgoAddrOp(fgoAlias(a).Op) && !fgoSliceArray(a, seen) {
				return false
			}
		}
		return true
	}
	return false
}

// fgoAddrBase returns the nogc pointer an address is computed from and
// the offset into its object (-1 if not constant).
func fgoAddrBase(v *ssa.Value) (*ssa.Value, int64) {
	off := int64(0)
	for {
		switch v.Op {
		case ssaop.OpCopy, ssaop.OpNilCheck:
			if fgoIsRef(v) {
				return fgoAlias(v), off
			}
			v = v.Args[0]
		case ssaop.OpOffPtr:
			if off >= 0 {
				off += v.AuxInt
			}
			v = v.Args[0]
		case ssaop.OpAddPtr, ssaop.OpPtrIndex:
			off = -1
			v = v.Args[0]
		default:
			if fgoIsRef(v) {
				return v, off
			}
			return nil, 0
		}
	}
}

func (p *fgoRCPass) collectDefs() {
	p.defs = map[*ssa.Value]*fgoDef{}
	for _, b := range p.f.Blocks {
		for _, v := range b.Values {
			if !fgoIsRef(v) {
				continue
			}
			d := &fgoDef{v: v, block: b}
			switch v.Op {
			case ssaop.OpCopy, ssaop.OpNilCheck:
				if fgoCounted(p.f, v.Args[0].Type) {
					continue
				}
				p.external(d) // converted from a shape or other pointer type
			case ssaop.OpConstNil:
				continue
			case ssaop.OpIData, ssaop.OpConvert:
				p.external(d) // out of an interface, or from unsafe.Pointer
			case ssaop.OpSelectN:
				if !fgoIsCall(v.Args[0]) {
					p.external(d)
					break
				}
				m := p.callMem[v.Args[0]]
				if m == nil {
					continue // result of a call that never returns
				}
				d.kind = fgoOwned
				d.slot = p.idx[m]
				d.pos = 2 * p.idx[m]
				if !p.ownedResults(v.Args[0]) {
					// From code that does not count: take a reference
					// of our own (if it is a nogc object at all).
					p.reqs = append(p.reqs, &fgoReq{b: d.block, slot: d.slot, inc: true, v: v})
				}
			case ssaop.OpStructSelect:
				// A pointer held in a struct value (see splitStructs).
				x := v.Args[0]
				for x.Op == ssaop.OpStructSelect {
					x = x.Args[0]
				}
				switch {
				case x.Op == ssaop.OpArg:
					d.kind = fgoParam // borrowed, as the struct is
				case x.Op == ssaop.OpSelectN && fgoIsCall(x.Args[0]) && p.ownedResults(x.Args[0]):
					call := x.Args[0]
					m := p.callMem[call]
					if m == nil {
						continue // result of a call that never returns
					}
					if v.Block != call.Block {
						p.f.Fatalf("fgo rc: %v read from result %v in another block", v, x)
					}
					d.kind = fgoOwned
					d.slot = p.idx[m]
					d.pos = 2 * p.idx[m]
				default:
					p.external(d)
				}
			case ssaop.OpPhi:
				d.kind = fgoOwned
			case ssaop.OpArg:
				d.kind = fgoParam
				if fgoArgOwned(v) {
					d.kind = fgoOwned // slot 0 and position 0 of the entry block
				}
			case ssaop.OpLoad:
				// classified once uses are known
			case ssaop.OpSlicePtr, ssaop.OpSlicePtrUnchecked:
				if v.Args[0].Op != ssaop.OpLoad {
					p.external(d)
				}
				// else: the array of a slice loaded from memory,
				// classified once uses are known (classifyLoads)
			default:
				p.external(d)
			}
			p.defs[v] = d
			p.order = append(p.order, d)
		}
	}
}

// borrowDescents borrows each phi that only walks down from a parameter
// through the arrays of slices read from fields of the objects it walks
// (t = &t.Kids[j] in a loop): every argument is a parameter, nil, another
// such phi, or an address into the array of a slice loaded from a field
// of one of those. Such an array is never a counted object: nogc code
// allocates structs one at a time, never as a slice's array, and keeps
// buffers of its own only for slices of scalars and of nogc pointers
// (see view), which are left out; a slice made over a nogc object is
// handed to the GC when it is stored. So the array is GC managed, and
// the phi, a pointer the GC sees, keeps it alive whatever later stores
// replace the field that held it (insertWord's slices.Insert). Where the
// walk starts, a borrowed parameter is kept alive by the caller
// (fgoParam), and an owned one by its own reference, which is kept over
// the phi's uses (fgoDerived; a phi reaching two owned parameters stays
// owned). Only a parameter, a single object for the whole call, can start
// a walk: a call result in a loop would be a new object each time round.
// A walk can also start at an address inside a parameter, or inside a
// call result defined before the walk's loop (&p.A, once count is
// inlined): the phi is then derived from that object, which is kept alive
// over the walk. Owning the phi there handed the object to the GC and
// then released &p.A, the object's own address at offset 0, a count it
// never took, which left it uncollectable (#219).
// Owning the phi instead cost a hand-off of the array and a release of
// an interior pointer at every step (#211).
func (p *fgoRCPass) borrowDescents() {
	cand := map[*ssa.Value]bool{}
	for _, d := range p.order {
		if d.v.Op == ssaop.OpPhi && d.kind == fgoOwned {
			cand[d.v] = true
		}
	}
	if len(cand) == 0 {
		return
	}
	// start reports whether v, not a phi, is where a walk can start.
	start := func(v *ssa.Value) bool {
		d := p.defs[v]
		return d != nil && v.Op == ssaop.OpArg && (d.kind == fgoParam || d.kind == fgoOwned)
	}
	ok := func(v *ssa.Value) bool { return v != nil && (cand[v] || start(v)) }
	// interior returns the object phi argument a, an address inside a
	// parameter or a call result, starts a walk in (&p.A), or nil. A call
	// result must be defined before the walk's loop (its block strictly
	// dominates the phi's), so it is one object for the whole walk (#219).
	sdom := p.f.Sdom()
	interior := func(phi, a *ssa.Value) *ssa.Value {
		if fgoIsRef(a) || !a.Type.IsPtr() {
			return nil
		}
		r, off := fgoAddrBase(a)
		if r == nil || off < 0 || p.defs[r] == nil {
			return nil
		}
		switch d := p.defs[r]; {
		case r.Op == ssaop.OpArg && (d.kind == fgoParam || d.kind == fgoOwned):
		case r.Op == ssaop.OpSelectN && d.kind == fgoOwned && r.Block != phi.Block && sdom.IsAncestorEq(r.Block, phi.Block):
		default:
			return nil
		}
		return r
	}
	// owners returns the owned parameters phi v takes values from.
	owners := func(v *ssa.Value) map[*ssa.Value]bool {
		own := map[*ssa.Value]bool{}
		seen := map[*ssa.Value]bool{v: true}
		work := []*ssa.Value{v}
		for len(work) > 0 {
			w := work[len(work)-1]
			work = work[:len(work)-1]
			for _, a := range w.Args {
				if r := interior(w, a); r != nil {
					if p.defs[r].kind == fgoOwned {
						own[r] = true
					}
					continue
				}
				if !fgoIsRef(a) {
					continue
				}
				switch r := fgoAlias(a); {
				case cand[r] && !seen[r]:
					seen[r] = true
					work = append(work, r)
				case !cand[r] && start(r) && p.defs[r].kind == fgoOwned:
					own[r] = true
				}
			}
		}
		return own
	}
	for changed := true; changed; {
		changed = false
		for _, d := range p.order {
			v := d.v
			if !cand[v] {
				continue
			}
			keep := len(owners(v)) <= 1
			for _, a := range v.Args {
				keep = keep && (interior(v, a) != nil || p.descentArg(a, ok))
			}
			if !keep {
				delete(cand, v)
				changed = true
			}
		}
	}
	for _, d := range p.order {
		if !cand[d.v] {
			continue
		}
		d.kind = fgoParam
		for o := range owners(d.v) {
			d.kind = fgoDerived
			d.owner = p.defs[o]
		}
	}
}

// descentArg reports whether phi argument a keeps a phi borrowed (see
// borrowDescents), given which values ok allows.
func (p *fgoRCPass) descentArg(a *ssa.Value, ok func(*ssa.Value) bool) bool {
	if fgoIsRef(a) {
		r := fgoAlias(a)
		return r.Op == ssaop.OpConstNil || ok(r)
	}
	root, _ := fgoAddrBase(a)
	if root == nil || root.Op != ssaop.OpSlicePtr && root.Op != ssaop.OpSlicePtrUnchecked {
		return false
	}
	L := root.Args[0]
	if L.Op != ssaop.OpLoad || !L.Type.IsSlice() || types.FgoScalar(L.Type.Elem()) || types.FgoPtrSliceType(L.Type) {
		return false
	}
	holder, off := fgoAddrBase(L.Args[0])
	return off >= 0 && ok(holder)
}

// external makes d, a pointer taken from GC managed data (an interface,
// a conversion), a counted reference, if it is a nogc object at all: the
// GC keeps the object alive until then.
func (p *fgoRCPass) external(d *fgoDef) {
	d.kind = fgoOwned
	d.pos = p.valPos(d.v)
	d.slot = d.pos / 2
	p.reqs = append(p.reqs, &fgoReq{b: d.block, slot: d.slot, inc: true, v: d.v})
}

// valPos is the position in its block's memory chain from which v can
// be computed.
func (p *fgoRCPass) valPos(v *ssa.Value) int {
	switch {
	case v.Op == ssaop.OpLoad:
		return p.memPos(v.Block, v.MemoryArg())
	case v.Op == ssaop.OpSelectN && fgoIsCall(v.Args[0]):
		return p.opPos(v.Args[0])
	case v.Op == ssaop.OpPhi, v.Op == ssaop.OpArg:
		return 0
	}
	pos := 0
	if m := v.MemoryArg(); m != nil {
		pos = p.memPos(v.Block, m)
	}
	for _, a := range v.Args {
		if a.Block == v.Block && !a.Type.IsMemory() && a.Op != ssaop.OpPhi {
			pos = max(pos, p.valPos(a))
		}
	}
	return pos
}

// escapeAt hands root's object to the GC (runtime.fgoRCHandoff) at slot
// of b, for a use that takes it where the counting pass cannot follow.
func (p *fgoRCPass) escapeAt(root *ssa.Value, b *ssa.Block, slot int) {
	if p.withRoots[root] {
		p.withOutlives(root, fgoEscapeReason(p.cur))
	}
	if p.strict && p.cur != nil {
		p.refuse(root, p.cur)
	}
	p.reqs = append(p.reqs, &fgoReq{b: b, slot: slot, order: fgoOrderInc, escape: true, v: root})
}

// fgoRCFieldAt reports whether address a is a nogc pointer field of a
// nogc object, which the counting pass tracks; anything else is GC
// managed. The field may be nested in struct fields and array elements
// of the object, which counts it all the same (runtime.fgoRCDescOf).
func fgoRCFieldAt(a *ssa.Value) bool {
	if fgoTaggedAddr(a) != nil {
		return true
	}
	base, off := fgoAddrBase(a)
	if base == nil {
		return false
	}
	if off < 0 {
		// An array element at an index not known here.
		return a.Type.IsPtr() && a.Type.Elem().FgoIsRCPtr() && fgoArrayRefs(base.Type.Elem())
	}
	path, _ := types.FgoRCPtrPath(base.Type.Elem(), off)
	return path != nil
}

// fgoRCLeaf returns the field holding the nogc pointer at offset off of
// struct type t (the pointer, or an array of them, maybe nested in other
// struct fields and array elements) and the pointer's type, or nils.
func fgoRCLeaf(t *types.Type, off int64) (*types.Field, *types.Type) {
	if path, pt := types.FgoRCPtrPath(t, off); path != nil {
		return path[len(path)-1].Field, pt
	}
	return nil, nil
}

// fgoArrayRefs reports whether a value of type t has an array holding
// nogc pointers, in itself or nested in its struct fields.
func fgoArrayRefs(t *types.Type) bool {
	switch {
	case t.IsArray():
		return types.FgoHoldsRCPtr(t)
	case t.IsStruct():
		for _, f := range t.Fields() {
			if fgoArrayRefs(f.Type) {
				return true
			}
		}
	}
	return false
}

// fgoTaggedAddr returns the field tagged `fgo:"nogc"` that address a
// points to, found from the struct (or array) pointers a is computed
// from, or nil. Such a field may be nested in fields and array elements
// of its object; a counted object counts it all the same.
func fgoTaggedAddr(a *ssa.Value) *types.Field {
	off := int64(0)
	for {
		if t := a.Type; t.IsPtr() && (t.Elem().IsStruct() || t.Elem().IsArray()) {
			if f := types.FgoTaggedAt(t.Elem(), off); f != nil {
				return f
			}
		}
		switch a.Op {
		case ssaop.OpOffPtr:
			off += a.AuxInt
			a = a.Args[0]
		case ssaop.OpCopy, ssaop.OpNilCheck:
			a = a.Args[0]
		default:
			return nil
		}
	}
}

// markCall marks root's most recent use as a call argument.
func (p *fgoRCPass) markCall(root *ssa.Value) {
	if d := p.defs[root]; d != nil && len(d.uses) > 0 {
		d.uses[len(d.uses)-1].call = true
	}
}

func (p *fgoRCPass) addUse(root *ssa.Value, u fgoUse) {
	if u.consuming && p.withRoots[root] && p.cur != nil && p.cur.Op != ssaop.OpPhi {
		p.withOutlives(root, "")
	}
	if d := p.defs[root]; d != nil {
		d.uses = append(d.uses, u)
	}
}

func (p *fgoRCPass) collectUses() {
	p.users = map[*ssa.Value][]*ssa.Value{}
	p.elems = map[*ssa.Value]fgoElem{}
	for _, b := range p.f.Blocks {
		for _, v := range b.Values {
			for _, a := range v.Args {
				p.users[a] = append(p.users[a], v)
			}
		}
	}
	for _, b := range p.f.Blocks {
		for _, u := range b.Values {
			switch u.Op {
			case ssaop.OpCopy:
				if u.Type.FgoIsRCPtr() || !u.Args[0].Type.FgoIsRCPtr() {
					continue // followed through to their users
				}
				// A conversion to another pointer type: escapes (see use).
			case ssaop.OpNilCheck, ssaop.OpOffPtr, ssaop.OpAddPtr, ssaop.OpPtrIndex:
				continue // followed through to their users
			}
			for i, a := range u.Args {
				if a.Type.IsMemory() {
					continue
				}
				var root *ssa.Value
				direct := false
				if fgoIsRef(a) {
					root, direct = fgoAlias(a), true
				} else if a.Type.IsPtrShaped() {
					root, _ = fgoAddrBase(a)
				}
				if root == nil || root.Op == ssaop.OpConstNil {
					continue
				}
				p.use(u, i, root, direct)
			}
		}
	}
}

func (p *fgoRCPass) use(u *ssa.Value, i int, root *ssa.Value, direct bool) {
	b := u.Block
	p.cur = u
	defer func() { p.cur = nil }()
	if p.withEnds[u] != nil {
		// The end of a with statement's scope: a use that only keeps
		// the object alive up to there.
		p.addUse(root, fgoUse{b: b, pos: p.opPos(u)})
		return
	}
	if p.withBegins[u] != nil {
		// The beginning: the result takes the reference over.
		p.addUse(root, fgoUse{b: b, pos: p.opPos(u), call: true, consuming: direct})
		return
	}
	// handOff hands root's object to the GC right before (or, for a
	// value, right after) u, which takes the pointer, or one into the
	// object, where the pass cannot follow it.
	handOff := func(pos int, before bool) {
		slot := p.slotAfter(b, pos)
		if before {
			slot = p.slotBefore(b, pos)
		}
		p.escapeAt(root, b, slot)
		p.addUse(root, fgoUse{b: b, pos: pos, noreturn: pos >= fgoEnd && fgoIsCall(u)})
	}
	switch {
	case u.Op == ssaop.OpLoad && i == 0:
		p.addUse(root, fgoUse{b: b, pos: p.memPos(b, u.MemoryArg())})
		switch t := u.Type; {
		case t.IsString() || t.IsSlice() && (types.FgoScalar(t.Elem()) || types.FgoPtrSliceType(t)):
			p.view(u, root)
		case (t.IsStruct() || t.IsArray()) && fgoHoldsRef(t):
			// A copy of counted references nothing counts.
			p.escapeAt(root, b, p.slotAfter(b, p.memPos(b, u.MemoryArg())))
		}
	case u.Op == ssaop.OpStore && i == 0, u.Op == ssaop.OpZero && i == 0, u.Op == ssaop.OpMove && i <= 1:
		pos := p.opPos(u)
		var t *types.Type
		if u.Op == ssaop.OpStore {
			t = u.Aux.(*types.Type)
		} else {
			t, _ = u.Aux.(*types.Type)
		}
		if t != nil && !t.FgoIsRCPtr() && (t.IsStruct() || t.IsArray()) && fgoHoldsRef(t) {
			// Copying counted references in or out wholesale: let the
			// GC have the object instead.
			handOff(pos, true)
			return
		}
		p.addUse(root, fgoUse{b: b, pos: pos})
	case u.Op == ssaop.OpStore && i == 1:
		if !direct {
			handOff(p.opPos(u), true) // a pointer into the object, stored
			return
		}
		if !u.Aux.(*types.Type).FgoIsRCPtr() || !fgoRCFieldAt(u.Args[0]) {
			// Into GC managed memory: the GC holds the object.
			handOff(p.opPos(u), true)
			return
		}
		p.addUse(root, fgoUse{b: b, pos: p.opPos(u), consuming: true})
	case direct && (u.Op == ssaop.OpConvert || u.Op == ssaop.OpCopy) && p.onlyToNogcPkg(u):
		// Converted for fgo/nogc's own functions, which only look.
		p.addUse(root, fgoUse{b: b, pos: p.valPos(u)})
		for _, w := range p.users[u] {
			if fgoIsCall(w) {
				p.addUse(root, fgoUse{b: w.Block, pos: p.opPos(w)})
			}
		}
	case direct && u.Op == ssaop.OpStructMake && fgoStructRefs(u.Type):
		// Held in a struct value: used where the value goes.
		p.structUses(root, u, map[*ssa.Value]bool{})
	case direct && (u.Op == ssaop.OpIMake || u.Op == ssaop.OpStructMake || u.Op == ssaop.OpArrayMake1 ||
		u.Op == ssaop.OpConvert || u.Op == ssaop.OpCopy || u.Op == ssaop.OpNilCheck && !u.Type.FgoIsRCPtr()):
		// Into an interface, an aggregate, or another pointer type: GC
		// managed from here on.
		handOff(p.valPos(u), false)
	case fgoIsCall(u) && fgoNogcPkgCallee(u):
		p.addUse(root, fgoUse{b: b, pos: p.opPos(u)})
	case fgoIsCall(u) && u.Op != ssaop.OpTailLECall && (direct && !fgoArgRC(u, i) || p.handsOff(u, i, direct)):
		// A parameter of another type (a shape, any, unsafe.Pointer), or
		// of a function that does not count and may keep or change it.
		handOff(p.opPos(u), true)
	case fgoIsCall(u):
		pos := p.opPos(u)
		consuming := direct && fgoArgOwnedAt(u, i)
		defer func() { p.markCall(root) }()
		if u.Op == ssaop.OpTailLECall && !consuming && direct && p.defs[root] != nil && p.defs[root].kind == fgoOwned {
			p.errorf(u.Pos, "cannot pass an owned nogc pointer to a tail call")
			return
		}
		p.addUse(root, fgoUse{b: b, pos: pos, noreturn: pos >= fgoEnd, consuming: consuming})
		if !direct && fgoArgOwnedAt(u, i) && !fgoRuntimeCallee(u.Aux.(*ssa.AuxCall).Fn) {
			p.ownedInterior(root, u, i, b, pos)
		}
	case u.Op == ssaop.OpMakeResult:
		if !direct || !p.nogcABI {
			// A pointer into the object, or a result for code that
			// does not count: the GC takes the object.
			handOff(fgoEnd, true)
			return
		}
		p.addUse(root, fgoUse{b: b, pos: fgoEnd, consuming: true})
	case u.Op == ssaop.OpPhi && p.defs[u] != nil && (p.defs[u].kind == fgoParam || p.defs[u].kind == fgoDerived):
		// A borrowed descent (borrowDescents): neither the parameter nor
		// the array the address points into is taken over or handed off.
		p.addUse(root, fgoUse{b: b.Preds[i].B, pos: fgoEnd})
	case u.Op == ssaop.OpPhi:
		if !direct || !fgoIsRef(u) {
			p.escapeAt(root, b.Preds[i].B, p.endSlot(b.Preds[i].B))
			p.addUse(root, fgoUse{b: b.Preds[i].B, pos: fgoEnd})
			return
		}
		p.addUse(root, fgoUse{b: b.Preds[i].B, pos: fgoEnd, consuming: true})
	case u.Op == ssaop.OpIsNonNil:
	case u.Op == ssaop.OpEqPtr || u.Op == ssaop.OpNeqPtr:
		if u.Args[1-i].Op == ssaop.OpConstNil {
			return
		}
		p.addUse(root, fgoUse{b: b, pos: fgoEnd})
	case !direct && i == 0 && fgoScalarAtomic(u):
		// An atomic operation on a scalar field.
		p.addUse(root, fgoUse{b: b, pos: p.opPos(u)})
	default:
		if u.Type.IsMemory() || fgoIsCall(u) {
			handOff(p.opPos(u), true)
			return
		}
		handOff(p.valPos(u), false)
	}
}

// ownedInterior gives call, whose i'th parameter is owned, the reference
// it will release when the argument is an address inside root's object
// (&p.A) rather than root itself (#215). Counting assumes a nogc pointer
// points to the start of its object, so at offset 0 the callee's release
// is root's: count root once more for it. Anywhere else (or at an offset
// not known), hand root's object to the GC first: the runtime then sees
// an address inside it as no object at all and ignores both counts.
func (p *fgoRCPass) ownedInterior(root, call *ssa.Value, i int, b *ssa.Block, pos int) {
	slot := p.slotBefore(b, pos)
	if base, off := fgoAddrBase(call.Args[i]); base == nil || off != 0 {
		p.escapeAt(root, b, slot)
	}
	// After the hand-off at the same slot: requests keep their order
	// within a slot and order.
	p.reqs = append(p.reqs, &fgoReq{b: b, slot: slot, order: fgoOrderInc, inc: true, v: call.Args[i]})
}

// structUses records the uses of root, held in struct value sm (a
// StructMake), where sm goes: returned from a nogc function (which takes
// the reference), passed to one (which borrows it), or held in another
// struct value. Anywhere else, root's object is handed to the GC.
func (p *fgoRCPass) structUses(root, sm *ssa.Value, seen map[*ssa.Value]bool) {
	for _, w := range p.users[sm] {
		if seen[w] {
			continue
		}
		seen[w] = true
		for j, a := range w.Args {
			if a == sm {
				p.structSink(root, w, j, seen)
			}
		}
	}
}

// structSink records the use of root, held in the struct value that is
// argument j of w.
func (p *fgoRCPass) structSink(root, w *ssa.Value, j int, seen map[*ssa.Value]bool) {
	b := w.Block
	switch {
	case w.Op == ssaop.OpStructMake && fgoStructRefs(w.Type):
		p.structUses(root, w, seen)
		return
	case w.Op == ssaop.OpMakeResult && p.nogcABI:
		p.addUse(root, fgoUse{b: b, pos: fgoEnd, consuming: true})
		return
	case w.Op == ssaop.OpStaticLECall && fgoNogcCallee(w.Aux.(*ssa.AuxCall).Fn) && int64(j) < w.Aux.(*ssa.AuxCall).NArgs():
		// Struct parameters are borrowed.
		pos := p.opPos(w)
		p.addUse(root, fgoUse{b: b, pos: pos, noreturn: pos >= fgoEnd, call: true})
		return
	}
	cur := p.cur
	p.cur = w
	defer func() { p.cur = cur }()
	switch {
	case w.Op == ssaop.OpPhi:
		pred := b.Preds[j].B
		p.escapeAt(root, pred, p.endSlot(pred))
		p.addUse(root, fgoUse{b: pred, pos: fgoEnd})
	case w.Op == ssaop.OpMakeResult:
		p.escapeAt(root, b, p.slotBefore(b, fgoEnd))
		p.addUse(root, fgoUse{b: b, pos: fgoEnd})
	case w.Type.IsMemory() || fgoIsCall(w):
		pos := p.opPos(w)
		p.escapeAt(root, b, p.slotBefore(b, pos))
		p.addUse(root, fgoUse{b: b, pos: pos, noreturn: pos >= fgoEnd && fgoIsCall(w)})
	default:
		pos := p.valPos(w)
		p.escapeAt(root, b, p.slotAfter(b, pos))
		p.addUse(root, fgoUse{b: b, pos: pos})
	}
}

// refuse reports, in strict nogc code, that use u would hand root's
// object to the garbage collector.
func (p *fgoRCPass) refuse(root, u *ssa.Value) {
	pos := u.Pos
	if !pos.IsKnown() {
		pos = root.Pos
	}
	if !p.fromNogc(root, map[*ssa.Value]bool{}) {
		return
	}
	why := fgoEscapeReason(u)
	if u.Op == ssaop.OpStore || u.Op == ssaop.OpMove {
		why = p.storeReason(u.Args[0])
		if u.Op == ssaop.OpStore && p.tempConvertedToInterface(u) {
			why = "converted to an interface"
		}
	}
	p.refuseAt(pos, root, why)
}

// tempConvertedToInterface reports whether store st saves a value in a
// compiler temporary for an interface conversion on the same line. Since
// Go 1.28, temporaries can share stack slots, so where the slot goes next
// says nothing about this use.
func (p *fgoRCPass) tempConvertedToInterface(st *ssa.Value) bool {
	addr := st.Args[0]
	if addr.Op != ssaop.OpLocalAddr {
		return false
	}
	if n, ok := addr.Aux.(*ir.Name); !ok || !n.AutoTemp() {
		return false
	}
	for _, w := range p.users[st.Args[1]] {
		if w.Op == ssaop.OpIMake && w.Pos.SameFileAndLine(st.Pos) {
			return true
		}
	}
	return false
}

// refuseAt reports at pos, in strict nogc code, that root's object
// escapes to the garbage collector for the reason why.
func (p *fgoRCPass) refuseAt(pos src.XPos, root *ssa.Value, why string) {
	pos = pos.WithNotStmt()
	if p.refused[pos] {
		return
	}
	if p.refused == nil {
		p.refused = map[src.XPos]bool{}
	}
	p.refused[pos] = true
	p.errorf(pos, "strict: %s escapes to the garbage collector: %s", p.nameOf(root), why)
}

// nameOf names root for an error message: a variable holding it, or
// "a nogc object".
func (p *fgoRCPass) nameOf(root *ssa.Value) string {
	if p.names == nil {
		p.names = map[*ssa.Value]string{}
		for _, n := range p.f.Names {
			for _, v := range p.f.NamedValues[n] {
				if _, ok := p.names[v]; !ok && n.N != nil {
					p.names[v] = n.N.Sym().Name
				}
			}
		}
	}
	if name := p.names[root]; name != "" && !strings.HasPrefix(name, "~") && !strings.Contains(name, ".") {
		return name
	}
	return "a nogc object"
}

// findWithEnds finds the calls marking where the scope of a with
// statement freeing its value begins and ends (see
// cmd/compile/internal/noder's forgo_with.go), and the objects they
// free: the results of the begin calls, which take the value over.
func (p *fgoRCPass) findWithEnds() {
	for _, b := range p.f.Blocks {
		for _, v := range b.Values {
			switch fn := fgoWithMarker(v); fn {
			case "_fgoWithBegin", "_fgoWithEnd":
				if p.withEnds == nil {
					p.withEnds = map[*ssa.Value]*ssa.Value{}
					p.withBegins = map[*ssa.Value]*ssa.Value{}
					p.withRoots = map[*ssa.Value]bool{}
				}
				if fn == "_fgoWithEnd" {
					p.withEnds[v] = fgoAlias(v.Args[len(v.Args)-2])
					continue
				}
				for _, u := range b.Values {
					if u.Op == ssaop.OpSelectN && u.Args[0] == v && !u.Type.IsMemory() {
						u.Type = v.Args[len(v.Args)-2].Type // not the shape
						p.withBegins[v] = u
						p.withRoots[u] = true
					}
				}
			}
		}
	}
}

// fgoWithMarker returns the name of the with statement scope marker v
// calls, or "".
func fgoWithMarker(v *ssa.Value) string {
	if !fgoIsCall(v) {
		return ""
	}
	aux, ok := v.Aux.(*ssa.AuxCall)
	if !ok || aux.Fn == nil {
		return ""
	}
	name := aux.Fn.Name
	for _, m := range []string{"_fgoWithBegin", "_fgoWithEnd"} {
		if strings.Contains(name, "."+m+"[") {
			return m
		}
	}
	return ""
}

// checkWithRoots reports each object a with statement frees that is not
// one nogc code allocated, or got from a nogc function's result: the
// with statement would not hold its only reference.
func (p *fgoRCPass) checkWithRoots() {
	for call, res := range p.withBegins {
		root := fgoAlias(call.Args[len(call.Args)-2])
		d := p.defs[root]
		if d == nil || d.kind != fgoOwned || root.Op == ssaop.OpLoad || !p.fromNogc(root, map[*ssa.Value]bool{}) {
			p.errorf(call.Pos, "with: %s is not a new nogc object (an allocation, or a nogc function's result), so the with statement cannot free it", p.nameOf(res))
		}
	}
}

// withOutlives reports that the use being looked at keeps a reference
// to root, an object a with statement frees, past the statement.
func (p *fgoRCPass) withOutlives(root *ssa.Value, why string) {
	if u := p.cur; u != nil {
		aux, _ := u.Aux.(*ssa.AuxCall)
		switch {
		case u.Op == ssaop.OpMakeResult:
			why = "returned"
		case aux != nil && aux.Fn != nil && strings.HasPrefix(aux.Fn.Name, "runtime.fgoRCStore"):
			why = "stored in another object"
		case why == "" || u.Op == ssaop.OpStore:
			why = "passed to a function that keeps it"
			if u.Op == ssaop.OpStore {
				why = "stored in another object"
			}
		}
	}
	pos := root.Pos
	if p.cur != nil && p.cur.Pos.IsKnown() {
		pos = p.cur.Pos
	}
	pos = pos.WithNotStmt()
	if p.refused[pos] {
		return
	}
	if p.refused == nil {
		p.refused = map[src.XPos]bool{}
	}
	p.refused[pos] = true
	p.errorf(pos, "with: %s outlives its with statement: %s", p.nameOf(root), why)
}

// removeWithEnds removes the begin marker calls: each handed its
// argument's reference over to its result, which now is the argument
// again. It turns each end marker into a call to runtime.fgoWithEnd,
// which checks that the with statement holds the object's only
// reference, right before its release: code the pass cannot see, such
// as a callee handing the object to the GC, could have kept another.
func (p *fgoRCPass) removeWithEnds() {
	f := p.f
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if v.Op == ssaop.OpSelectN && p.withBegins[v.Args[0]] != nil {
				call := v.Args[0]
				if v.Type.IsMemory() {
					v.CopyOf(call.MemoryArg())
				} else {
					v.CopyOf(call.Args[len(call.Args)-2])
				}
			}
		}
	}
	for call := range p.withBegins {
		call.Reset(ssaop.OpInvalid)
	}
	fn := p.lookup("fgoWithEnd")
	for call := range p.withEnds {
		x, mem := call.Args[len(call.Args)-2], call.MemoryArg()
		aux := ssa.StaticAuxCall(fn, f.ABIDefault.ABIAnalyzeTypes([]*types.Type{x.Type}, nil))
		call.ResetArgs()
		call.Aux = aux
		call.Type = aux.LateExpansionResultType()
		call.AddArgs(x, mem)
		call.AuxInt = types.RoundUp(f.Config.Ctxt.Arch.FixedFrameSize+int64(types.PtrSize), int64(types.RegSize))
	}
}

// fromNogc reports whether v points to an object nogc code allocated or
// was given by other nogc code, rather than one it loaded from a global
// or got from code that is not nogc.
func (p *fgoRCPass) fromNogc(v *ssa.Value, seen map[*ssa.Value]bool) bool {
	if seen[v] {
		return false
	}
	seen[v] = true
	switch v.Op {
	case ssaop.OpSelectN:
		if aux, ok := v.Args[0].Aux.(*ssa.AuxCall); ok && aux.Fn != nil {
			name := aux.Fn.Name
			return strings.HasPrefix(name, "runtime.fgoRCNew") || strings.Contains(name, ir.FgoNogcPrefix)
		}
	case ssaop.OpArg:
		return p.nogcABI
	case ssaop.OpPhi:
		for _, a := range v.Args {
			if p.fromNogc(a, seen) {
				return true
			}
		}
	case ssaop.OpCopy, ssaop.OpConvert, ssaop.OpNilCheck, ssaop.OpStructSelect:
		return p.fromNogc(v.Args[0], seen)
	case ssaop.OpLoad:
		b := fgoAddrRoot(v.Args[0])
		return b != nil && b.Type.IsPtrShaped() && p.fromNogc(b, seen)
	}
	return false
}

// fgoAddrRoot follows address arithmetic on a back to the pointer or
// symbol address it starts from.
func fgoAddrRoot(a *ssa.Value) *ssa.Value {
	for {
		switch a.Op {
		case ssaop.OpOffPtr, ssaop.OpAddPtr, ssaop.OpPtrIndex, ssaop.OpCopy, ssaop.OpNilCheck:
			a = a.Args[0]
		default:
			return a
		}
	}
}

// storeReason says where a store to addr puts a nogc object.
func (p *fgoRCPass) storeReason(addr *ssa.Value) string {
	return p.storeReasonAt(fgoAddrRoot(addr), map[*ssa.Value]bool{})
}

func (p *fgoRCPass) storeReasonAt(base *ssa.Value, seen map[*ssa.Value]bool) string {
	const generic = "stored in garbage collected memory"
	if seen[base] {
		return generic
	}
	seen[base] = true
	switch {
	case base.Op == ssaop.OpPhi:
		for _, a := range base.Args {
			if why := p.storeReasonAt(fgoAddrRoot(a), seen); why != generic {
				return why
			}
		}
	case base.Op == ssaop.OpAddr:
		if sym, ok := base.Aux.(*obj.LSym); ok {
			return "stored in global " + sym.Name[strings.LastIndex(sym.Name, ".")+1:]
		}
	case base.Op == ssaop.OpSelectN && fgoIsCall(base.Args[0]):
		if aux, ok := base.Args[0].Aux.(*ssa.AuxCall); ok && aux.Fn != nil {
			switch {
			case strings.HasPrefix(aux.Fn.Name, "runtime.mapassign"):
				return "stored in a map"
			case aux.Fn.Name == "runtime.growslice":
				return "appended to a slice"
			}
		}
		if why := p.passedOn(base); why != "" {
			return why
		}
		return "stored in a garbage collected object"
	case base.Op == ssaop.OpLocalAddr:
		if why := p.passedOn(base); why != "" {
			return why
		}
	}
	if base.Type.IsPtr() && base.Type.Elem().IsArray() {
		return "stored in a slice"
	}
	for base.Op == ssaop.OpSlicePtr || base.Op == ssaop.OpLoad {
		base = fgoAddrRoot(base.Args[0])
	}
	if sym, ok := base.Aux.(*obj.LSym); ok && base.Op == ssaop.OpAddr {
		return "stored in memory reached from global " + sym.Name[strings.LastIndex(sym.Name, ".")+1:]
	}
	return "stored in garbage collected memory"
}

// passedOn says where memory at ptr, holding a nogc object, is taken:
// to a goroutine, a channel or a closure.
func (p *fgoRCPass) passedOn(ptr *ssa.Value) string {
	seen := map[*ssa.Value]bool{}
	work := []*ssa.Value{ptr}
	for len(work) > 0 {
		v := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[v] {
			continue
		}
		seen[v] = true
		for _, w := range p.users[v] {
			switch {
			case w.Op == ssaop.OpClosureLECall || w.Op == ssaop.OpClosureCall:
				return "captured by a closure"
			case fgoIsCall(w):
				if aux, ok := w.Aux.(*ssa.AuxCall); ok && aux.Fn != nil {
					switch name := aux.Fn.Name; {
					case strings.HasPrefix(name, "runtime.newproc"):
						return "captured by a goroutine"
					case strings.HasPrefix(name, "runtime.chansend"), strings.HasPrefix(name, "runtime.selectnbsend"):
						return "sent on a channel"
					}
				}
			case w.Op == ssaop.OpStore && w.Args[1] == v:
				// The closure's address, stored: follow where it goes.
				if b, _ := fgoAddrBase(w.Args[0]); b != nil {
					work = append(work, b)
				}
			case w.Op == ssaop.OpOffPtr || w.Op == ssaop.OpCopy || w.Op == ssaop.OpConvert:
				work = append(work, w)
			}
		}
	}
	return ""
}

// fgoEscapeReason says where use u takes a nogc object that nogc code
// cannot follow.
func fgoEscapeReason(u *ssa.Value) string {
	switch u.Op {
	case ssaop.OpStore, ssaop.OpMove, ssaop.OpZero:
		return "stored in garbage collected memory"
	case ssaop.OpIMake:
		return "converted to an interface"
	case ssaop.OpMakeResult:
		return "returned to code that is not nogc"
	case ssaop.OpPhi:
		return "merged with a value nogc code does not count"
	case ssaop.OpLoad:
		return "copied out of the object with counted references"
	case ssaop.OpClosureLECall, ssaop.OpClosureCall:
		return "passed to a func value"
	case ssaop.OpInterLECall, ssaop.OpInterCall:
		return "passed to an interface method"
	}
	if aux, ok := u.Aux.(*ssa.AuxCall); ok && aux.Fn != nil {
		name := aux.Fn.Name
		switch {
		case strings.HasPrefix(name, "runtime.newproc"):
			return "passed to a goroutine"
		case strings.HasPrefix(name, "runtime.chansend"):
			return "sent on a channel"
		case strings.HasPrefix(name, "runtime.mapassign"):
			return "stored in a map"
		case strings.HasPrefix(name, "runtime.growslice"):
			return "appended to a slice"
		}
		return "passed to " + name + ", which may keep it"
	}
	if fgoIsCall(u) {
		return "passed to code that may keep it"
	}
	return "used where nogc code cannot follow it"
}

// fgoNogcPkgCallee reports whether call calls a function of package
// fgo/nogc, which only inspects the objects it is given.
func fgoNogcPkgCallee(call *ssa.Value) bool {
	aux, ok := call.Aux.(*ssa.AuxCall)
	return ok && aux.Fn != nil && strings.HasPrefix(aux.Fn.Name, "fgo/nogc.")
}

// onlyToNogcPkg reports whether u, a pointer conversion, flows only into
// calls to fgo/nogc's functions.
func (p *fgoRCPass) onlyToNogcPkg(u *ssa.Value) bool {
	us := p.users[u]
	if len(us) == 0 {
		return false
	}
	for _, w := range us {
		if !fgoIsCall(w) || !fgoNogcPkgCallee(w) {
			return false
		}
	}
	return true
}

// fgoHoldsRef reports whether a value of aggregate type t holds nogc
// pointers directly (not through other pointers).
func fgoHoldsRef(t *types.Type) bool {
	switch {
	case t.FgoIsRCPtr():
		return true
	case t.IsArray():
		return t.NumElem() > 0 && fgoHoldsRef(t.Elem())
	case t.IsStruct():
		for _, f := range t.Fields() {
			if fgoHoldsRef(f.Type) || types.FgoPtrSliceType(f.Type) {
				return true
			}
		}
	}
	return false
}

// fgoScalarAtomic reports whether u is an atomic operation whose operands
// other than the address are not pointers.
func fgoScalarAtomic(u *ssa.Value) bool {
	if !strings.HasPrefix(u.Op.String(), "Atomic") {
		return false
	}
	for _, a := range u.Args[1:] {
		if a.Type.IsPtrShaped() {
			return false
		}
	}
	return true
}

// view handles string or slice L, loaded from a field of root's object.
// It points into a buffer the object owns, so the object must outlive
// every use of it. Uses the pass can follow (reading and writing
// elements, slicing, and calls, which escape analysis has already shown
// do not keep it) extend root's life over them. If L flows anywhere else (into memory, or a phi), it is
// copied onto the GC heap right after the load instead.
func (p *fgoRCPass) view(L, root *ssa.Value) {
	var uses []fgoUse
	seen := map[*ssa.Value]bool{L: true}
	work := []*ssa.Value{L}
	for len(work) > 0 {
		w := work[len(work)-1]
		work = work[:len(work)-1]
		for _, u := range p.users[w] {
			switch {
			case u.Op == ssaop.OpStringPtr, u.Op == ssaop.OpStringMake, u.Op == ssaop.OpSliceMake, u.Op == ssaop.OpCopy,
				u.Op == ssaop.OpSlicePtr, u.Op == ssaop.OpSlicePtrUnchecked,
				u.Op == ssaop.OpOffPtr, u.Op == ssaop.OpAddPtr, u.Op == ssaop.OpPtrIndex:
				if !seen[u] {
					seen[u] = true
					work = append(work, u)
				}
			case u.Op == ssaop.OpStringLen, u.Op == ssaop.OpSliceLen, u.Op == ssaop.OpSliceCap, u.Op == ssaop.OpIsNonNil,
				u.Op == ssaop.OpEqPtr, u.Op == ssaop.OpNeqPtr:
			case u.Op == ssaop.OpLoad && u.Args[0] == w:
				uses = append(uses, fgoUse{b: u.Block, pos: p.memPos(u.Block, u.MemoryArg())})
				if u.Type.FgoIsRCPtr() {
					p.elems[u] = fgoElem{root, p.immutableSlice(L, root)}
				}
			case (u.Op == ssaop.OpStore || u.Op == ssaop.OpZero || u.Op == ssaop.OpMove) && u.Args[0] == w,
				u.Op == ssaop.OpMove && u.Args[1] == w:
				uses = append(uses, fgoUse{b: u.Block, pos: p.opPos(u)})
			case w == L && fgoIsCall(u) && p.isSet(u.Aux.(*ssa.AuxCall).Fn) && u.Args[1] == L && u.Block == L.Block:
				// Stored into another field: copy it right here, while
				// the object is surely alive, and let the store take
				// the copy. The object can then die (and give its
				// memory to the allocation the store may be filling)
				// before everything up to the store. (Only in the
				// load's block: a path that left it without reaching
				// the store would leak the copy.)
				p.dup(L, u)
			case fgoIsCall(u):
				pos := p.opPos(u)
				uses = append(uses, fgoUse{b: u.Block, pos: pos, noreturn: pos >= fgoEnd})
			case types.FgoPtrSliceType(L.Type) && (u.Op == ssaop.OpStore || u.Op == ssaop.OpZero || u.Op == ssaop.OpMove) && u.Args[0] == w:
				p.errorf(u.Pos, "cannot assign to an element of a slice of nogc pointers read from a field (rebuild the slice instead)")
				return
			default:
				pos := p.slotAfter(L.Block, p.memPos(L.Block, L.MemoryArg()))
				p.reqs = append(p.reqs, &fgoReq{b: L.Block, slot: pos, order: fgoOrderClone, clone: true, v: L})
				return
			}
		}
	}
	for _, u := range uses {
		p.addUse(root, u)
	}
}

// discardedResults recreates the values of nogc pointer results that a
// caller ignores (dead code elimination removed them), so the counting
// pass releases them like any other owned result.
func (p *fgoRCPass) discardedResults() {
	for _, b := range p.f.Blocks {
		for _, call := range slices.Clone(b.Values) {
			if !fgoIsCall(call) {
				continue
			}
			aux := call.Aux.(*ssa.AuxCall)
			have := map[int64]bool{}
			for _, v := range b.Values {
				if v.Op == ssaop.OpSelectN && v.Args[0] == call {
					have[v.AuxInt] = true
				}
			}
			for i := int64(0); i < aux.NResults(); i++ {
				if t := aux.TypeOfResult(i); fgoCounted(p.f, t) && !have[i] {
					b.NewValue1I(call.Pos, ssaop.OpSelectN, t, i, call)
				}
			}
		}
	}
}

// takeElems moves elements out of slices where Perceus would otherwise
// count them. When a function passes t.Kids[j] to an owned parameter of
// call C, with t owned, the element is counted and t's slice keeps its
// own reference, so the callee never sees it unique and can't reuse its
// memory. If nothing reads slot j after C (the rebuild around C splices
// t.Kids[:j] and t.Kids[j+1:]), C can take fgoPtrsTake's result instead:
// it moves the element out of the slice when t holds the only reference
// to its object, and counts it otherwise.
func (p *fgoRCPass) takeElems() {
	var users map[*ssa.Value][]*ssa.Value
	for _, b := range p.f.Blocks {
		for _, C := range b.Values {
			if C.Op != ssaop.OpStaticLECall {
				continue
			}
			for i, E := range C.Args {
				if E.Op != ssaop.OpLoad || !fgoCounted(p.f, E.Type) || !fgoArgOwnedAt(C, i) {
					continue
				}
				P0, J, jc := fgoElemAddr(E.Args[0])
				if P0 == nil || P0.Op != ssaop.OpSlicePtr || P0.Args[0].Op != ssaop.OpLoad || !types.FgoPtrSliceType(P0.Args[0].Type) {
					continue
				}
				root, off := fgoAddrBase(P0.Args[0].Args[0])
				if root == nil || off < 0 || !(root.Op == ssaop.OpArg && fgoArgOwned(root) || root.Op == ssaop.OpSelectN && fgoIsCall(root.Args[0])) {
					continue
				}
				if users == nil {
					users = map[*ssa.Value][]*ssa.Value{}
					for _, b := range p.f.Blocks {
						for _, v := range b.Values {
							for _, a := range v.Args {
								users[a] = append(users[a], v)
							}
						}
					}
				}
				if !p.takeable(E, root, off, J, jc, C, users) {
					continue
				}
				_, mem, res := p.callAt(b, C.Pos, p.syms.take, []*ssa.Value{root, E.Args[0]}, []*types.Type{E.Type}, C.MemoryArg())
				C.SetArg(i, res[0])
				C.SetArg(len(C.Args)-1, mem)
				users = nil
			}
		}
	}
}

// takeable reports whether element E (slot J of slice field off of root's
// object), passed to call C, can be moved out of the slice just before C:
// nothing may read the slot, or use E, after that.
func (p *fgoRCPass) takeable(E, root *ssa.Value, off int64, J *ssa.Value, jc int64, C *ssa.Value, users map[*ssa.Value][]*ssa.Value) bool {
	// Reads that happen before C, or that cannot follow it, are all
	// right. C must not be in a loop: a later iteration could read the
	// slot again.
	reach := map[*ssa.Block]bool{}
	work := []*ssa.Block{C.Block}
	for len(work) > 0 {
		b := work[len(work)-1]
		work = work[:len(work)-1]
		for _, e := range b.Succs {
			if !reach[e.B] {
				reach[e.B] = true
				work = append(work, e.B)
			}
		}
	}
	if reach[C.Block] {
		return false
	}
	reach[C.Block] = true
	before := fgoMemBefore(C.MemoryArg())
	early := func(v *ssa.Value) bool { return before[v.MemoryArg()] || !reach[v.Block] }

	// E itself is handed to C: nothing after may use it.
	ev := []*ssa.Value{E}
	for k := 0; k < len(ev); k++ {
		for _, u := range users[ev[k]] {
			switch {
			case u == C:
			case u.Op == ssaop.OpNilCheck, u.Op == ssaop.OpCopy, u.Op == ssaop.OpOffPtr:
				ev = append(ev, u)
			case u.Op == ssaop.OpLoad, fgoIsCall(u):
				if !early(u) {
					return false
				}
			case u.Op == ssaop.OpIsNonNil, u.Op == ssaop.OpEqPtr, u.Op == ssaop.OpNeqPtr:
			default:
				return false
			}
		}
	}

	// root must not reach a call after C (which could read the slot),
	// nor live on beyond this function.
	aliases := []*ssa.Value{root}
	for k := 0; k < len(aliases); k++ {
		for _, u := range users[aliases[k]] {
			switch {
			case (u.Op == ssaop.OpNilCheck || u.Op == ssaop.OpCopy) && u.Type.FgoIsRCPtr():
				aliases = append(aliases, u)
			case u.Op == ssaop.OpOffPtr:
				aliases = append(aliases, u)
			case u.Op == ssaop.OpLoad, u.Op == ssaop.OpStore && u.Args[0] == aliases[k]:
				if u.Op == ssaop.OpLoad && u.Type.IsSlice() && u.Args[0].Op == ssaop.OpOffPtr && u.Args[0].AuxInt == off {
					if !p.spliceOnly(u, E, J, jc, early, users) {
						return false
					}
				}
			case u.Op == ssaop.OpIsNonNil, u.Op == ssaop.OpEqPtr, u.Op == ssaop.OpNeqPtr:
			case u.Op == ssaop.OpPhi, u.Op == ssaop.OpMakeResult:
				if reach[u.Block] {
					return false
				}
			case fgoIsCall(u):
				for i, a := range u.Args {
					if a == aliases[k] && fgoArgOwnedAt(u, i) && reach[u.Block] {
						return false // root handed on
					}
				}
				if !early(u) {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

// spliceOnly reports whether slice V, loaded from the same field as
// element E (at index J), reads the field's elements only before E's
// load or only around index J.
func (p *fgoRCPass) spliceOnly(V, E, J *ssa.Value, jc int64, early func(*ssa.Value) bool, users map[*ssa.Value][]*ssa.Value) bool {
	// allEarly reports whether every read through v (a slice, pointer
	// into the slice, or value loaded from it) happens early.
	var allEarly func(v *ssa.Value) bool
	allEarly = func(v *ssa.Value) bool {
		for _, u := range users[v] {
			switch {
			case u.Op == ssaop.OpLoad || fgoIsCall(u):
				if u != E && !early(u) {
					return false
				}
			case u.Op == ssaop.OpSliceLen, u.Op == ssaop.OpSliceCap, u.Op == ssaop.OpIsNonNil:
			case u.Op == ssaop.OpSlicePtr, u.Op == ssaop.OpSliceMake, u.Op == ssaop.OpAddPtr, u.Op == ssaop.OpPtrIndex, u.Op == ssaop.OpCopy:
				if !allEarly(u) {
					return false
				}
			default:
				if !early(u) && u.Block != nil && u.Op != ssaop.OpIsSliceInBounds && u.Op != ssaop.OpIsInBounds {
					return false
				}
			}
		}
		return true
	}
	// splice: a slice made around J, read only by appends and len.
	splice := func(sm *ssa.Value) bool {
		for _, u := range users[sm] {
			switch {
			case u.Op == ssaop.OpSliceLen, u.Op == ssaop.OpSliceCap:
			case fgoIsCall(u) && u.Aux.(*ssa.AuxCall).Fn == p.syms.appendN:
			case fgoIsCall(u) && early(u):
			default:
				return false
			}
		}
		return true
	}
	for _, u := range users[V] {
		switch u.Op {
		case ssaop.OpSliceLen, ssaop.OpSliceCap:
			continue
		case ssaop.OpCopy:
			// The pass may replace a reload of the field by the first load.
			if !p.spliceOnly(u, E, J, jc, early, users) {
				return false
			}
			continue
		case ssaop.OpSlicePtr:
		default:
			if !allEarly(u) && !(fgoIsCall(u) || u.Op == ssaop.OpLoad) || (fgoIsCall(u) || u.Op == ssaop.OpLoad) && !early(u) {
				return false
			}
			continue
		}
		for _, w := range users[u] {
			switch {
			case w.Op == ssaop.OpSliceMake && w.Args[0] == u && (J != nil && w.Args[1] == J || J == nil && w.Args[1].Op == ssaop.OpConst64 && w.Args[1].AuxInt <= jc) && splice(w):
			case (w.Op == ssaop.OpAddPtr || w.Op == ssaop.OpPtrIndex) && fgoAfter(w, J, jc) && func() bool {
				for _, x := range users[w] {
					if x.Op != ssaop.OpSliceMake || x.Args[0] != w || !splice(x) {
						return false
					}
				}
				return true
			}():
			case w.Op == ssaop.OpLoad:
				if w != E && !early(w) {
					return false
				}
			default:
				if !allEarly(w) {
					return false
				}
			}
		}
	}
	return true
}

// fgoElemAddr matches the address of a slice element of pointer size,
// P + J*size or P + c*size, and returns P with J (nil for a constant
// index) and c.
func fgoElemAddr(a *ssa.Value) (P, J *ssa.Value, c int64) {
	switch a.Op {
	case ssaop.OpSlicePtr:
		return a, nil, 0
	case ssaop.OpPtrIndex:
		if a.Args[1].Op == ssaop.OpConst64 || a.Args[1].Op == ssaop.OpConst32 {
			return a.Args[0], nil, a.Args[1].AuxInt
		}
		return a.Args[0], a.Args[1], 0
	case ssaop.OpOffPtr:
		if a.Args[0].Op == ssaop.OpSlicePtr && a.AuxInt%int64(types.PtrSize) == 0 {
			return a.Args[0], nil, a.AuxInt / int64(types.PtrSize)
		}
	case ssaop.OpAddPtr:
		x := a.Args[1]
		if x.Op == ssaop.OpConst64 || x.Op == ssaop.OpConst32 {
			if x.AuxInt%int64(types.PtrSize) == 0 {
				return a.Args[0], nil, x.AuxInt / int64(types.PtrSize)
			}
			return nil, nil, 0
		}
		if (x.Op == ssaop.OpLsh64x64 || x.Op == ssaop.OpLsh32x32) && x.Args[1].Op == ssaop.OpConst64 {
			return a.Args[0], x.Args[0], 0
		}
		if x.Op == ssaop.OpMul64 || x.Op == ssaop.OpMul32 {
			if x.Args[1].Op == ssaop.OpConst64 || x.Args[1].Op == ssaop.OpConst32 {
				return a.Args[0], x.Args[0], 0
			}
			return a.Args[0], x.Args[1], 0
		}
	}
	return nil, nil, 0
}

// fgoAfter reports whether address w is P + i*size for an index i past
// element (J, c) of fgoElemAddr: J+k with k ≥ 1, or a constant above c.
// The offset may be masked, as slicing does for an empty result.
func fgoAfter(w, J *ssa.Value, c int64) bool {
	if w.Op != ssaop.OpAddPtr {
		return false
	}
	x := w.Args[1]
	if x.Op == ssaop.OpAnd64 || x.Op == ssaop.OpAnd32 {
		if x.Args[0].Op == ssaop.OpSlicemask {
			x = x.Args[1]
		} else {
			x = x.Args[0]
		}
	}
	if x.Op == ssaop.OpConst64 || x.Op == ssaop.OpConst32 {
		return J == nil && x.AuxInt%int64(types.PtrSize) == 0 && x.AuxInt/int64(types.PtrSize) > c
	}
	if J == nil || (x.Op != ssaop.OpLsh64x64 && x.Op != ssaop.OpLsh32x32 && x.Op != ssaop.OpMul64 && x.Op != ssaop.OpMul32) || len(x.Args) != 2 {
		return false
	}
	i := x.Args[0]
	if i.Op == ssaop.OpConst64 || i.Op == ssaop.OpConst32 {
		i = x.Args[1]
	}
	if i.Op != ssaop.OpAdd64 && i.Op != ssaop.OpAdd32 {
		return false
	}
	a, k := i.Args[0], i.Args[1]
	if a.Op == ssaop.OpConst64 || a.Op == ssaop.OpConst32 {
		a, k = k, a
	}
	return a == J && (k.Op == ssaop.OpConst64 || k.Op == ssaop.OpConst32) && k.AuxInt >= 1
}

// fgoMemBefore returns the memory states at or before mem.
func fgoMemBefore(mem *ssa.Value) map[*ssa.Value]bool {
	seen := map[*ssa.Value]bool{}
	work := []*ssa.Value{mem}
	for len(work) > 0 {
		m := work[len(work)-1]
		work = work[:len(work)-1]
		if m == nil || seen[m] {
			continue
		}
		seen[m] = true
		switch {
		case m.Op == ssaop.OpPhi:
			work = append(work, m.Args...)
		case m.Op == ssaop.OpSelectN:
			work = append(work, m.Args[0].MemoryArg())
		case m.Op == ssaop.OpInitMem:
		default:
			work = append(work, m.MemoryArg())
		}
	}
	return seen
}

// immutableSlice reports whether slice L, loaded from a field of root's
// object, comes from a field that is never reassigned.
func (p *fgoRCPass) immutableSlice(L, root *ssa.Value) bool {
	base, off := fgoAddrBase(L.Args[0])
	if base != root || off < 0 {
		return false
	}
	t := root.Type.Elem()
	for _, fld := range t.Fields() {
		if fld.Offset == off {
			return types.FgoFieldImmutable(t, fld)
		}
	}
	return false
}

// isNew reports whether fn allocates a fresh, zeroed nogc object.
func (p *fgoRCPass) isNew(fn *obj.LSym) bool {
	return fn == p.syms.new || fn == p.syms.newMixed
}

func (p *fgoRCPass) isSet(fn *obj.LSym) bool {
	return fn == p.syms.strSet || fn == p.syms.sliceSet
}

// dup copies string L, loaded from a nogc object, right after the load,
// for fgoStrSet call set to take instead of copying it later. The copy
// is kept in a shadow slot until set takes it, so a panic in between
// frees it.
func (p *fgoRCPass) dup(L, set *ssa.Value) {
	b := L.Block
	slot := p.slotAfter(b, p.memPos(b, L.MemoryArg()))
	r := &fgoReq{b: b, slot: slot, order: fgoOrderClone, clone: true, dup: set, v: L}
	n := p.f.NewLocal(L.Pos, p.f.Config.Types.BytePtr)
	p.bufs = append(p.bufs, n)
	p.reqs = append(p.reqs, r,
		&fgoReq{b: b, slot: slot, order: fgoOrderSet, shadow: n, tokOf: r},
		&fgoReq{b: set.Block, slot: p.slotBefore(set.Block, p.opPos(set)), order: fgoOrderClear, shadow: n})
}

// classifyLoads decides, for each nogc pointer loaded from a field,
// whether it must be counted.
func (p *fgoRCPass) classifyLoads() {
	done := map[*fgoDef]bool{}
	var classify func(d *fgoDef)
	classify = func(d *fgoDef) {
		if done[d] {
			return
		}
		if d.v.Op == ssaop.OpSlicePtr || d.v.Op == ssaop.OpSlicePtrUnchecked {
			if d.v.Args[0].Op == ssaop.OpLoad {
				done[d] = true
				p.classifyArray(d, classify)
			}
			return
		}
		if d.v.Op != ssaop.OpLoad {
			return
		}
		done[d] = true
		L := d.v
		pos := p.memPos(L.Block, L.MemoryArg())
		elided := true
		for _, u := range d.uses {
			if u.consuming || u.b != L.Block || u.pos != pos {
				elided = false
				break
			}
		}
		if elided {
			d.kind = fgoElided
			return
		}
		base, off := fgoAddrBase(L.Args[0])
		elem, isElem := p.elems[L]
		if isElem {
			base = elem.root
		}
		var bd *fgoDef
		if base != nil {
			bd = p.defs[base]
		}
		if bd != nil && (off >= 0 || isElem) {
			classify(bd)
			owner := bd
			if bd.kind == fgoDerived {
				owner = bd.owner
			}
			local := true
			for _, u := range d.uses {
				local = local && !u.consuming && u.b == L.Block
			}
			// Borrowing from an owned value keeps the owner alive over
			// the load's uses. Do it only for uses close by (not consumed,
			// same block); otherwise count the load, so the owner can die
			// early and give its memory to a following allocation.
			immutable := isElem && elem.immutable || !isElem && fgoImmutableField(base.Type.Elem(), off)
			if owner != nil && (owner.kind == fgoParam || owner.kind == fgoOwned && local) && immutable {
				d.kind = fgoDerived
				d.owner = owner
				return
			}
		}
		d.kind = fgoOwned
		d.slot = pos / 2
		d.pos = pos
		p.reqs = append(p.reqs, &fgoReq{b: L.Block, slot: d.slot, inc: true, v: L})
	}
	for _, d := range p.order {
		classify(d)
	}
	for _, d := range p.order {
		if d.kind == fgoDerived && d.owner.kind == fgoOwned {
			d.owner.extra = append(d.owner.extra, d.uses...)
		}
	}
}

// classifyArray classifies d, the array of a slice loaded from a field
// of a nogc object (kids := t.Kids; kids[m].Ch): a buffer that object
// owns. When no use takes it over or passes it to a call, and every use
// runs under the memory state the slice was loaded under, nothing has
// stored into the field or freed anything since: the holder's
// reference keeps the array alive, as for a load from an immutable
// field, so d is borrowed from the holder (fgoDerived), whose lifetime
// is extended over d's uses. Otherwise it is counted like any pointer
// read from memory the pass does not follow (external). Counting it
// cost a count and a release per element read in a binary search over
// a slice of structs holding references (#201).
func (p *fgoRCPass) classifyArray(d *fgoDef, classify func(*fgoDef)) {
	L := d.v.Args[0]
	if owner := p.arrayOwner(d, L, classify); owner != nil {
		d.kind = fgoDerived
		d.owner = owner
		return
	}
	p.external(d)
}

// arrayOwner returns the def d, the array of slice L, can be borrowed
// from, or nil (see classifyArray).
func (p *fgoRCPass) arrayOwner(d *fgoDef, L *ssa.Value, classify func(*fgoDef)) *fgoDef {
	base, off := fgoAddrBase(L.Args[0])
	if base == nil || off < 0 {
		return nil
	}
	bd := p.defs[base]
	if bd == nil {
		return nil
	}
	classify(bd)
	owner := bd
	if bd.kind == fgoDerived {
		owner = bd.owner
	}
	if owner == nil || owner.kind != fgoParam && owner.kind != fgoOwned {
		return nil
	}
	m := L.MemoryArg()
	for _, u := range d.uses {
		if u.consuming || u.call || u.noreturn || p.memAt(u.b, u.pos) != m {
			return nil
		}
	}
	return owner
}

// memAt is the memory state a non-memory use at position pos of b reads
// under, or nil for a position of a memory operation itself.
func (p *fgoRCPass) memAt(b *ssa.Block, pos int) *ssa.Value {
	ch := p.chain[b]
	switch {
	case pos >= fgoEnd:
		if len(ch) > 0 {
			return ch[len(ch)-1]
		}
		return p.entryMem(b)
	case pos%2 == 0:
		return nil
	case pos == 1:
		return p.entryMem(b)
	}
	i := (pos - 1) / 2
	if i > len(ch) {
		return nil
	}
	return ch[i-1]
}

// entryMem is the memory state at the start of b: its memory phi, or
// else the state at the end of its immediate dominator (without a phi,
// every path into b brings the same state).
func (p *fgoRCPass) entryMem(b *ssa.Block) *ssa.Value {
	for {
		for _, v := range b.Values {
			if v.Op == ssaop.OpPhi && v.Type.IsMemory() {
				return v
			}
		}
		if b == p.f.Entry {
			return p.initMem
		}
		b = p.f.Idom()[b.ID]
		if b == nil {
			return nil
		}
		if ch := p.chain[b]; len(ch) > 0 {
			return ch[len(ch)-1]
		}
	}
}

func fgoImmutableField(t *types.Type, off int64) bool {
	for _, fld := range t.Fields() {
		if fld.Offset == off && fld.Type.FgoIsRCPtr() {
			return types.FgoFieldImmutable(t, fld)
		}
	}
	if _, pt := fgoRCLeaf(t, off); pt != nil {
		return fgoNestedImmutable(t, off, pt)
	}
	return false
}

// planStores releases the value a nogc pointer field held before each
// store, unless the store initializes a freshly allocated object.
func (p *fgoRCPass) planStores() {
	// lowerStores has turned every store that replaces a reference into
	// an fgoRCStore call, which releases the old one.
}

func (p *fgoRCPass) freshStore(st *ssa.Value) bool {
	base, off := fgoAddrBase(st.Args[0])
	if base == nil || off < 0 || base.Op != ssaop.OpSelectN {
		return false
	}
	call := base.Args[0]
	if !fgoIsCall(call) || !p.isNew(call.Aux.(*ssa.AuxCall).Fn) {
		return false
	}
	alloc := p.callMem[call]
	for m := st.MemoryArg(); ; m = m.MemoryArg() {
		if m == alloc {
			return true
		}
		if m.Op == ssaop.OpCopy && m.Block == st.Block {
			continue // the stripped zeroing of this object
		}
		if m.Op != ssaop.OpStore || m.Block != st.Block {
			return false
		}
		b2, off2 := fgoAddrBase(m.Args[0])
		if b2 != base || off2 < 0 {
			return false
		}
		if off2 == off {
			return m.Args[1].Op == ssaop.OpConstNil // zero-initialized just before
		}
	}
}

func (p *fgoRCPass) planDefs() {
	for _, d := range p.order {
		switch d.kind {
		case fgoOwned:
			p.planOwned(d)
		case fgoParam, fgoDerived:
			for _, u := range d.uses {
				if u.consuming {
					p.reqs = append(p.reqs, &fgoReq{b: u.b, slot: p.slotBefore(u.b, u.pos), inc: true, v: d.v})
				}
			}
		}
	}
}

func (p *fgoRCPass) planOwned(d *fgoDef) {
	if d.v.Op == ssaop.OpSelectN && p.callMem[d.v.Args[0]] == nil {
		return
	}
	p.shadowSet(d)
	uses := append(slices.Clip(d.uses), d.extra...)
	byBlock := map[*ssa.Block][]int{}
	for i, u := range uses {
		if u.b == d.block && u.pos < d.pos {
			p.f.Fatalf("fgo rc: use of %v before its definition", d.v)
		}
		byBlock[u.b] = append(byBlock[u.b], i)
	}
	liveIn := map[*ssa.Block]bool{}
	liveOut := map[*ssa.Block]bool{}
	var work []*ssa.Block
	for b := range byBlock {
		if b != d.block && !liveIn[b] {
			liveIn[b] = true
			work = append(work, b)
		}
	}
	for len(work) > 0 {
		b := work[len(work)-1]
		work = work[:len(work)-1]
		for _, e := range b.Preds {
			liveOut[e.B] = true
			if e.B != d.block && !liveIn[e.B] {
				liveIn[e.B] = true
				work = append(work, e.B)
			}
		}
	}

	blocks := []*ssa.Block{d.block}
	for b := range liveIn {
		blocks = append(blocks, b)
	}
	slices.SortFunc(blocks, func(x, y *ssa.Block) int { return int(x.ID - y.ID) })
	for _, b := range blocks {
		us := byBlock[b]
		slices.SortStableFunc(us, func(x, y int) int { return uses[x].pos - uses[y].pos })
		if liveOut[b] {
			for _, i := range us {
				if uses[i].consuming && i < len(d.uses) {
					p.incBefore(d.v, uses[i])
				}
			}
			for _, e := range b.Succs {
				s := e.B
				if liveIn[s] || s.Kind == block.BlockExit {
					continue
				}
				if len(s.Preds) != 1 {
					p.f.Fatalf("fgo rc: release on critical edge %v -> %v", b, s)
				}
				p.release(d, s, 0)
			}
			continue
		}
		if len(us) == 0 {
			if b.Kind != block.BlockExit {
				p.release(d, b, d.slot)
			}
			continue
		}
		last := uses[us[len(us)-1]].pos
		moved := false
		noreturn := false
		for j := len(us) - 1; j >= 0 && uses[us[j]].pos == last; j-- {
			u := &uses[us[j]]
			noreturn = noreturn || u.noreturn
			if u.consuming && !moved && us[j] < len(d.uses) {
				u.moved = true
				moved = true
				p.shadowClearAt(d, *u)
			}
		}
		for _, i := range us {
			if uses[i].consuming && !uses[i].moved && i < len(d.uses) {
				p.incBefore(d.v, uses[i])
			}
		}
		if !moved && !noreturn && b.Kind != block.BlockExit {
			p.release(d, b, p.slotAfter(b, last))
		}
	}
}

// release releases owned value d at slot in b, forgetting it first.
func (p *fgoRCPass) release(d *fgoDef, b *ssa.Block, slot int) {
	clear := &fgoReq{b: b, slot: slot, order: fgoOrderClear, shadow: p.shadowOf(d)}
	p.reqs = append(p.reqs, clear, &fgoReq{b: b, slot: slot, order: fgoOrderRelease, v: d.v, clear: clear})
}

// planSink moves each release that found no allocation to reuse its
// memory into the successors of its block, when that is sinkable, and
// tries again from there. Perceus pushes drops into branches the same
// way, so that each branch's own allocation can take the memory.
func (p *fgoRCPass) planSink() {
	for {
		sunk := false
		for _, r := range slices.Clone(p.reqs) {
			if r.inc || r.clone || r.escape || r.shadow != nil || r.reuse != nil || !p.sinkable(r.b, r.slot) {
				continue
			}
			if r.sunkTo == nil {
				r.sunkTo = map[*ssa.Block]bool{}
			}
			if r.sunkTo[r.b] {
				continue // around a loop with no calls in it
			}
			r.sunkTo[r.b] = true
			sunk = true
			first := true
			for _, e := range r.b.Succs {
				if e.B.Kind == block.BlockExit {
					continue
				}
				q, c := r, r.clear
				if !first {
					q = &fgoReq{order: r.order, v: r.v, sunkTo: maps.Clone(r.sunkTo)}
					if c != nil {
						c = &fgoReq{order: c.order, shadow: c.shadow}
						p.reqs = append(p.reqs, c)
					}
					q.clear = c
					p.reqs = append(p.reqs, q)
				}
				first = false
				q.b, q.slot = e.B, 0
				if c != nil {
					c.b, c.slot = e.B, 0
				}
			}
		}
		if !sunk {
			return
		}
		p.planReuse()
		p.planReuseAcross()
	}
}

// sinkable reports whether a release at slot in b can move into each of
// b's successors instead: b branches, nothing after slot calls out, and
// each successor is entered only from b.
func (p *fgoRCPass) sinkable(b *ssa.Block, slot int) bool {
	if b.Kind != block.BlockIf {
		return false
	}
	for _, e := range b.Succs {
		if len(e.B.Preds) != 1 {
			return false
		}
	}
	for _, m := range p.chain[b][slot:] {
		if fgoIsCall(m) || m.Op == ssaop.OpSelectN && fgoIsCall(m.Args[0]) {
			return false
		}
	}
	return true
}

// sinkIncs moves the count of a load out of a branching block into its
// successors, when a successor releases the load right away: there the
// count and the release cancel out, and in the others the count moves
// next to the uses, where planKeep can fold it into a release of the
// object the load reads from. Without it, a load hoisted above a branch
// (t.Left read by a nil test, then passed on in one arm) is counted in
// both arms, and the arm that reuses t's memory counts its fields up
// and then down again instead of taking them.
//
// Nothing between the count and the end of the block calls out, so
// nothing can drop or look at the loaded object's count in between.
func (p *fgoRCPass) sinkIncs() {
	type at struct {
		b *ssa.Block
		v *ssa.Value
	}
	rels := map[at]*fgoReq{}
	for _, r := range p.reqs {
		if r.order == fgoOrderRelease && r.slot == 0 && r.shadow == nil && r.v != nil &&
			!r.inc && !r.clone && !r.escape && r.reuse == nil && r.keepOf == 0 {
			rels[at{r.b, r.v}] = r
		}
	}
	if len(rels) == 0 {
		return
	}
	dropped := map[*fgoReq]bool{}
	for _, r := range p.reqs {
		if !r.inc || r.fused || r.order != fgoOrderInc || r.v.Op != ssaop.OpLoad || r.v.Block != r.b ||
			!p.sinkable(r.b, r.slot) {
			continue
		}
		var cancel []*fgoReq
		for _, e := range r.b.Succs {
			if q := rels[at{e.B, r.v}]; q != nil && !dropped[q] {
				cancel = append(cancel, q)
			}
		}
		if len(cancel) == 0 {
			continue
		}
		for _, q := range cancel {
			dropped[q] = true
		}
		dropped[r] = true
		for _, e := range r.b.Succs {
			if e.B.Kind == block.BlockExit || rels[at{e.B, r.v}] != nil && slices.Contains(cancel, rels[at{e.B, r.v}]) {
				continue
			}
			p.reqs = append(p.reqs, &fgoReq{b: e.B, slot: 0, order: fgoOrderInc, inc: true, v: r.v})
		}
	}
	if len(dropped) > 0 {
		p.reqs = slices.DeleteFunc(p.reqs, func(r *fgoReq) bool { return dropped[r] })
	}
}

// planKeep folds the counting of loads of an object's nogc pointer
// fields into the releases of that object that follow them with nothing
// writing memory in between (in the same slot, or at the start of
// successors entered only from there): when a release frees the object,
// the loads take its references to those fields instead of counting
// them while it drops them. Every release the load reaches must do so.
func (p *fgoRCPass) planKeep() {
	type at struct {
		b    *ssa.Block
		slot int
		v    *ssa.Value
	}
	rels := map[at]*fgoReq{}
	for _, r := range p.reqs {
		if r.order == fgoOrderRelease && r.shadow == nil && !r.inc && !r.clone && !r.escape {
			rels[at{r.b, r.slot, fgoAlias(r.v)}] = r
		}
	}
	if len(rels) == 0 {
		return
	}
	// reach collects the releases of v that every path from slot in b
	// meets before anything writes memory or leaves the function.
	var reach func(b *ssa.Block, slot int, v *ssa.Value, depth int, out []*fgoReq) []*fgoReq
	reach = func(b *ssa.Block, slot int, v *ssa.Value, depth int, out []*fgoReq) []*fgoReq {
		if r := rels[at{b, slot, v}]; r != nil {
			return append(out, r)
		}
		if slot != p.endSlot(b) || depth == 0 || b.Kind != block.BlockIf && b.Kind != block.BlockPlain {
			return nil
		}
		for _, e := range b.Succs {
			if len(e.B.Preds) != 1 {
				return nil
			}
			if out = reach(e.B, 0, v, depth-1, out); out == nil {
				return nil
			}
		}
		return out
	}
	ptr := p.f.Config.PtrSize
	var fused []*fgoReq
	for _, r := range p.reqs {
		if !r.inc || r.order != fgoOrderInc || r.v.Op != ssaop.OpLoad {
			continue
		}
		base, off := fgoAddrBase(r.v.Args[0])
		if base == nil || off < 0 || off%ptr != 0 || off/ptr >= int64(ptr*8) || !fgoRCPtrFieldAt(base.Type.Elem(), off, r.v.Type) {
			continue
		}
		bit := int64(1) << (off / ptr)
		to := reach(r.b, r.slot, base, 4, nil)
		if to == nil || slices.ContainsFunc(to, func(rel *fgoReq) bool { return rel.keepOf&bit != 0 }) {
			continue
		}
		for _, rel := range to {
			rel.keepOf |= bit
		}
		r.fused = true
		fused = append(fused, to...)
	}
	if len(fused) == 0 {
		return
	}
	// A release that keeps fields goes before the slot's other releases,
	// which may drop the loads themselves: the release has to see the
	// fields still counted if it does not free the object.
	slices.SortStableFunc(p.reqs, func(x, y *fgoReq) int {
		return fgoBool(y.keepOf != 0) - fgoBool(x.keepOf != 0)
	})
}

// fgoRCOnlyPtrs returns the words of struct t holding nogc pointers
// when they are all the references its objects hold (no strings,
// slices or GC values), and 0 otherwise.
func fgoRCOnlyPtrs(t *types.Type) int64 {
	if !t.IsStruct() {
		return 0
	}
	ptr := int64(types.PtrSize)
	var m int64
	ok := true
	var walk func(t *types.Type, off int64)
	walk = func(t *types.Type, off int64) {
		switch {
		case !ok || !t.HasPointers():
		case t.FgoIsRCPtr() && off/ptr < ptr*8:
			m |= 1 << (off / ptr)
		case t.IsStruct():
			for _, fd := range t.Fields() {
				walk(fd.Type, off+fd.Offset)
			}
		case t.IsArray():
			for i := int64(0); i < t.NumElem(); i++ {
				walk(t.Elem(), off+i*t.Elem().Size())
			}
		default:
			ok = false
		}
	}
	walk(t, 0)
	if !ok {
		return 0
	}
	return m
}

// fullInits finds the allocations (fgoRCNew calls) followed directly
// by stores writing every field of the new object, with nothing reading
// it in between (other allocations and their stores may come between).
// Small fields left out (zero in a composite literal) get zero stores
// after the others, returned in zeros by the slot to insert them at.
func (p *fgoRCPass) fullInits() (inits map[*ssa.Value]bool, zeros map[*ssa.Block]map[int][]*ssa.Value) {
	inits = map[*ssa.Value]bool{}
	zeros = map[*ssa.Block]map[int][]*ssa.Value{}
	fresh := func(v *ssa.Value) bool {
		v = fgoAlias(v)
		return v.Op == ssaop.OpSelectN && fgoIsCall(v.Args[0]) && p.callRes[v.Args[0]] == v && v.Args[0].Aux.(*ssa.AuxCall).Fn == p.syms.new
	}
	for call, res := range p.callRes {
		if call.Aux.(*ssa.AuxCall).Fn != p.syms.new {
			continue
		}
		t := res.Type.Elem()
		mem := p.callMem[call]
		if !t.IsStruct() || mem == nil || t.Size() > 1<<13 {
			continue
		}
		covered := make([]bool, t.Size())
		seq := map[*ssa.Value]bool{mem: true}
		last := mem
		type span struct{ off, end int64 }
		var stores []span        // in order
		upTo := map[*ssa.Value]int{} // seq memory -> stores done by then
	scan:
		for _, m := range p.chain[call.Block][p.idx[mem]:] {
			switch h := fgoHolder(m); {
			case m.Op == ssaop.OpCopy:
			case m.Op == ssaop.OpSelectN && fgoIsCall(h) && (h.Aux.(*ssa.AuxCall).Fn == p.syms.new || h.Aux.(*ssa.AuxCall).Fn == p.syms.vet):
				seq[h] = true
			case m.Op == ssaop.OpStore:
				base, off := fgoAddrBase(m.Args[0])
				if base != nil && base != res && fresh(base) {
					break // another new object's field
				}
				if base != res || off < 0 {
					break scan
				}
				sz := m.Aux.(*types.Type).Size()
				if off+sz > t.Size() {
					break scan
				}
				for i := off; i < off+sz; i++ {
					covered[i] = true
				}
				stores = append(stores, span{off, off + sz})
			default:
				break scan
			}
			seq[m] = true
			last = m
			upTo[m] = len(stores)
		}
		var missing []*types.Field
		for _, fd := range t.Fields() {
			whole, none := true, true
			for i := fd.Offset; i < fd.Offset+fd.Type.Size(); i++ {
				whole = whole && covered[i]
				none = none && !covered[i]
			}
			switch {
			case whole:
			case none && (fgoZeroable(fd.Type) || fgoZeroWords(fd.Type)):
				missing = append(missing, fd)
			default:
				goto next
			}
		}
		// Nothing may read the object, or fault, before it is complete.
		for _, v := range call.Block.Values {
			if v.Op == ssaop.OpPhi {
				continue
			}
			m := v.MemoryArg()
			if m == nil || !seq[m] || seq[v] || m == last && len(missing) == 0 {
				continue
			}
			if v.Op == ssaop.OpNilCheck && fresh(v.Args[0]) || v.Op == ssaop.OpSelectN && fgoIsCall(m) {
				continue
			}
			if fgoIsCall(v) && v.Aux.(*ssa.AuxCall).Fn == p.syms.vet {
				continue // it reads the object once complete
			}
			if v.Op == ssaop.OpLoad {
				// A load from an object that already existed cannot see
				// the new ones (nor fault: nil checks come first), one
				// from another new object is that object's concern, and
				// one from this object must read fields already written.
				base, off := fgoAddrBase(v.Args[0])
				if base != nil && base != res {
					continue
				}
				if base == res && off >= 0 && slices.ContainsFunc(stores[:upTo[m]], func(sp span) bool {
					return sp.off <= off && off+v.Type.Size() <= sp.end
				}) {
					continue
				}
			}
			if m == last && (v.Op == ssaop.OpMakeResult || v.Op == ssaop.OpPhi) {
				continue // the block's end, which the zero stores go before
			}
			if m == last && p.idx[m] < len(p.chain[call.Block]) && fgoHolder(p.chain[call.Block][p.idx[m]]) == v {
				continue // the operation after them, which the zero stores go before
			}
			goto next
		}
		inits[call] = true
		if len(missing) > 0 {
			b := call.Block
			slot := p.idx[last]
			if zeros[b] == nil {
				zeros[b] = map[int][]*ssa.Value{}
			}
			pos := res.Pos.WithNotStmt()
			for _, fd := range missing {
				// A string or slice is zeroed a word at a time: nil
				// and zero lengths, which own no buffer.
				ft, offs := fd.Type, []int64{fd.Offset}
				if fgoZeroWords(ft) {
					ft, offs = p.f.Config.Types.Uintptr, nil
					for off := fd.Offset; off < fd.Offset+fd.Type.Size(); off += ft.Size() {
						offs = append(offs, off)
					}
				}
				for _, off := range offs {
					addr := b.NewValue1I(pos, ssaop.OpOffPtr, types.NewPtr(ft), off, res)
					z := b.NewValue3A(pos, ssaop.OpStore, types.TypeMem, ft, addr, p.zeroOf(ft), p.initMem)
					if p.f.FgoNoWB == nil {
						p.f.FgoNoWB = map[ssa.ID]bool{}
					}
					p.f.FgoNoWB[z.ID] = true // a new object: nothing sees it yet
					zeros[b][slot] = append(zeros[b][slot], z)
				}
			}
		}
	next:
	}
	return inits, zeros
}

// fgoZeroWords reports whether a zero of t is all zero words that fullInits
// can store one by one: a string or slice field, whose zero owns no buffer.
func fgoZeroWords(t *types.Type) bool {
	return t.IsString() || t.IsSlice()
}

// fgoZeroable reports whether a zero of t is one constant.
func fgoZeroable(t *types.Type) bool {
	return t.IsBoolean() || t.IsInteger() || t.IsFloat() || t.IsPtrShaped() && !t.IsComplex()
}

func (p *fgoRCPass) zeroOf(t *types.Type) *ssa.Value {
	f := p.f
	switch {
	case t.IsBoolean():
		return f.ConstBool(t, false)
	case t.IsFloat() && t.Size() == 4:
		return f.ConstFloat32(t, 0)
	case t.IsFloat():
		return f.ConstFloat64(t, 0)
	case t.IsInteger():
		switch t.Size() {
		case 1:
			return f.ConstInt8(t, 0)
		case 2:
			return f.ConstInt16(t, 0)
		case 4:
			return f.ConstInt32(t, 0)
		}
		return f.ConstInt64(t, 0)
	}
	return f.ConstNil(t)
}

func fgoBool(b bool) int {
	if b {
		return 1
	}
	return 0
}

// fgoRCPtrFieldAt reports whether struct t has a nogc pointer field of
// type ft at offset off, maybe nested in a struct field or array element.
func fgoRCPtrFieldAt(t *types.Type, off int64, ft *types.Type) bool {
	if !t.IsStruct() {
		return false
	}
	_, pt := fgoRCLeaf(t, off)
	return pt != nil && types.Identical(pt, ft)
}

func (p *fgoRCPass) shadowOf(d *fgoDef) *ir.Name {
	if p.shadow == nil {
		p.shadow = map[*fgoDef]*ir.Name{}
	}
	n := p.shadow[d]
	if n == nil {
		n = p.f.NewLocal(d.v.Pos, d.v.Type)
		p.shadow[d] = n
	}
	return n
}

// shadowSet records d in its shadow slot as soon as it is owned.
func (p *fgoRCPass) shadowSet(d *fgoDef) {
	order := fgoOrderOwn
	if d.v.Op != ssaop.OpSelectN && d.v.Op != ssaop.OpPhi && d.v.Op != ssaop.OpArg {
		order = fgoOrderSet // a load or conversion: owned from its increment on
	}
	p.reqs = append(p.reqs, &fgoReq{b: d.block, slot: d.slot, order: order, v: d.v, shadow: p.shadowOf(d)})
}

// shadowClearAt forgets d where use u hands it on: just after a store
// takes it (a faulting store leaves it ours), just before a call takes it
// (the callee owns it while it runs), or at the end of the block for a
// result or phi.
func (p *fgoRCPass) shadowClearAt(d *fgoDef, u fgoUse) {
	slot := p.slotAfter(u.b, u.pos)
	if u.call || u.pos >= fgoEnd {
		slot = p.slotBefore(u.b, u.pos)
	}
	p.reqs = append(p.reqs, &fgoReq{b: u.b, slot: slot, order: fgoOrderClear, shadow: p.shadowOf(d)})
}

// planTokens keeps each reuse token in a shadow slot from the release
// that produced it to just before the allocation that takes it, so the
// memory is freed if a panic unwinds the frame in between.
func (p *fgoRCPass) planTokens() {
	n := len(p.reqs)
	for _, r := range p.reqs[:n] {
		if r.reuse == nil {
			continue
		}
		t := p.f.NewLocal(r.v.Pos, p.f.Config.Types.BytePtr)
		p.tokens = append(p.tokens, t)
		p.reqs = append(p.reqs,
			&fgoReq{b: r.b, slot: r.slot, order: fgoOrderRelease, shadow: t, tokOf: r},
			&fgoReq{b: r.reuseB, slot: r.reuseS, order: fgoOrderClear, shadow: t})
	}
}

// planShadows zeroes every shadow slot on entry and keeps it alive to
// each return, so the stores into it stay and the runtime can read it.
func (p *fgoRCPass) planShadows() {
	all := slices.Concat(p.tokens, p.bufs)
	for _, n := range p.shadow {
		all = append(all, n)
	}
	for _, n := range all {
		p.reqs = append(p.reqs, &fgoReq{b: p.f.Entry, slot: 0, order: fgoOrderZero, shadow: n})
		for _, b := range p.f.Blocks {
			if b.Kind == block.BlockRet || b.Kind == block.BlockRetJmp {
				p.reqs = append(p.reqs, &fgoReq{b: b, slot: p.endSlot(b), order: fgoOrderKeep, shadow: n, keep: true})
			}
		}
	}
}

func (p *fgoRCPass) incBefore(v *ssa.Value, u fgoUse) {
	p.reqs = append(p.reqs, &fgoReq{b: u.b, slot: p.slotBefore(u.b, u.pos), inc: true, v: v})
}

// planReuse pairs a release with a following allocation of the same
// size class in the same block.
func (p *fgoRCPass) planReuse() {
	byBlock := map[*ssa.Block][]*fgoReq{}
	paired := map[*ssa.Value]bool{}
	for _, r := range p.reqs {
		if !r.inc && !r.clone && !r.escape && r.shadow == nil {
			byBlock[r.b] = append(byBlock[r.b], r)
			paired[r.reuse] = true
		}
	}
	for b, rels := range byBlock {
		slices.SortStableFunc(rels, func(x, y *fgoReq) int { return x.slot - y.slot })
		for j, m := range p.chain[b] {
			if m.Op != ssaop.OpSelectN || !fgoIsCall(m.Args[0]) {
				continue
			}
			call := m.Args[0]
			res := p.callRes[call]
			if paired[call] || call.Aux.(*ssa.AuxCall).Fn != p.syms.new || res == nil {
				continue
			}
			class := fgoSizeClass(res.Type.Elem())
			for k := len(rels) - 1; k >= 0; k-- {
				r := rels[k]
				if r.slot <= j && r.reuse == nil && fgoSizeClass(r.v.Type.Elem()) == class {
					r.reuse, r.reuseB, r.reuseS = call, b, j
					paired[call] = true
					break
				}
			}
		}
	}
}

func fgoSizeClass(t *types.Type) int64 { return (t.Size() + 15) / 16 }

// planReuseAcross pairs releases still unpaired with an allocation in a
// later block, when every path from the release reaches that allocation
// exactly once: the release's block dominates the allocation's, no path
// leaves the function or loops back without passing the allocation, and
// the allocation cannot run again without passing the release first.
func (p *fgoRCPass) planReuseAcross() {
	paired := map[*ssa.Value]bool{}
	var rels []*fgoReq
	for _, r := range p.reqs {
		switch {
		case r.inc, r.clone, r.escape, r.shadow != nil:
		case r.reuse != nil:
			paired[r.reuse] = true
		default:
			rels = append(rels, r)
		}
	}
	if len(rels) == 0 {
		return
	}
	sdom := p.f.Sdom()
	for _, b := range p.f.Blocks {
		for j, m := range p.chain[b] {
			if m.Op != ssaop.OpSelectN || !fgoIsCall(m.Args[0]) {
				continue
			}
			call := m.Args[0]
			res := p.callRes[call]
			if paired[call] || call.Aux.(*ssa.AuxCall).Fn != p.syms.new || res == nil {
				continue
			}
			class := fgoSizeClass(res.Type.Elem())
			for _, r := range rels {
				if r.reuse != nil || r.b == b || fgoSizeClass(r.v.Type.Elem()) != class ||
					!sdom.IsAncestorEq(r.b, b) || !fgoAlwaysReaches(r.b, b) || fgoReachesAvoiding(b, b, r.b) {
					continue
				}
				r.reuse, r.reuseB, r.reuseS = call, b, j
				paired[call] = true
				break
			}
		}
	}
}

// fgoAlwaysReaches reports whether every path leaving from reaches to
// before returning, exiting, or coming back to from.
func fgoAlwaysReaches(from, to *ssa.Block) bool {
	seen := map[*ssa.Block]bool{from: true}
	work := []*ssa.Block{from}
	for len(work) > 0 {
		b := work[len(work)-1]
		work = work[:len(work)-1]
		if len(b.Succs) == 0 {
			return false
		}
		for _, e := range b.Succs {
			s := e.B
			if s == to {
				continue
			}
			if s == from {
				return false
			}
			if !seen[s] {
				seen[s] = true
				work = append(work, s)
			}
		}
	}
	return true
}

// fgoReachesAvoiding reports whether some path from from's successors
// reaches to without passing through avoid.
func fgoReachesAvoiding(from, to, avoid *ssa.Block) bool {
	seen := map[*ssa.Block]bool{}
	work := []*ssa.Block{from}
	for len(work) > 0 {
		b := work[len(work)-1]
		work = work[:len(work)-1]
		for _, e := range b.Succs {
			s := e.B
			if s == to {
				return true
			}
			if s == avoid || seen[s] {
				continue
			}
			seen[s] = true
			work = append(work, s)
		}
	}
	return false
}

func (p *fgoRCPass) call(b *ssa.Block, pos src.XPos, fn *obj.LSym, args []*ssa.Value, results []*types.Type) (call, mem *ssa.Value, res []*ssa.Value) {
	return p.callAt(b, pos, fn, args, results, p.initMem)
}

// callAt is call with the memory state the call takes.
func (p *fgoRCPass) callAt(b *ssa.Block, pos src.XPos, fn *obj.LSym, args []*ssa.Value, results []*types.Type, mem0 *ssa.Value) (call, mem *ssa.Value, res []*ssa.Value) {
	f := p.f
	off := f.Config.Ctxt.Arch.FixedFrameSize
	argTypes := make([]*types.Type, len(args))
	for i, a := range args {
		t := a.Type
		argTypes[i] = t
		off = types.RoundUp(off, t.Alignment())
		off += t.Size()
	}
	off = types.RoundUp(off, int64(types.RegSize))
	aux := ssa.StaticAuxCall(fn, f.ABIDefault.ABIAnalyzeTypes(argTypes, results))
	call = b.NewValue0A(pos, ssaop.OpStaticLECall, aux.LateExpansionResultType(), aux)
	call.AddArgs(args...)
	call.AddArg(mem0)
	mem = b.NewValue1I(pos, ssaop.OpSelectN, types.TypeMem, int64(len(results)), call)
	for i, t := range results {
		off = types.RoundUp(off, t.Alignment())
		res = append(res, b.NewValue1I(pos, ssaop.OpSelectN, t, int64(i), call))
		off += t.Size()
	}
	call.AuxInt = types.RoundUp(off, int64(types.PtrSize))
	return
}

func (p *fgoRCPass) uintptrConst(c int64) *ssa.Value {
	t := p.f.Config.Types.Uintptr
	if p.f.Config.PtrSize == 4 {
		return p.f.ConstInt32(t, int32(c))
	}
	return p.f.ConstInt64(t, c)
}

// elemSize is the element size of slice v, as a call argument.
func (p *fgoRCPass) elemSize(v *ssa.Value) *ssa.Value {
	t := p.f.Config.Types.Uintptr
	if p.f.Config.PtrSize == 4 {
		return p.f.ConstInt32(t, int32(v.Type.Elem().Size()))
	}
	return p.f.ConstInt64(t, v.Type.Elem().Size())
}

func (p *fgoRCPass) materialize() {
	f := p.f
	bytePtr := f.Config.Types.BytePtr

	inits, zeros := p.fullInits()

	// Create the inserted calls, slot by slot, incs before releases.
	ins := map[*ssa.Block]map[int][]*ssa.Value{}
	slices.SortStableFunc(p.reqs, func(x, y *fgoReq) int { return x.order - y.order })
	reuse := map[*ssa.Value]*fgoReq{}
	isSet := map[*ssa.Value]bool{}      // shadow stores recording a newly owned value
	clones := map[*ssa.Value]*ssa.Value{}   // string load -> its copy
	cloneMem := map[*ssa.Value]*ssa.Value{} // a copy -> the memory after making it
	cloneCalls := map[*ssa.Value]bool{}
	shadowStores := map[*ssa.Value]bool{} // shadow slot stores and keep-alives
	for _, r := range p.reqs {
		pos := r.b.Pos.WithNotStmt()
		var mem *ssa.Value
		switch {
		case r.shadow != nil:
			if r.order == fgoOrderZero {
				// Mark the slot as fully written here, so liveness
				// does not see it live at entry on targets (wasm)
				// whose stores only take its address.
				if ins[r.b] == nil {
					ins[r.b] = map[int][]*ssa.Value{}
				}
				def := r.b.NewValue1A(pos, ssaop.OpVarDef, types.TypeMem, r.shadow, p.initMem)
				ins[r.b][r.slot] = append(ins[r.b][r.slot], def)
			}
			mem = p.shadowOp(r)
			shadowStores[mem] = true
		case r.escape:
			_, mem, _ = p.call(r.b, pos, p.syms.escape, []*ssa.Value{r.v}, nil)
		case r.fused:
			continue
		case r.inc:
			_, mem, _ = p.call(r.b, pos, p.syms.inc, []*ssa.Value{r.v}, nil)
		case r.clone && r.dup != nil:
			var res []*ssa.Value
			aux := *r.dup.Aux.(*ssa.AuxCall)
			if r.v.Type.IsSlice() {
				_, mem, res = p.call(r.b, pos, p.syms.sliceDup, []*ssa.Value{r.v, p.elemSize(r.v)}, []*types.Type{r.v.Type})
				aux.Fn = p.syms.slicePut
				r.tok = r.b.NewValue1(pos, ssaop.OpSlicePtr, bytePtr, res[0])
			} else {
				_, mem, res = p.call(r.b, pos, p.syms.strDup, []*ssa.Value{r.v}, []*types.Type{r.v.Type})
				aux.Fn = p.syms.strPut
				r.tok = r.b.NewValue1(pos, ssaop.OpStringPtr, bytePtr, res[0])
			}
			r.dup.SetArg(1, res[0])
			r.dup.Aux = &aux
		case r.clone:
			var call *ssa.Value
			var res []*ssa.Value
			if types.FgoPtrSliceType(r.v.Type) {
				call, mem, res = p.call(r.b, pos, p.syms.ptrsClone, []*ssa.Value{r.v}, []*types.Type{r.v.Type})
			} else if r.v.Type.IsSlice() {
				call, mem, res = p.call(r.b, pos, p.syms.sliceClone, []*ssa.Value{r.v, p.elemSize(r.v)}, []*types.Type{r.v.Type})
			} else {
				call, mem, res = p.call(r.b, pos, p.syms.strClone, []*ssa.Value{r.v}, []*types.Type{r.v.Type})
			}
			clones[r.v] = res[0]
			cloneMem[res[0]] = mem
			cloneCalls[call] = true
		case r.reuse != nil && r.keepOf != 0:
			fn := p.syms.dropReuseKeep
			if r.keepOf == fgoRCOnlyPtrs(r.v.Type.Elem()) {
				fn = p.syms.dropReuseAll
			}
			var res []*ssa.Value
			_, mem, res = p.call(r.b, pos, fn, []*ssa.Value{r.v, p.uintptrConst(r.keepOf)}, []*types.Type{bytePtr})
			r.tok = res[0]
			reuse[r.reuse] = r
		case r.reuse != nil:
			var res []*ssa.Value
			_, mem, res = p.call(r.b, pos, p.syms.dropReuse, []*ssa.Value{r.v}, []*types.Type{bytePtr})
			r.tok = res[0]
			reuse[r.reuse] = r
		case r.keepOf != 0:
			fn := p.syms.decKeep
			if r.keepOf == fgoRCOnlyPtrs(r.v.Type.Elem()) {
				fn = p.syms.decAll
			}
			_, mem, _ = p.call(r.b, pos, fn, []*ssa.Value{r.v, p.uintptrConst(r.keepOf)}, nil)
		default:
			_, mem, _ = p.call(r.b, pos, p.syms.dec, []*ssa.Value{r.v}, nil)
		}
		if r.order == fgoOrderOwn {
			isSet[mem] = true
		}
		if ins[r.b] == nil {
			ins[r.b] = map[int][]*ssa.Value{}
		}
		ins[r.b][r.slot] = append(ins[r.b][r.slot], mem)
	}
	for b, slots := range zeros {
		if ins[b] == nil {
			ins[b] = map[int][]*ssa.Value{}
		}
		for slot, vs := range slots {
			ins[b][slot] = append(vs, ins[b][slot]...)
		}
	}

	if len(clones) > 0 {
		for _, b := range f.Blocks {
			for _, v := range b.Values {
				if cloneCalls[v] {
					continue
				}
				for i, a := range v.Args {
					if c := clones[a]; c != nil {
						v.SetArg(i, c)
					}
				}
			}
		}
	}

	// Allocations whose fields are all written right away need not
	// clear their memory.
	for call := range inits {
		if reuse[call] == nil {
			aux := *call.Aux.(*ssa.AuxCall)
			aux.Fn = p.syms.newInit
			call.Aux = &aux
		}
	}

	// Turn paired allocations into reusing ones.
	for call, r := range reuse {
		typ := call.Args[0]
		res := p.callRes[call]
		newAt := p.syms.newAt
		if inits[call] {
			newAt = p.syms.newAtInit
		}
		aux := ssa.StaticAuxCall(newAt, f.ABIDefault.ABIAnalyzeTypes([]*types.Type{bytePtr, typ.Type}, []*types.Type{res.Type}))
		mem := call.MemoryArg()
		call.ResetArgs()
		call.Aux = aux
		call.Type = aux.LateExpansionResultType()
		call.AddArgs(r.tok, typ, mem)
		off := types.RoundUp(f.Config.Ctxt.Arch.FixedFrameSize+2*int64(types.PtrSize), int64(types.RegSize))
		call.AuxInt = types.RoundUp(off+int64(types.PtrSize), int64(types.PtrSize))
	}

	// Rebuild memory: thread every block's chain, including the new
	// calls, from its start memory, adding phis where paths now carry
	// different memory.
	start := map[*ssa.Block]*ssa.Value{}
	end := map[*ssa.Block]*ssa.Value{}
	phis := map[*ssa.Block]*ssa.Value{}
	for _, b := range f.Blocks {
		for _, v := range b.Values {
			if v.Op == ssaop.OpPhi && v.Type.IsMemory() {
				phis[b] = v
			}
		}
	}
	po := f.Postorder()
	for i := len(po) - 1; i >= 0; i-- {
		b := po[i]
		var s *ssa.Value
		switch {
		case phis[b] != nil:
			s = phis[b]
		case b == f.Entry:
			s = p.initMem
		case len(b.Preds) == 1:
			s = end[b.Preds[0].B]
			if s == nil {
				f.Fatalf("fgo rc: predecessor of %v not yet threaded", b)
			}
		default:
			s = b.NewValue0(b.Pos, ssaop.OpPhi, types.TypeMem)
			phis[b] = s
		}
		start[b] = s

		orig := p.chain[b]
		var ch []*ssa.Value
		ch = append(ch, ins[b][0]...)
		for k, m := range orig {
			ch = append(ch, m)
			ch = append(ch, ins[b][k+1]...)
		}
		holders := map[*ssa.Value]bool{}
		prev := s
		for _, m := range ch {
			h := fgoHolder(m)
			holders[h] = true
			h.SetArg(len(h.Args)-1, prev)
			if shadowStores[m] && m.Op == ssaop.OpStore {
				// The slot's address follows the memory the store
				// follows, so it is not taken before the slot's
				// VarDef (a use of the slot, to liveness).
				m.Args[0].SetArg(len(m.Args[0].Args)-1, prev)
				holders[m.Args[0]] = true
			}
			prev = m
		}
		end[b] = prev

		// Values reading the memory a slot follows read it after the
		// slot's shadow stores, so a fault there (say, a load through
		// a nil pointer) already finds the values just owned recorded.
		lastSet := func(list []*ssa.Value) *ssa.Value {
			var m *ssa.Value
			for _, x := range list {
				if isSet[x] {
					m = x
				}
			}
			return m
		}
		startRead := s
		if m := lastSet(ins[b][0]); m != nil {
			startRead = m
		}
		readMem := map[*ssa.Value]*ssa.Value{}
		for k, m := range orig {
			if x := lastSet(ins[b][k+1]); x != nil {
				readMem[m] = x
			}
		}

		for _, v := range b.Values {
			if v.Op == ssaop.OpPhi || v.Op == ssaop.OpInitMem || holders[v] {
				continue
			}
			ma := fgoMemIn(v)
			if ma == nil {
				continue
			}
			switch {
			case v.Op == ssaop.OpMakeResult || fgoIsCall(v) && p.callMem[v] == nil:
				v.SetArg(len(v.Args)-1, end[b])
			case ma.Block == b && p.idx[ma] > 0:
				if r := readMem[ma]; r != nil && fgoCanFault(v) {
					v.SetArg(len(v.Args)-1, r)
				}
			case fgoCanFault(v):
				v.SetArg(len(v.Args)-1, startRead)
			default:
				v.SetArg(len(v.Args)-1, s)
			}
		}
		// A value using a copy, directly or through pure ops such as
		// SlicePtr, reads memory no older than the copy's: a Convert of
		// the copied pointer that kept the memory the original read would
		// have to be scheduled both before the copy and after it.
		if len(cloneMem) > 0 {
			ord := map[*ssa.Value]int{s: -1}
			for i, m := range ch {
				ord[m] = i
			}
			after := map[*ssa.Value]*ssa.Value{} // value -> the latest copy's memory it depends on
			var dep func(v *ssa.Value) *ssa.Value
			dep = func(v *ssa.Value) *ssa.Value {
				if m, ok := after[v]; ok {
					return m
				}
				after[v] = nil
				var m *ssa.Value
				if cm := cloneMem[v]; cm != nil && cm.Block == b {
					m = cm
				} else if v.Block == b && v.Op != ssaop.OpPhi && v.Type != types.TypeMem && !v.Type.IsTuple() {
					for _, a := range v.Args {
						if x := dep(a); x != nil && (m == nil || ord[x] > ord[m]) {
							m = x
						}
					}
				}
				after[v] = m
				return m
			}
			for _, v := range b.Values {
				ma := fgoMemIn(v)
				if ma == nil || holders[v] || v.Op == ssaop.OpPhi {
					continue
				}
				i, ok := ord[ma]
				if !ok {
					continue
				}
				var m *ssa.Value
				for _, a := range v.Args[:len(v.Args)-1] {
					if x := dep(a); x != nil && (m == nil || ord[x] > ord[m]) {
						m = x
					}
				}
				if m != nil && i < ord[m] {
					v.SetArg(len(v.Args)-1, m)
				}
			}
		}
		for ci, c := range b.ControlValues() {
			if c.Type == types.TypeMem {
				b.ReplaceControl(ci, end[b])
			}
		}
	}
	for b, phi := range phis {
		if len(phi.Args) == 0 {
			for _, e := range b.Preds {
				phi.AddArg(end[e.B])
			}
			continue
		}
		for i, e := range b.Preds {
			phi.SetArg(i, end[e.B])
		}
	}
}

// fgoCanFault reports whether v, which reads memory, can fault.
func fgoCanFault(v *ssa.Value) bool { return v.Op == ssaop.OpLoad || v.Op == ssaop.OpNilCheck }

func fgoDump(b *ssa.Block) string {
	s := ""
	for _, v := range b.Values {
		s += v.LongString() + "\n"
	}
	return s
}

func fgoIsZeroConst(v *ssa.Value) bool {
	switch v.Op {
	case ssaop.OpConstNil:
		return true
	case ssaop.OpConst8, ssaop.OpConst16, ssaop.OpConst32, ssaop.OpConst64:
		return v.AuxInt == 0
	}
	return false
}


// ownedResults reports whether call returns references it owns: calls to
// nogc copies of functions, and to the runtime's allocators.
func (p *fgoRCPass) ownedResults(call *ssa.Value) bool {
	if call.Op != ssaop.OpStaticLECall && call.Op != ssaop.OpTailLECall {
		return false
	}
	fn := call.Aux.(*ssa.AuxCall).Fn
	if p.withBegins[call] != nil {
		return true
	}
	return fgoNogcCallee(fn) || p.isNew(fn) || fn == p.syms.newAt || fn == p.syms.take || fn == p.syms.newInit || fn == p.syms.newAtInit
}

// fgoNogcCallee reports whether fn is the nogc copy of a function.
func fgoNogcCallee(fn *obj.LSym) bool {
	return fn != nil && strings.Contains(fn.Name, "._fgonogc_")
}

// fgoRuntimeCallee reports whether fn is one of the runtime's nogc
// helpers, which do not keep the pointers they get.
func fgoRuntimeCallee(fn *obj.LSym) bool {
	return fn != nil && strings.HasPrefix(fn.Name, "runtime.fgo")
}

// handsOff reports whether nogc code must hand the object behind the
// i'th argument of call (the argument itself if direct, else an address
// inside the object) to the GC before the call: the callee is not nogc
// code, and it may keep the pointer, call through it, or change pointers
// in the memory it points to. The callee's escape analysis tags tell,
// where it is known.
func (p *fgoRCPass) handsOff(call *ssa.Value, i int, direct bool) bool {
	var fn *obj.LSym
	if call.Op == ssaop.OpStaticLECall || call.Op == ssaop.OpTailLECall {
		fn = call.Aux.(*ssa.AuxCall).Fn
	}
	if fgoNogcCallee(fn) || fgoRuntimeCallee(fn) {
		return false
	}
	if fn == nil {
		return true
	}
	k, ok := ssa.FgoCalleeKeeps.Load(fn.Name)
	if !ok {
		return true
	}
	keeps := k.([]ssa.FgoKeep)
	if i >= len(keeps) {
		return true
	}
	kp := keeps[i]
	if kp.Heap || kp.Callee || kp.Result {
		// (A result may point into the object: nogc code only holds
		// pointers into objects handed off to the GC.)
		return true
	}
	if kp.Mutator {
		// Changing scalars is fine; changing pointers is not.
		t := call.Args[i].Type
		return !t.IsPtr() || t.Elem().HasPointers()
	}
	return false
}

// fgoArgRC reports whether call's i'th parameter is a nogc pointer.
func fgoArgRC(call *ssa.Value, i int) bool {
	aux, ok := call.Aux.(*ssa.AuxCall)
	if !ok || int64(i) >= aux.NArgs() {
		return true // closure pointer and the like
	}
	return aux.TypeOfArg(int64(i)).FgoIsRCPtr()
}

// fgoArgOwnedAt reports whether call takes ownership of its i'th argument.
func fgoArgOwnedAt(call *ssa.Value, i int) bool {
	if call.Op != ssaop.OpStaticLECall && call.Op != ssaop.OpTailLECall {
		return false
	}
	switch call.Aux.(*ssa.AuxCall).Fn.Name {
	case "runtime.fgoRCStore", "runtime.fgoRCStoreGC", "runtime.fgoRCStoreTag", "runtime.fgoRCStoreTagGC":
		return i == 2
	}
	o, ok := ssa.FgoOwnedCallees.Load(call.Aux.(*ssa.AuxCall).Fn.Name)
	if !ok {
		return false
	}
	owned := o.([]bool)
	return i < len(owned) && owned[i]
}

// fgoArgOwned reports whether parameter v of the function being compiled
// is owned.
func fgoArgOwned(v *ssa.Value) bool {
	name, ok := v.Aux.(*ir.Name)
	if !ok || name.Curfn == nil {
		return false
	}
	for _, f := range name.Curfn.Type().RecvParams() {
		if f.Nname == name {
			return types.FgoParamOwned(f)
		}
	}
	return false
}

// shadowOp builds the memory operation for shadow slot request r.
func (p *fgoRCPass) shadowOp(r *fgoReq) *ssa.Value {
	b, n := r.b, r.shadow
	pos := b.Pos.WithNotStmt()
	if r.keep {
		return b.NewValue1A(pos, ssaop.OpVarLive, types.TypeMem, n, p.initMem)
	}
	if p.sp == nil {
		for _, v := range p.f.Entry.Values {
			if v.Op == ssaop.OpSP {
				p.sp = v
			}
		}
		if p.sp == nil {
			p.sp = p.f.Entry.NewValue0(src.NoXPos, ssaop.OpSP, p.f.Config.Types.Uintptr)
		}
	}
	addr := b.NewValue2A(pos, ssaop.OpLocalAddr, types.NewPtr(n.Type()), n, p.sp, p.initMem)
	v := r.v
	if r.tokOf != nil {
		v = r.tokOf.tok
	}
	if v == nil {
		v = b.NewValue0(pos, ssaop.OpConstNil, n.Type())
	}
	return b.NewValue3A(pos, ssaop.OpStore, types.TypeMem, n.Type(), addr, v, p.initMem)
}

