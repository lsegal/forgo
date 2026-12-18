// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package escape

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// fgoHeapAllocReason keeps the structs that nogc code allocates with nogc
// pointer, string or slice fields off the stack: they come from the
// reference counted allocator, which frees them when the last reference
// dies, and count the references and own the buffers they hold. (A stack
// object would have to hand every pointer stored into it to the GC, and
// keep copies of its strings on the GC heap.)
func fgoHeapAllocReason(fn *ir.Func, n ir.Node) string {
	if n == nil {
		return ""
	}
	// A value holding a field tagged `fgo:"nogc"` must be where the GC
	// can release the field's reference when it frees the value (see
	// runtime/forgo_rc_tag.go), unless nogc code allocates it.
	switch n.Op() {
	case ir.ONAME:
		if n.(*ir.Name).Class == ir.PAUTO && n.Type().FgoPinned() {
			return "fgo:\"nogc\" field"
		}
	case ir.ONEW, ir.OPTRLIT:
		if !fn.FgoNogc() && n.Type().Elem().FgoPinned() {
			return "fgo:\"nogc\" field"
		}
	case ir.OMAKESLICE, ir.OMAKESLICECOPY, ir.OSLICELIT:
		if n.Type().Elem().FgoPinned() {
			return "fgo:\"nogc\" field"
		}
	}
	if fn.FgoNogc() && (n.Op() == ir.ONEW || n.Op() == ir.OPTRLIT) {
		if t := n.Type().Elem(); t.FgoIsRC() && types.FgoHasRCFields(t) {
			return "nogc object"
		}
	}
	return ""
}

// fgoParamTag decides whether nogc pointer parameter f of fn is owned:
// the caller hands over a reference, and fn releases it (or passes it
// on). It returns types.FgoOwnedTag for owned parameters and "" otherwise
// (borrowed: the caller keeps the reference for the duration of the call).
//
// The tag replaces the escape analysis tag, which carries nothing useful
// for a nogc pointer (its object is never on the stack or GC heap), and
// travels to importing packages the same way: it is the summary callers
// in other packages count by.
//
// A parameter is owned if fn consumes it anyway (returns or stores it, or
// passes it to an owned parameter of a function compiled before fn; an
// inlined call consumes it only if its inlined body does), or if
// fn allocates a nogc object of the same size, so the parameter's
// memory can be reused when fn holds the last reference, unless borrow
// inference proves fn never keeps it and finds that the reuse would
// rarely happen (see fgoBorrowable). Only nogc
// copies of functions are considered: only nogc code calls them, always
// directly.
//
// Either tag is safe: a borrowed parameter that fn keeps after all is
// counted by fn where it keeps it, and an owned one by its callers. The
// tag only moves the counting.
func fgoParamTag(fn *ir.Func, f *types.Field) string {
	if !fn.FgoNogcABI() || !f.Type.FgoIsRCPtr() || len(fn.Body) == 0 || fn.IsClosure() || fn.Wrapper() {
		return ""
	}
	p, ok := f.Nname.(*ir.Name)
	if !ok || p == nil {
		return ""
	}
	class := fgoSizeClass(f.Type.Elem())
	consumed, reuse := false, false
	// copies holds the inlined copies of p: the parameters of calls
	// inlined into fn that p (or another copy) is passed to, such as the
	// receiver of an inlined t.child(c). Passing p to an inlined call
	// only copies it into such a parameter, which consumes nothing by
	// itself; the inlined body consumes p only if it consumes the copy,
	// which counts as consuming p below.
	copies := map[ir.Node]bool{}
	is := func(n ir.Node) bool {
		for n != nil && n.Op() == ir.OCONVNOP {
			n = n.(*ir.ConvExpr).X
		}
		return n == p || n != nil && copies[n]
	}
	// copied reports whether assigning r to l only makes l an inlined
	// copy of p, or discards it.
	copied := func(l, r ir.Node) bool {
		return is(r) && (copies[l] || ir.IsBlank(l))
	}
	var visit func(n ir.Node) bool
	visit = func(n ir.Node) bool {
		switch n.Op() {
		case ir.ORETURN:
			for _, r := range n.(*ir.ReturnStmt).Results {
				consumed = consumed || is(r)
			}
		case ir.OINLCALL:
			for _, x := range n.Init() {
				fgoInlinedCopies(x, is, copies)
			}
		case ir.OAS:
			as := n.(*ir.AssignStmt)
			consumed = consumed || is(as.Y) && !copied(as.X, as.Y)
		case ir.OAS2:
			as := n.(*ir.AssignListStmt)
			for i, r := range as.Rhs {
				consumed = consumed || is(r) && !(len(as.Lhs) == len(as.Rhs) && copied(as.Lhs[i], r))
			}
		case ir.OSTRUCTKEY:
			consumed = consumed || is(n.(*ir.StructKeyExpr).Value)
		case ir.ONEW, ir.OPTRLIT:
			if t := n.Type().Elem(); t.FgoIsRC() && fgoSizeClass(t) == class {
				reuse = true
			}
		case ir.OCALLFUNC:
			call := n.(*ir.CallExpr)
			if callee := ir.StaticCalleeName(call.Fun); callee != nil {
				params := callee.Type().RecvParams()
				for i, a := range call.Args {
					consumed = consumed || i < len(params) && types.FgoParamOwned(params[i]) && is(a)
				}
			}
		case ir.OCLOSURE:
			return false
		}
		return consumed || ir.DoChildren(n, visit)
	}
	for _, n := range fn.Body {
		if visit(n) {
			break
		}
	}
	tag, why := "", "borrowed"
	switch {
	case consumed:
		tag, why = types.FgoOwnedTag, "owned: consumed"
	case reuse && base.Debug.FgoNoBorrow != 0:
		tag, why = types.FgoOwnedTag, "owned: memory reusable (borrow inference disabled)"
	case reuse:
		if reason := fgoBorrowable(fn, p, f); reason != "" {
			tag, why = types.FgoOwnedTag, "owned: memory reusable, not proven borrowable: "+reason
		} else {
			why = "borrowed: inferred"
		}
	}
	if base.Debug.FgoBorrow != 0 {
		base.WarnfAt(p.Pos(), "nogc: parameter %v %s", p, why)
	}
	return tag
}

// fgoInlinedCopies records in copies the parameters of an inlined call
// that x, a statement of the call's init, initializes from p (is reports
// whether a node is p or one of its copies). Only the inliner's
// declaration of its parameter temporaries counts: its results, which
// are inlined formals too, are assigned in the inlined body, where
// assigning p to one returns it.
func fgoInlinedCopies(x ir.Node, is func(ir.Node) bool, copies map[ir.Node]bool) {
	var lhs, rhs []ir.Node
	switch x.Op() {
	case ir.OAS2:
		as := x.(*ir.AssignListStmt)
		if !as.Def || len(as.Lhs) != len(as.Rhs) {
			return
		}
		lhs, rhs = as.Lhs, as.Rhs
	case ir.OAS:
		as := x.(*ir.AssignStmt)
		if !as.Def {
			return
		}
		lhs, rhs = []ir.Node{as.X}, []ir.Node{as.Y}
	default:
		return
	}
	for i, l := range lhs {
		if l, ok := l.(*ir.Name); ok && l.InlFormal() && is(rhs[i]) {
			copies[l] = true
		}
	}
}

// fgoBorrowable is borrow inference for parameter p of fn, which fn
// would otherwise own so that it could reuse p's memory. It returns ""
// if p can be borrowed instead, and otherwise why not.
//
// Borrowing p is a conclusion that needs proof, in two parts:
//
//  1. fn never keeps p: every use of p in fn's body only reads through
//     it (selects a field, without taking its address), compares it, or
//     passes it on to the same parameter of a recursive call of fn. Any
//     other use is a possible sink: storing, returning or assigning p,
//     capturing it in a closure (deferred or not), sending it on a
//     channel, starting a goroutine with it, converting it (to an
//     interface, to unsafe.Pointer, for reflection), calling through a
//     function value or interface, or passing it to any other function,
//     whose summary may change once mutually recursive functions are
//     tagged or which is not nogc code at all (assembly, cgo, the
//     standard library's GC copies).
//
//  2. Owning p would not pay: reuse needs fn to hold the last reference
//     to p, and a caller can only hand fn the last reference if it does
//     not use the value again. fn must call itself, passing a field of
//     p as p, with the same field read again in the same statement in at
//     least one such call: that caller keeps its own reference across
//     the call, so the recursion cannot hand references down to the
//     objects below it, and reuse is left to the rare call that gets the
//     last reference. Counting p once around the whole recursion, where
//     the outermost caller holds it, instead of at every level is what
//     borrowing p does. (Part 2 is about cost, not safety: borrowing is
//     always safe in this counting scheme, see fgoParamTag. Without it,
//     inference would cost persistent updates such as a tree insert,
//     which hand each node's fields down to rebuild it, their reuse.)
//
// The decision is per function and travels in the parameter's tag, as
// part of the export data, so callers in other packages count the same
// way.
func fgoBorrowable(fn *ir.Func, p *ir.Name, f *types.Field) string {
	idx := -1
	for i, q := range fn.Type().RecvParams() {
		if q == f {
			idx = i
		}
	}
	if idx < 0 {
		return "not a declared parameter"
	}
	self := fn.Nname
	isSelf := func(call *ir.CallExpr) bool {
		callee := ir.StaticCalleeName(call.Fun)
		return callee != nil && callee == self
	}
	// Part 1: every use of p only reads through it.
	why := ""
	var uses func(n ir.Node) bool
	uses = func(n ir.Node) bool {
		if why != "" {
			return true
		}
		switch n.Op() {
		case ir.ONAME:
			if n == p {
				why = "assigned or used as a value"
				return true
			}
			return false
		case ir.ODOTPTR:
			if n.(*ir.SelectorExpr).X == p {
				return false // reads a field
			}
		case ir.OADDR, ir.OSLICE, ir.OSLICEARR, ir.OSLICE3, ir.OSLICE3ARR:
			if fgoRootedAt(n, p) {
				why = "the address of its memory is taken"
				return true
			}
		case ir.OEQ, ir.ONE:
			x := n.(*ir.BinaryExpr)
			if x.X == p && x.Y.Op() == ir.ONIL || x.Y == p && x.X.Op() == ir.ONIL {
				return false
			}
		case ir.ODEREF:
			if n.(*ir.StarExpr).X == p {
				why = "copied by value"
				return true
			}
		case ir.OCONV, ir.OCONVNOP, ir.OCONVIFACE:
			if n.(*ir.ConvExpr).X == p {
				why = "converted to " + n.Type().String()
				return true
			}
		case ir.OCLOSURE:
			for _, cv := range n.(*ir.ClosureExpr).Func.ClosureVars {
				if cv.Canonical() == p {
					why = "captured by a closure"
					return true
				}
			}
			return false // the closure's body uses its own variables
		case ir.OSEND:
			if n.(*ir.SendStmt).Value == p {
				why = "sent on a channel"
				return true
			}
		case ir.OGO, ir.ODEFER:
			if ir.Any(n, func(m ir.Node) bool { return m == p }) {
				why = "used by a go or defer statement"
				return true
			}
		case ir.OCALLINTER:
			call := n.(*ir.CallExpr)
			for _, a := range call.Args {
				if a == p {
					why = "passed through an interface method call"
					return true
				}
			}
		case ir.OCALLFUNC:
			call := n.(*ir.CallExpr)
			for i, a := range call.Args {
				if a != p {
					continue
				}
				switch callee := ir.StaticCalleeName(call.Fun); {
				case callee == nil:
					why = "passed to a function value"
				case callee == self && i == idx:
					continue // to itself: no sink on this edge
				case callee == self:
					why = "passed to another parameter of " + self.Sym().Name
				default:
					why = "passed to " + callee.Sym().Name + ", which may keep it"
				}
				return true
			}
		}
		return ir.DoChildren(n, uses)
	}
	for _, n := range fn.Body {
		if uses(n) {
			return why
		}
	}

	// Part 2: some recursive call passing a field of p as p keeps the
	// field alive across the call. A statement here is the outermost
	// simple statement around the call, which inlined calls do not
	// split.
	calls, keeps := 0, 0
	var walk func(n ir.Node, stmt ir.Node)
	walk = func(n ir.Node, stmt ir.Node) {
		if stmt == nil && fgoSimpleStmt(n) {
			stmt = n
		}
		if n.Op() == ir.OCLOSURE {
			return
		}
		var arg ir.Node
		switch n.Op() {
		case ir.OCALLFUNC:
			if call := n.(*ir.CallExpr); isSelf(call) && idx < len(call.Args) {
				arg = call.Args[idx]
			}
		case ir.OINLCALL:
			// fn inlined into itself, one level deep: the argument is
			// assigned to the inlined copy of p.
			arg = fgoInlinedArg(n.(*ir.InlinedCallExpr), self, idx)
		}
		if fld := fgoFieldOfOrNil(arg, p); fld != nil {
			calls++
			if stmt != nil && ir.Any(stmt, func(m ir.Node) bool { return m != arg && fgoFieldOfOrNil(m, p) == fld }) {
				keeps++
			}
		}
		ir.DoChildren(n, func(m ir.Node) bool { walk(m, stmt); return false })
	}
	for _, n := range fn.Body {
		walk(n, nil)
	}
	switch {
	case calls == 0:
		return "no recursive call passes it a field of " + p.Sym().Name
	case keeps == 0:
		return "its recursive calls may get the last references to the fields of " + p.Sym().Name
	}
	return ""
}

// fgoFieldOfOrNil returns the field of p that n selects, if n is p.f,
// and nil otherwise (also for a nil n).
func fgoFieldOfOrNil(n ir.Node, p *ir.Name) *types.Field {
	if n == nil || n.Op() != ir.ODOTPTR {
		return nil
	}
	sel := n.(*ir.SelectorExpr)
	if sel.X != p {
		return nil
	}
	return sel.Selection
}

// fgoInlinedArg returns the argument inlined call n of self passes as
// its parameter idx, or nil if n inlines another function.
func fgoInlinedArg(n *ir.InlinedCallExpr, self *ir.Name, idx int) ir.Node {
	isSelf := false
	var as *ir.AssignListStmt
	for _, x := range n.Init() {
		switch x.Op() {
		case ir.OINLMARK:
			isSelf = base.Ctxt.InlTree.InlinedFunction(int(x.(*ir.InlineMarkStmt).Index)) == self.Linksym()
		case ir.OAS2:
			if a := x.(*ir.AssignListStmt); a.Def && len(a.Lhs) == len(a.Rhs) {
				as = a
			}
		}
	}
	if !isSelf || as == nil || idx >= len(as.Lhs) {
		return nil
	}
	if l, ok := as.Lhs[idx].(*ir.Name); !ok || !l.InlFormal() {
		return nil
	}
	return as.Rhs[idx]
}

// fgoRootedAt reports whether n addresses memory inside the object p
// points to: p.f, p.a[i], and so on.
func fgoRootedAt(n ir.Node, p *ir.Name) bool {
	for {
		switch n.Op() {
		case ir.OADDR:
			n = n.(*ir.AddrExpr).X
		case ir.OSLICE, ir.OSLICEARR, ir.OSLICE3, ir.OSLICE3ARR:
			n = n.(*ir.SliceExpr).X
		case ir.ODOT:
			n = n.(*ir.SelectorExpr).X
		case ir.ODOTPTR:
			return n.(*ir.SelectorExpr).X == p
		case ir.OINDEX:
			x := n.(*ir.IndexExpr).X
			if !x.Type().IsArray() {
				return false
			}
			n = x
		case ir.OCONVNOP:
			n = n.(*ir.ConvExpr).X
		default:
			return n == p
		}
	}
}

// fgoSimpleStmt reports whether n is a simple statement, which borrow
// inference treats as evaluated as a whole.
func fgoSimpleStmt(n ir.Node) bool {
	switch n.Op() {
	case ir.OAS, ir.OAS2, ir.OAS2FUNC, ir.OASOP, ir.ORETURN, ir.OCALLFUNC:
		return true
	}
	return false
}

func fgoSizeClass(t *types.Type) int64 { return (t.Size() + 15) / 16 }

// fgoStringRead treats a read of a nogc object's string or slice field
// like an allocation. The value points into a buffer the object owns,
// which is fine for uses that end with the frame (the counting pass keeps
// the object alive over them); a value that escapes is copied onto the GC
// heap instead, which ssagen does when the read is marked EscHeap.
func (e *escape) fgoStringRead(k hole, n ir.Node) bool {
	if !e.curfn.FgoNogc() || !ir.FgoBufField(n) && !ir.FgoPtrSliceField(n) {
		return false
	}
	e.spill(k, n)
	e.discard(n.(*ir.SelectorExpr).X)
	return true
}

// fgoStringStore handles a store into a nogc object's string or slice
// field, which copies the value: the stored value goes nowhere.
func (e *escape) fgoStringStore(n ir.Node) (hole, bool) {
	if !e.curfn.FgoNogc() || !ir.FgoBufField(n) && !ir.FgoPtrSliceField(n) {
		return hole{}, false
	}
	e.discard(n.(*ir.SelectorExpr).X)
	return e.discardHole(), true
}

// fgoPtrLits holds the struct literals that nogc code takes the address
// of, which are built by storing into each field of the new object.
var fgoPtrLits = map[ir.Node]bool{}

func (e *escape) fgoPtrLit(n *ir.AddrExpr) {
	if e.curfn.FgoNogc() && n.X.Op() == ir.OSTRUCTLIT {
		fgoPtrLits[n.X] = true
	}
}

// fgoStringElt is fgoStringStore for an element of such a struct literal.
func (e *escape) fgoStringElt(lit *ir.CompLitExpr, elt ir.Node) bool {
	kv := elt.(*ir.StructKeyExpr)
	if !fgoPtrLits[lit] || !types.FgoBufType(kv.Field.Type) && !types.FgoPtrSliceType(kv.Field.Type) {
		return false
	}
	e.discard(kv.Value)
	return true
}
