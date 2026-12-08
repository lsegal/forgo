// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import "go/constant"

// This file lets macros, and the comptime functions they call, use
// comptime/ast.

// typeNode is the type ast.Node.
var typeNode = &Type{name: Qualified(NodePackage, "Node")}

// isNodeType reports whether t is ast.Node. Macro bodies need not import the
// package to call it Node.
func isNodeType(t *Type) bool {
	return t != nil && t.kind == opaqueType && (t.name == typeNode.name || t.name == "Node")
}

// takesNodes reports whether a parameter of type t can be syntax.
func takesNodes(t *Type) bool {
	return isNodeType(t) || t != nil && t.kind == sliceType && isNodeType(t.elem)
}

// A nodeMethod is a method of a Node, as in n.Kind.
type nodeMethod struct {
	n    NodeVal
	name string
}

// nodeArgs evaluates the arguments of x, spreading out a final args... .
func (in *Interp) nodeArgs(sc *scope, x *Call) []Value {
	var args []Value
	for i, a := range x.Args {
		v := concrete(in.eval(sc, a, nil).v)
		if !x.Dots || i < len(x.Args)-1 {
			args = append(args, v)
			continue
		}
		list, ok := v.(ArrayVal)
		if !ok {
			in.fail(a, "cannot spread this value: it is not a slice")
		}
		args = append(args, list.Elems...)
	}
	in.at = x.src()
	return args
}

// nodeFunc evaluates x, a call of comptime/ast's function name.
func (in *Interp) nodeFunc(sc *scope, x *Call, name string) []operand {
	args := in.nodeArgs(sc, x)
	var pos any
	if in.Nodes != nil {
		pos = in.Nodes.NewPos(x.src())
	}
	v := NodeCall(in.Expansion, pos, name, args)
	if v == nil { // Declare
		in.Inputs.Effect()
		return nil
	}
	return []operand{{v: v, t: typeNode}}
}

// callNodeMethod evaluates x, a call of m.
func (in *Interp) callNodeMethod(sc *scope, x *Call, m nodeMethod) []operand {
	v := NodeMethod(in.Expansion, in.Nodes, m.n, m.name, in.nodeArgs(sc, x))
	t := (*Type)(nil) // for Value, as if it was written in place of the call
	switch m.name {
	case "Error", "ErrorAt", "ErrorRange":
		in.Inputs.Effect()
		return nil
	case "Children", "Parts":
		t = &Type{kind: sliceType, elem: typeNode}
	case "Kind", "Name", "Op", "StringValue", "File":
		t = universe["string"]
	case "IntValue", "Line", "Column":
		t = universe["int"]
	}
	return []operand{{v: v, t: t}}
}

// nodeValue returns v, the operand of a type assertion or type switch, as an
// interface value if it is a scalar. It is from NodeMethod's Value then, whose
// type is any for the type checker: nothing else that is not an interface
// value gets here.
func nodeValue(v operand) operand {
	if _, ok := v.v.(constant.Value); ok {
		return operand{v: Iface{defaultType(v), v.v}, t: typeAny}
	}
	return v
}
