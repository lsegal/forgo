// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgogpu

import (
	"fmt"
	"go/constant"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"cmd/compile/internal/syntax"
	"cmd/compile/internal/types2"
)

// GPUPkg is the import path of the gpu package.
const GPUPkg = "fgo/gpu"

// Error is a compile error in GPU code.
type Error struct {
	Pos syntax.Pos
	Msg string
}

// Entry is a compiled GPU entry point.
type Entry struct {
	Decl  *syntax.FuncDecl
	Obj   *types2.Func
	Stage Stage
	// VaryingGo is the Go type of the varyings a vertex shader returns or
	// a fragment shader reads, or nil.
	VaryingGo types2.Type
	// Attribute reports, for each parameter of a vertex shader, whether
	// it is a vertex attribute, which host code binds as a gpu.Buffer of
	// the parameter's type.
	Attribute []bool
	// VaryingParam reports whether a fragment shader's first parameter is
	// its varyings, which host code does not bind.
	VaryingParam bool
	Func         *Func
	Desc         string // what gpu.Register decodes
}

// Directive is a parsed //fgo:kernel, //fgo:vertex or //fgo:fragment
// directive.
type Directive struct {
	Stage     Stage
	Workgroup [3]int
	// Shaders: group(N) puts every resource in bind group (descriptor
	// set) N, and binding(N) numbers the resources from N; -1 when the
	// directive does not say.
	Group, Binding int
	// Shaders: group(param=N) and binding(param=N) place one parameter.
	ParamGroup, ParamBinding map[string]int
}

// Binding limits: WebGPU's default maxBindGroups and
// maxBindingsPerBindGroup, which Vulkan's minimum of 4 descriptor sets
// also allows.
const (
	maxGroups   = 4
	maxBindings = 1000
)

// ParseDirective parses the text of a GPU directive (without the leading
// "//"). It reports ok=false when text is not a GPU directive at all.
func ParseDirective(text string) (d Directive, ok bool, err error) {
	word, rest, _ := strings.Cut(text, " ")
	switch word {
	case "fgo:kernel":
		d.Stage = Kernel
	case "fgo:vertex":
		d.Stage = Vertex
	case "fgo:fragment":
		d.Stage = Fragment
	default:
		return d, false, nil
	}
	d.Workgroup = [3]int{64, 1, 1}
	d.Group, d.Binding = -1, -1
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return d, true, nil
	}
	if d.Stage != Kernel {
		return d, true, parseShaderArgs(&d, word, rest)
	}
	args, ok := strings.CutPrefix(rest, "workgroup(")
	if !ok || !strings.HasSuffix(args, ")") {
		return d, true, fmt.Errorf("malformed //fgo:kernel directive: want //fgo:kernel workgroup(x[, y[, z]])")
	}
	parts := strings.Split(strings.TrimSuffix(args, ")"), ",")
	if len(parts) > 3 {
		return d, true, fmt.Errorf("workgroup size has %d dimensions, at most 3 allowed", len(parts))
	}
	for i, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return d, true, fmt.Errorf("workgroup size %q is not an integer", strings.TrimSpace(p))
		}
		d.Workgroup[i] = n
	}
	if err := checkWorkgroup(d.Workgroup); err != nil {
		return d, true, err
	}
	return d, true, nil
}

// parseShaderArgs parses the group(...) and binding(...) arguments of
// the shader directive word.
func parseShaderArgs(d *Directive, word, rest string) error {
	malformed := fmt.Errorf("malformed //%s directive: want group(N), binding(N), group(param=N) or binding(param=N)", word)
	for rest != "" {
		open := strings.IndexByte(rest, '(')
		closing := strings.IndexByte(rest, ')')
		if open < 0 || closing < open {
			return malformed
		}
		key, arg := strings.TrimSpace(rest[:open]), strings.TrimSpace(rest[open+1:closing])
		rest = strings.TrimSpace(rest[closing+1:])
		if key != "group" && key != "binding" {
			if key == "workgroup" {
				return fmt.Errorf("//%s takes no workgroup size; only kernels have one", word)
			}
			return malformed
		}
		param, num, named := strings.Cut(arg, "=")
		if !named {
			num = param
		}
		param, num = strings.TrimSpace(param), strings.TrimSpace(num)
		n, err := strconv.Atoi(num)
		if err != nil || n < 0 {
			return fmt.Errorf("%s %q is not a non-negative integer", key, num)
		}
		limit := maxBindings
		if key == "group" {
			limit = maxGroups
		}
		if n >= limit {
			return fmt.Errorf("%s %d is out of range; WebGPU and Vulkan guarantee %ss 0 to %d", key, n, key, limit-1)
		}
		switch {
		case named:
			if !syntaxIsIdent(param) {
				return malformed
			}
			m := &d.ParamBinding
			if key == "group" {
				m = &d.ParamGroup
			}
			if *m == nil {
				*m = map[string]int{}
			}
			if _, dup := (*m)[param]; dup {
				return fmt.Errorf("//%s sets the %s of %s twice", word, key, param)
			}
			(*m)[param] = n
		case key == "group":
			if d.Group >= 0 {
				return fmt.Errorf("//%s sets the group twice", word)
			}
			d.Group = n
		default:
			if d.Binding >= 0 {
				return fmt.Errorf("//%s sets the first binding twice", word)
			}
			d.Binding = n
		}
	}
	return nil
}

func syntaxIsIdent(s string) bool {
	for i, r := range s {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || i > 0 && r >= '0' && r <= '9') && r < 128 {
			return false
		}
	}
	return s != ""
}

// maxUniformBlock is the largest uniform struct placed in a uniform
// buffer: the smallest maxUniformBufferRange Vulkan guarantees (WebGPU
// allows 64 KiB by default). A larger one is bound as a read-only
// storage buffer.
const maxUniformBlock = 16384

// Workgroup limits every backend supports (the minimums Vulkan, Metal
// and WebGPU guarantee).
const (
	maxWorkgroupXY    = 1024
	maxWorkgroupZ     = 64
	maxWorkgroupTotal = 1024
)

// maxAttributes is the most vertex attributes a vertex shader can have
// (the minimum OpenGL guarantees). On Metal, attribute i is read from
// vertex buffer metalAttributeBuffer-i.
const maxAttributes = 16

// metalAttributeBuffer is the Metal buffer index vertex attribute 0 is
// read from; attribute i is read from metalAttributeBuffer-i, so the
// attributes' buffers stay clear of the shader's own buffer arguments,
// which count up from 0.
const metalAttributeBuffer = 30

func checkWorkgroup(wg [3]int) error {
	names := [3]string{"x", "y", "z"}
	for i, n := range wg {
		if n < 1 {
			return fmt.Errorf("workgroup size %s = %d must be at least 1", names[i], n)
		}
		limit := maxWorkgroupXY
		if i == 2 {
			limit = maxWorkgroupZ
		}
		if n > limit {
			return fmt.Errorf("workgroup size %s = %d exceeds the limit of %d", names[i], n, limit)
		}
	}
	if total := wg[0] * wg[1] * wg[2]; total > maxWorkgroupTotal {
		return fmt.Errorf("workgroup has %d invocations, more than the limit of %d", total, maxWorkgroupTotal)
	}
	return nil
}

// Compile lowers every function in files that has a GPU directive.
// directive returns a function declaration's directive text, or "".
// It returns an Entry for every such function, with Func and Desc set
// only when there were no errors.
//
// libraries returns the GPU library (see ExportLibrary) in the export
// data of the package with the given path, or "". It may be nil.
func Compile(pkg *types2.Package, info *types2.Info, sizes types2.Sizes, files []*syntax.File, directive func(*syntax.FuncDecl) string, libraries func(path string) string) ([]*Entry, []Error) {
	c := newCompiler(pkg, info, sizes, files, libraries)
	var entries []*Entry
	for _, f := range files {
		for _, d := range f.DeclList {
			fd, ok := d.(*syntax.FuncDecl)
			if !ok {
				continue
			}
			text := directive(fd)
			if text == "" {
				continue
			}
			dir, ok, err := ParseDirective(text)
			if !ok {
				continue
			}
			if err != nil {
				c.errorf(fd.Pos(), "%v", err)
				continue
			}
			obj, _ := info.Defs[fd.Name].(*types2.Func)
			if obj == nil {
				continue
			}
			c.entryObjs = append(c.entryObjs, obj)
			entries = append(entries, c.entry(fd, obj, dir))
		}
	}
	if len(c.errs) > 0 {
		return entries, c.errs
	}
	for _, e := range entries {
		e.Desc = describe(e.Func, c)
	}
	return entries, nil
}

// newCompiler returns a compiler for the functions of pkg in files.
func newCompiler(pkg *types2.Package, info *types2.Info, sizes types2.Sizes, files []*syntax.File, libraries func(string) string) *compiler {
	c := &compiler{
		pkg:        pkg,
		info:       info,
		sizes:      sizes,
		decls:      map[*types2.Func]*syntax.FuncDecl{},
		helpers:    map[helperKey]*Func{},
		types:      map[string]*Type{},
		names:      map[string]int{"fgo_vin": 1, "fgo_vout": 1, "fgo_fin": 1, "fgo_fout": 1}, // the backends' own stage structs
		seenErr:    map[syntax.Pos]bool{},
		goTypes:    map[*Var]types2.Type{},
		params:     map[*Func][]*Var{},
		pos:        map[any]syntax.Pos{},
		unames:     map[*Type]UName{},
		paramNames: map[*Func][]string{},
		libraries:  libraries,
		libs:       map[string]*library{},
		imported:   map[string]*Func{},
		bases:      map[string]*syntax.PosBase{},
		tctxt:      types2.NewContext(),
	}
	for _, name := range intOpNames {
		c.names[name] = 1 // emitted by the text backends; see intops.go
	}
	// Names the backends give the matrix types and functions they write
	// out (see matNames), which must not be a struct's or helper's.
	for n := 2; n <= 4; n++ {
		for _, name := range matNames(n) {
			c.names[name] = 1
		}
	}
	for _, f := range files {
		for _, d := range f.DeclList {
			fd, ok := d.(*syntax.FuncDecl)
			if !ok {
				continue
			}
			if obj, _ := info.Defs[fd.Name].(*types2.Func); obj != nil {
				c.decls[obj] = fd
			}
		}
	}
	return c
}

type compiler struct {
	pkg        *types2.Package
	info       *types2.Info
	sizes      types2.Sizes
	decls      map[*types2.Func]*syntax.FuncDecl
	helpers    map[helperKey]*Func
	lowering   map[*types2.Func]bool
	entryObjs  []*types2.Func
	types      map[string]*Type
	names      map[string]int
	errs       []Error
	seenErr    map[syntax.Pos]bool
	goTypes    map[*Var]types2.Type
	params     map[*Func][]*Var
	unames     map[*Type]UName // see uniformNames
	paramNames map[*Func][]string

	// pos holds the positions of the IR nodes the uniformity analysis
	// reports about: Ifs, Loops, && and || Binaries, Calls and Barrier
	// Intrinsics.
	pos map[any]syntax.Pos

	// subst maps the type parameters of the generic function being
	// lowered to its type arguments.
	subst map[*types2.TypeParam]types2.Type
	tctxt *types2.Context

	// Functions of other packages (see library.go).
	libraries func(path string) string
	libs      map[string]*library // decoded, by package path
	imported  map[string]*Func    // by key
	bases     map[string]*syntax.PosBase
}

// entryParams returns an entry point's parameters, in order.
func (c *compiler) entryParams(f *Func) []*Var { return c.params[f] }

func (c *compiler) errorf(pos syntax.Pos, format string, args ...any) {
	if c.seenErr[pos] {
		return
	}
	c.seenErr[pos] = true
	c.errs = append(c.errs, Error{pos, fmt.Sprintf(format, args...)})
}

// uniqueName returns an identifier based on base that no other call
// returned.
func (c *compiler) uniqueName(base string) string {
	n := c.names[base]
	c.names[base] = n + 1
	if n == 0 {
		return base
	}
	return fmt.Sprintf("%s_%d", base, n)
}

// gpuPkgType reports whether t is the named type name of package gpu.
func gpuNamed(t types2.Type) (*types2.Named, string) {
	n, ok := types2.Unalias(t).(*types2.Named)
	if !ok || n.Obj().Pkg() == nil || n.Obj().Pkg().Path() != GPUPkg {
		return nil, ""
	}
	return n, n.Obj().Name()
}

// typeOf converts a Go type to a GPU type. It returns nil, with a reason,
// for types GPU code cannot use.
func (c *compiler) typeOf(t types2.Type) (*Type, string) {
	t = c.concrete(types2.Unalias(t))
	if n, name := gpuNamed(t); n != nil {
		switch name {
		case "Vec2", "Vec3", "Vec4":
			elem, why := c.typeOf(n.TypeArgs().At(0))
			if elem == nil {
				return nil, why
			}
			if !elem.IsNumeric() {
				return nil, fmt.Sprintf("gpu.%s of %s is not supported", name, elem.Kind)
			}
			return c.intern(&Type{Kind: KVec, Elem: elem, N: int(name[3] - '0')}), ""
		case "Mat2", "Mat3", "Mat4":
			return c.matType(int(name[3] - '0')), ""
		case "Buffer":
			elem, why := c.typeOf(n.TypeArgs().At(0))
			if elem == nil {
				return nil, why
			}
			if !elem.IsValue() {
				return nil, "a gpu.Buffer cannot hold " + types2.TypeString(n.TypeArgs().At(0), nil)
			}
			return c.intern(&Type{Kind: KBuffer, Elem: elem}), ""
		case "Texture2D":
			return tTex, ""
		case "Texture2DArray":
			return texTypes[Tex2DArray], ""
		case "TextureCube":
			return texTypes[TexCube], ""
		case "Texture3D":
			return texTypes[Tex3D], ""
		case "DepthTexture2D":
			return texTypes[TexDepth2D], ""
		case "Sampler":
			return tSamp, ""
		case "ComparisonSampler":
			return tCSamp, ""
		case "Size":
			return nil, "gpu.Size is a host type"
		case "Shared":
			return nil, sharedOnly
		}
	}
	if tp, ok := t.(*types2.TypeParam); ok {
		return nil, fmt.Sprintf("type parameter %s is not supported in GPU code", tp.Obj().Name())
	}
	switch u := t.Underlying().(type) {
	case *types2.Basic:
		switch u.Kind() {
		case types2.Bool, types2.UntypedBool:
			return tBool, ""
		case types2.Int32, types2.Int, types2.UntypedInt, types2.UntypedRune:
			return tInt, ""
		case types2.Uint32, types2.Uint:
			return tUint, ""
		case types2.Float32, types2.UntypedFloat:
			return tFloat, ""
		case types2.String, types2.UntypedString:
			return nil, "strings are not supported in GPU code"
		case types2.Float64:
			return nil, "float64 is not supported in GPU code (use float32)"
		case types2.Int64, types2.Uint64, types2.Uintptr:
			return nil, fmt.Sprintf("%s is not supported in GPU code (use a 32-bit integer type)", u)
		case types2.UntypedNil:
			return nil, "pointers are not supported in GPU code"
		}
		return nil, fmt.Sprintf("%s is not supported in GPU code", u)
	case *types2.Array:
		elem, why := c.typeOf(u.Elem())
		if elem == nil {
			return nil, why
		}
		if !elem.IsValue() {
			return nil, "arrays of " + types2.TypeString(u.Elem(), nil) + " are not supported in GPU code"
		}
		return c.intern(&Type{Kind: KArray, Elem: elem, N: int(u.Len())}), ""
	case *types2.Struct:
		return c.structType(t, u)
	case *types2.Slice:
		return nil, "slices are not supported in GPU code (a GPU function takes a gpu.Buffer parameter instead)"
	case *types2.Map:
		return nil, "maps are not supported in GPU code"
	case *types2.Chan:
		return nil, "channels are not supported in GPU code"
	case *types2.Interface:
		return nil, "interfaces are not supported in GPU code"
	case *types2.Pointer:
		return nil, "pointers are not supported in GPU code"
	case *types2.Signature:
		return nil, "func values are not supported in GPU code"
	case *types2.Tuple:
		return nil, "multiple values are not supported in GPU code"
	}
	return nil, fmt.Sprintf("type %s is not supported in GPU code", types2.TypeString(t, nil))
}

func (k Kind) String() string {
	return [...]string{"bool", "int32", "uint32", "float32", "vector", "matrix", "array", "struct", "buffer", "texture", "sampler"}[k]
}

func (c *compiler) intern(t *Type) *Type {
	key := typeKey(t)
	if old := c.types[key]; old != nil {
		return old
	}
	c.types[key] = t
	return t
}

// matType returns the type of an n×n matrix.
func (c *compiler) matType(n int) *Type {
	col := c.intern(&Type{Kind: KVec, Elem: tFloat, N: n})
	return c.intern(&Type{Kind: KMat, Elem: col, N: n})
}

func typeKey(t *Type) string {
	switch t.Kind {
	case KMat:
		return fmt.Sprintf("mat%d", t.N)
	case KVec:
		return fmt.Sprintf("vec%d<%s>", t.N, typeKey(t.Elem))
	case KArray:
		return fmt.Sprintf("[%d]%s", t.N, typeKey(t.Elem))
	case KBuffer:
		return "buffer<" + typeKey(t.Elem) + ">"
	case KTexture, KSampler:
		return fmt.Sprintf("%s%d", t.Kind, t.N)
	case KStruct:
		return "struct " + t.Name
	}
	return t.Kind.String()
}

func (c *compiler) structType(t types2.Type, u *types2.Struct) (*Type, string) {
	key := "go:" + types2.TypeString(t, nil)
	if old := c.types[key]; old != nil {
		return old, ""
	}
	goName := types2.TypeString(t, func(p *types2.Package) string { return "" })
	base := "S"
	if n, ok := t.(*types2.Named); ok {
		base = n.Obj().Name()
	}
	st := &Type{Kind: KStruct, GoName: goName, Key: types2.TypeString(t, nil), Name: c.uniqueName("fgo_" + sanitize(base))}
	c.types[key] = st
	for i := 0; i < u.NumFields(); i++ {
		f := u.Field(i)
		ft, why := c.typeOf(f.Type())
		if ft == nil {
			delete(c.types, key)
			return nil, why
		}
		if !ft.IsValue() {
			delete(c.types, key)
			return nil, fmt.Sprintf("struct field %s cannot be a %s; only a GPU function's parameters can be", f.Name(), types2.TypeString(f.Type(), func(p *types2.Package) string { return p.Name() }))
		}
		st.Fields = append(st.Fields, &Field{Name: fmt.Sprintf("f%d_%s", i, sanitize(f.Name())), Type: ft})
	}
	if len(st.Fields) == 0 {
		delete(c.types, key)
		return nil, "empty structs are not supported in GPU code"
	}
	c.types["struct "+st.Name] = st
	return st, ""
}

func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 128 && (r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// sharedOnly says where gpu.Shared can be used.
const sharedOnly = "gpu.Shared can only be the type of a variable declared with var in the top-level block of a //fgo:kernel function"

// maxShared is the most workgroup-shared memory, in bytes, a kernel can
// declare: the smallest limit Vulkan (maxComputeSharedMemorySize),
// WebGPU (maxComputeWorkgroupStorageSize) and Metal guarantee.
const maxShared = 16384

// fn is the state of lowering one function.
type fn struct {
	c      *compiler
	f      *Func
	entry  *Func // the entry point being compiled
	vars   map[*types2.Var]*Var
	shared map[*types2.Var]*Var // the kernel's gpu.Shared variables
	names  map[string]int
	named  []*Var // named results
	loops  int
	depth  int // nesting of blocks; the function body is 1

	// nresults is the number of results a helper returns: with more
	// than one, its Result is a struct of them (see resultsType).
	nresults int
	// targets are the loops and switches around the statement being
	// lowered, innermost last.
	targets []*jumpTarget
}

func (l *fn) newVar(name string, t *Type) *Var {
	base := "v_" + sanitize(name)
	n := l.names[base]
	l.names[base] = n + 1
	if n > 0 {
		base = fmt.Sprintf("%s%d", base, n)
	}
	return &Var{Name: base, Type: t}
}

func (c *compiler) posType(pos syntax.Pos, t types2.Type) *Type {
	gt, why := c.typeOf(t)
	if gt == nil {
		c.errorf(pos, "%s", why)
	}
	return gt
}

// entry lowers the entry point fd.
func (c *compiler) entry(fd *syntax.FuncDecl, obj *types2.Func, dir Directive) *Entry {
	sig := obj.Type().(*types2.Signature)
	e := &Entry{Decl: fd, Obj: obj, Stage: dir.Stage}
	before := len(c.errs)
	if fd.Recv != nil {
		c.errorf(fd.Pos(), "a GPU %s cannot be a method", dir.Stage)
		return e
	}
	if sig.TypeParams().Len() > 0 {
		c.errorf(fd.Pos(), "a GPU %s cannot be generic", dir.Stage)
		return e
	}
	if fd.Body == nil {
		c.errorf(fd.Pos(), "a GPU %s must have a body", dir.Stage)
		return e
	}
	f := &Func{
		Name:      "fgo_" + sanitize(fd.Name.Value),
		GoName:    fd.Name.Value,
		Entry:     true,
		Stage:     dir.Stage,
		Workgroup: dir.Workgroup,
		Builtins:  map[string]bool{},
		Depth:     -1,
	}
	l := &fn{c: c, f: f, entry: f, vars: map[*types2.Var]*Var{}, shared: map[*types2.Var]*Var{}, names: map[string]int{}}
	params := fd.Type.ParamList
	paramPos := func(i int) syntax.Pos { return params[i].Pos() }

	// Results.
	res := sig.Results()
	switch dir.Stage {
	case Kernel:
		if res.Len() > 0 {
			c.errorf(fd.Pos(), "a GPU kernel cannot return results; it writes its output to a gpu.Buffer")
		}
	case Vertex:
		if res.Len() < 1 || res.Len() > 2 || !isVec4f(res.At(0).Type()) {
			c.errorf(fd.Pos(), "a vertex shader returns the position, a gpu.Vec4[float32], and optionally a struct of varyings")
			break
		}
		if res.Len() == 2 {
			vt := res.At(1).Type()
			e.VaryingGo = vt
			f.Varying, f.Flat = c.varyingType(fd.Type.ResultList[len(fd.Type.ResultList)-1].Pos(), vt)
		}
	case Fragment:
		if res.Len() != 1 {
			c.errorf(fd.Pos(), "a fragment shader returns its color, a gpu.Vec4[float32], or a struct of colors and a depth")
			break
		}
		if !isVec4f(res.At(0).Type()) {
			c.fragmentOutput(fd.Type.ResultList[0].Pos(), res.At(0).Type(), f)
		}
	}
	if res.Len() > 0 && res.At(0).Name() != "" && res.At(0).Name() != "_" {
		c.errorf(fd.Pos(), "a GPU %s cannot have named results", dir.Stage)
	}

	// Parameters.
	var paramsBlock *Type
	nbuf, binding, location := 0, 0, 0
	var buffers []*Resource
	resParam := map[*Resource]string{} // the parameter name of each resource
	for i := 0; i < sig.Params().Len(); i++ {
		p := sig.Params().At(i)
		t, why := c.typeOf(p.Type())
		if t == nil {
			c.errorf(paramPos(i), "parameter %s of GPU %s %s: %s", p.Name(), dir.Stage, obj.Name(), why)
			continue
		}
		v := l.newVar(p.Name(), t)
		l.vars[p] = v
		c.goTypes[v] = p.Type()
		c.params[f] = append(c.params[f], v)
		c.paramNames[f] = append(c.paramNames[f], p.Name())
		e.Attribute = append(e.Attribute, false)
		switch t.Kind {
		case KBuffer:
			if !c.checkBufferLayout(paramPos(i), p.Type(), t.Elem) {
				continue
			}
			r := &Resource{Kind: RBuffer, Binding: binding, Slot: binding, Var: v, Type: t.Elem, Index: nbuf}
			resParam[r] = p.Name()
			binding++
			nbuf++
			v.Res = r
			buffers = append(buffers, r)
			f.Resources = append(f.Resources, r)
			continue
		case KTexture, KSampler:
			if dir.Stage == Kernel && (t.Kind == KTexture && t.Dim() != Tex2D || t == tCSamp) {
				c.errorf(paramPos(i), "parameter %s: a kernel can take a gpu.Texture2D and a gpu.Sampler, but not a %s yet; only shaders read the other texture types", p.Name(), resourceTypeName(t))
				continue
			}
			k := RTexture
			if t.Kind == KSampler {
				k = RSampler
			}
			r := &Resource{Kind: k, Binding: binding, Slot: binding, Var: v}
			resParam[r] = p.Name()
			binding++
			v.Res = r
			f.Resources = append(f.Resources, r)
			continue
		}
		if !c.checkStorable(paramPos(i), t, "parameter "+p.Name()) {
			continue
		}
		switch dir.Stage {
		case Kernel:
			if paramsBlock == nil {
				paramsBlock = &Type{Kind: KStruct, Name: c.uniqueName(f.Name + "_params"), GoName: obj.Name() + " parameters"}
			}
			paramsBlock.Fields = append(paramsBlock.Fields, &Field{Name: "p_" + sanitize(p.Name()) + strconv.Itoa(i), Type: t})
			f.Inputs = append(f.Inputs, &Input{Kind: InParam, Var: v, Field: len(paramsBlock.Fields) - 1})
		case Vertex:
			if t.Kind == KStruct {
				r := &Resource{Kind: RUniform, Binding: binding, Slot: binding, Var: v, Type: t}
				size, _ := layoutOf(t, Std140)
				r.Large = size > maxUniformBlock
				resParam[r] = p.Name()
				binding++
				f.Resources = append(f.Resources, r)
				f.Inputs = append(f.Inputs, &Input{Kind: InUniform, Var: v, Res: r})
				continue
			}
			if !(t.IsNumeric() || t.Kind == KVec) {
				c.errorf(paramPos(i), "vertex attribute %s must be a scalar or vector, not %s", p.Name(), types2.TypeString(p.Type(), nil))
				continue
			}
			comps := 1
			if t.Kind == KVec {
				comps = t.N
			}
			if goSize := c.sizes.Sizeof(p.Type()); goSize != int64(4*comps) {
				c.errorf(paramPos(i), "vertex attribute %s takes %d bytes in Go but %d on the GPU; use 32-bit components (int32, uint32 or float32)", p.Name(), goSize, 4*comps)
				continue
			}
			if location == maxAttributes {
				c.errorf(paramPos(i), "vertex shader %s has more than %d vertex attributes", obj.Name(), maxAttributes)
				continue
			}
			e.Attribute[len(e.Attribute)-1] = true
			f.Inputs = append(f.Inputs, &Input{Kind: InAttribute, Var: v, Location: location})
			location++
		case Fragment:
			if t.Kind == KStruct && i == 0 {
				f.Varying, f.Flat = c.varyingType(paramPos(i), p.Type())
				e.VaryingGo = p.Type()
				e.VaryingParam = true
				f.Inputs = append(f.Inputs, &Input{Kind: InVarying, Var: v})
				continue
			}
			if t.Kind == KStruct {
				r := &Resource{Kind: RUniform, Binding: binding, Slot: binding, Var: v, Type: t}
				size, _ := layoutOf(t, Std140)
				r.Large = size > maxUniformBlock
				resParam[r] = p.Name()
				binding++
				f.Resources = append(f.Resources, r)
				f.Inputs = append(f.Inputs, &Input{Kind: InUniform, Var: v, Res: r})
				continue
			}
			c.errorf(paramPos(i), "fragment shader parameter %s must be its varyings struct (first), a uniform struct, a gpu.Buffer, a texture or a sampler", p.Name())
		}
	}
	if dir.Stage == Kernel && (paramsBlock != nil || nbuf > 0) {
		// The params block starts with the buffers' lengths.
		blk := &Type{Kind: KStruct, Name: f.Name + "_params", GoName: obj.Name() + " parameters"}
		for i := range nbuf {
			blk.Fields = append(blk.Fields, &Field{Name: fmt.Sprintf("len%d", i), Type: tUint})
		}
		if paramsBlock != nil {
			for _, in := range f.Inputs {
				in.Field += nbuf
			}
			blk.Fields = append(blk.Fields, paramsBlock.Fields...)
		}
		f.Params_ = &Resource{Kind: RParams, Binding: binding, Slot: binding, Type: blk}
	}
	if dir.Stage != Kernel {
		c.placeResources(fd, obj, dir, f, resParam)
	}
	if dir.Stage == Vertex && location > 0 {
		for r, slot := range mslSlots(f) {
			if (r.Kind == RBuffer || r.Kind == RUniform) && slot > metalAttributeBuffer-location {
				c.errorf(fd.Pos(), "vertex shader %s has too many buffers, uniform blocks and vertex attributes together; Metal has %d buffer slots", obj.Name(), metalAttributeBuffer+1)
				break
			}
		}
	}
	if len(c.errs) > before {
		return e
	}
	f.Body = l.structure(l.block(fd.Body.List))
	if dir.Stage != Kernel && !terminates(f.Body) {
		c.errorf(fd.Body.Rbrace, "missing return")
	}
	if len(c.errs) > before {
		return e
	}
	f.Helpers = c.reach(f)
	f.Structs = structsOf(f)
	if f.Stage == Vertex {
		c.checkVertexStores(f)
		if len(c.errs) > before {
			return e
		}
	}
	// A helper lowered for an earlier entry point is reused without
	// lowering it again, so check the stage of the fragment shader
	// functions every helper calls here.
	derivs := false
	for _, h := range f.Helpers {
		walkFunc(h, func(x Expr) {
			in, ok := x.(*Intrinsic)
			if !ok || !fragmentOnly[in.Name] {
				return
			}
			if f.Stage != Fragment {
				c.errorf(c.pos[in], "gpu.%s is only available in a fragment shader, but %s %s reaches it through %s", in.Name, stageNoun[f.Stage], obj.Name(), h.GoName)
			}
			derivs = derivs || in.Name != "Discard"
		})
	}
	if len(c.errs) > before {
		return e
	}
	c.uniformNames(f)
	if f.Stage == Kernel {
		// A helper lowered for an earlier kernel is reused without
		// lowering it again, so look for barriers in every helper.
		for _, h := range f.Helpers {
			walkFunc(h, func(x Expr) {
				if in, ok := x.(*Intrinsic); ok && in.Name == "Barrier" {
					f.Barrier = true
				}
			})
		}
		if f.Barrier {
			c.checkUniformity(f)
			if len(c.errs) > before {
				return e
			}
		}
	}
	if f.Stage == Fragment {
		// gpu.Sample computes the texture's mip level from derivatives,
		// and derivatives are only defined in uniform control flow. Both
		// can be reached through helpers: the shader passes its textures
		// to them.
		for _, g := range append([]*Func{f}, f.Helpers...) {
			walkFunc(g, func(x Expr) {
				if in, ok := x.(*Intrinsic); ok && (in.Name == "Sample" || in.Name == "Tex.Sample" || in.Name == "Tex.SampleCompare" || fragmentOnly[in.Name] && in.Name != "Discard") {
					derivs = true
				}
			})
		}
		if derivs {
			c.checkUniformity(f)
			if len(c.errs) > before {
				return e
			}
		}
	}
	e.Func = f
	return e
}

// placeResources gives the shader f's resources their bind group and
// binding: by default bind group (descriptor set) 0 for a vertex shader
// and 1 for a fragment shader, and bindings in parameter order from 0,
// or what the directive dir chose. Two resources in the same place are
// an error.
func (c *compiler) placeResources(fd *syntax.FuncDecl, obj *types2.Func, dir Directive, f *Func, resParam map[*Resource]string) {
	group := 0
	if f.Stage == Fragment {
		group = 1
	}
	if dir.Group >= 0 {
		group = dir.Group
	}
	next := max(dir.Binding, 0)
	byName := map[string]*Resource{}
	for _, r := range f.Resources {
		name := resParam[r]
		byName[name] = r
		r.Group = group
		if g, ok := dir.ParamGroup[name]; ok {
			r.Group = g
		}
		r.Binding, r.Explicit = next, dir.Binding >= 0
		if b, ok := dir.ParamBinding[name]; ok {
			r.Binding, r.Explicit = b, true
		}
		next = r.Binding + 1
	}
	for _, m := range []map[string]int{dir.ParamGroup, dir.ParamBinding} {
		var names []string
		for name := range m {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if byName[name] == nil {
				c.errorf(fd.Pos(), "the directive of %s shader %s places %s, which is not one of its uniform struct, gpu.Buffer, texture or sampler parameters", f.Stage, obj.Name(), name)
			}
		}
	}
	used := map[[2]int]*Resource{}
	for _, r := range f.Resources {
		k := [2]int{r.Group, r.Binding}
		if old := used[k]; old != nil {
			c.errorf(fd.Pos(), "parameters %s and %s of %s shader %s both use group %d, binding %d", resParam[old], resParam[r], f.Stage, obj.Name(), r.Group, r.Binding)
			continue
		}
		used[k] = r
	}
}

// uniformNames names the std140 forms of the types f's uniform buffers
// hold, which the WGSL and MSL backends declare (see UName).
func (c *compiler) uniformNames(f *Func) {
	f.UNames = map[*Type]UName{}
	wrap := func(elem *Type) {
		n, ok := c.unames[elem]
		if !ok {
			n = UName{Wrap: c.uniqueName("fgo_u_" + sanitize(typeKey(elem)))}
			c.unames[elem] = n
		}
		f.UNames[elem] = n
	}
	var walk func(t *Type)
	walk = func(t *Type) {
		switch t.Kind {
		case KStruct:
			if _, ok := f.UNames[t]; ok {
				return
			}
			for _, fl := range t.Fields {
				walk(fl.Type)
			}
			n, ok := c.unames[t]
			if !ok {
				n = UName{Struct: c.uniqueName(t.Name + "_u"), Load: c.uniqueName(t.Name + "_load")}
				c.unames[t] = n
			}
			f.UNames[t] = n
		case KMat:
			// A Mat2's columns are 8 bytes apart, std140's 16: its
			// std140 form is an array of wrapped columns.
			if matStride(t, Std430) < 16 {
				wrap(t.Elem)
			}
		case KArray:
			walk(t.Elem)
			if (t.Elem.IsScalar() || t.Elem.Kind == KVec) && stride(t.Elem) < 16 {
				wrap(t.Elem)
			}
		}
	}
	for _, r := range f.Resources {
		if r.Std140() {
			walk(r.Type)
		}
	}
}

func isVec4f(t types2.Type) bool {
	n, name := gpuNamed(t)
	if n == nil || name != "Vec4" {
		return false
	}
	b, ok := n.TypeArgs().At(0).(*types2.Basic)
	return ok && b.Kind() == types2.Float32
}

// varyingType checks the varyings struct t and reports which of its
// fields are flat: not interpolated. Integer varyings are always flat,
// and a float varying is flat when its field is tagged gpu:"flat".
func (c *compiler) varyingType(pos syntax.Pos, t types2.Type) (*Type, []bool) {
	gt := c.posType(pos, t)
	if gt == nil {
		return nil, nil
	}
	if gt.Kind != KStruct {
		c.errorf(pos, "varyings must be a struct, not %s", types2.TypeString(t, nil))
		return nil, nil
	}
	st := t.Underlying().(*types2.Struct)
	flat := make([]bool, len(gt.Fields))
	ok := true
	for i, f := range gt.Fields {
		name := st.Field(i).Name()
		if !f.Type.Scalar().IsNumeric() || !(f.Type.IsScalar() || f.Type.Kind == KVec) {
			c.errorf(pos, "varying %s must be a float32, int32 or uint32, or a vector of them", name)
			ok = false
			continue
		}
		flat[i] = f.Type.Scalar().Kind != KFloat
		tag, _ := reflect.StructTag(st.Tag(i)).Lookup("gpu")
		switch tag {
		case "":
		case "flat":
			flat[i] = true
		default:
			c.errorf(pos, "varying %s has tag gpu:%q; the only tag a varying takes is gpu:\"flat\"", name, tag)
			ok = false
		}
	}
	if !ok {
		return nil, nil
	}
	return gt, flat
}

// fragmentOutput checks the struct t a fragment shader returns and
// records it as f's Output: each gpu.Vec4[float32] field is a color
// output, and at most one float32 field, tagged gpu:"depth", is the
// depth.
func (c *compiler) fragmentOutput(pos syntax.Pos, t types2.Type, f *Func) {
	const want = "a fragment shader returns its color, a gpu.Vec4[float32], or a struct of colors and a depth"
	st, ok := types2.Unalias(t).Underlying().(*types2.Struct)
	if !ok {
		c.errorf(pos, "%s, not %s", want, types2.TypeString(t, nil))
		return
	}
	gt := c.posType(pos, t)
	if gt == nil {
		return
	}
	ok = true
	colors := 0
	for i := 0; i < st.NumFields(); i++ {
		fl := st.Field(i)
		tag, _ := reflect.StructTag(st.Tag(i)).Lookup("gpu")
		switch tag {
		case "depth":
			if gt.Fields[i].Type != tFloat {
				c.errorf(pos, "fragment output %s is the depth, so it must be a float32, not %s", fl.Name(), types2.TypeString(fl.Type(), func(p *types2.Package) string { return p.Name() }))
				ok = false
			} else if f.Depth >= 0 {
				c.errorf(pos, "fragment outputs %s and %s are both the depth; a fragment has one depth", st.Field(f.Depth).Name(), fl.Name())
				ok = false
			} else {
				f.Depth = i
			}
		case "":
			if !isVec4f(fl.Type()) {
				c.errorf(pos, "fragment output %s must be a color, a gpu.Vec4[float32], or the depth, a float32 tagged gpu:\"depth\"", fl.Name())
				ok = false
				break
			}
			colors++
		default:
			c.errorf(pos, "fragment output %s has tag gpu:%q; the only tag a fragment output takes is gpu:\"depth\"", fl.Name(), tag)
			ok = false
		}
	}
	if ok && colors > maxColors {
		c.errorf(pos, "a fragment shader has at most %d color outputs, not %d", maxColors, colors)
		ok = false
	}
	if !ok {
		f.Depth = -1
		return
	}
	f.Output = gt
}

// maxColors is the most color outputs a fragment shader can have (the
// minimum Metal, Vulkan and WebGPU guarantee).
const maxColors = 8

// checkStorable reports whether values of t can be stored in GPU memory.
func (c *compiler) checkStorable(pos syntax.Pos, t *Type, what string) bool {
	switch t.Kind {
	case KBool:
		c.errorf(pos, "%s: bool cannot be stored in GPU memory (use uint32)", what)
		return false
	case KArray:
		if t.Elem.Kind == KVec && t.Elem.N == 3 {
			c.errorf(pos, "%s: arrays of gpu.Vec3 cannot be stored in GPU memory (use gpu.Vec4)", what)
			return false
		}
		return c.checkStorable(pos, t.Elem, what)
	case KStruct:
		for _, f := range t.Fields {
			if !c.checkStorable(pos, f.Type, what) {
				return false
			}
		}
	}
	return true
}

// checkBufferLayout checks that elem, the GPU type of the Go type goElem's
// buffer elements, is laid out in GPU memory exactly as Go lays it out,
// so buffers can be copied byte for byte.
func (c *compiler) checkBufferLayout(pos syntax.Pos, bufType types2.Type, elem *Type) bool {
	if !c.checkStorable(pos, elem, "buffer element") {
		return false
	}
	n, _ := gpuNamed(bufType)
	goElem := n.TypeArgs().At(0)
	if why := c.sameLayout(goElem, elem); why != "" {
		c.errorf(pos, "gpu.Buffer element type %s is laid out differently on the GPU: %s", types2.TypeString(goElem, func(p *types2.Package) string { return p.Name() }), why)
		return false
	}
	return true
}

func (c *compiler) sameLayout(goT types2.Type, t *Type) string {
	if t.Kind == KVec && t.N == 3 {
		return "a Vec3 takes 16 bytes in a GPU array but 12 in Go; use a Vec4, or a struct holding the Vec3 and a 4-byte field"
	}
	if t.Kind == KMat && t.N == 3 {
		return "a Mat3 takes 48 bytes on the GPU but 36 in Go, because each of its columns starts at a multiple of 16 bytes; use a Mat4, or pass the Mat3 in a uniform or kernel parameter struct"
	}
	switch t.Kind {
	case KStruct:
		st := types2.Unalias(goT).Underlying().(*types2.Struct)
		var fields []*types2.Var
		for i := 0; i < st.NumFields(); i++ {
			fields = append(fields, st.Field(i))
		}
		goOffs := c.sizes.Offsetsof(fields)
		for i, off := range fieldOffsets(t) {
			if int64(off) != goOffs[i] {
				return fmt.Sprintf("field %s is at offset %d on the GPU but %d in Go; reorder or pad the fields", fields[i].Name(), off, goOffs[i])
			}
			if why := c.sameInner(fields[i].Type(), t.Fields[i].Type); why != "" {
				return why
			}
		}
	case KArray:
		if why := c.sameLayout(types2.Unalias(goT).Underlying().(*types2.Array).Elem(), t.Elem); why != "" {
			return why
		}
	}
	if goSize := c.sizes.Sizeof(goT); int64(stride(t)) != goSize {
		return fmt.Sprintf("it takes %d bytes on the GPU but %d in Go; pad it to %d bytes", stride(t), goSize, stride(t))
	}
	return ""
}

// sameInner checks a struct field, where a Vec3 can be followed by a
// 4-byte field in the same 16 bytes.
func (c *compiler) sameInner(goT types2.Type, t *Type) string {
	if t.Kind == KVec && t.N == 3 {
		return ""
	}
	return c.sameLayout(goT, t)
}

// segments returns, for a value of Go type goT and GPU type t placed at
// gpuOff in a parameter block laid out by the rules r, the byte ranges
// to copy: {host offset, block offset, size}.
func (c *compiler) segments(goT types2.Type, t *Type, goOff, gpuOff int, r Rules, out [][3]int) [][3]int {
	switch t.Kind {
	case KInt, KUint, KFloat:
		if n := len(out); n > 0 && out[n-1][0]+out[n-1][2] == goOff && out[n-1][1]+out[n-1][2] == gpuOff {
			out[n-1][2] += 4
			return out
		}
		return append(out, [3]int{goOff, gpuOff, 4})
	case KVec:
		for i := range t.N {
			out = c.segments(nil, t.Elem, goOff+4*i, gpuOff+4*i, r, out)
		}
	case KMat:
		// Go packs a Mat3's columns in 12 bytes each; the GPU starts
		// each one at a multiple of 16.
		for i := range t.N {
			out = c.segments(nil, t.Elem, goOff+i*4*t.N, gpuOff+i*matStride(t, r), r, out)
		}
	case KArray:
		at := types2.Unalias(goT).Underlying().(*types2.Array)
		goStride := int(c.sizes.Sizeof(at.Elem()))
		for i := range t.N {
			out = c.segments(at.Elem(), t.Elem, goOff+i*goStride, gpuOff+i*strideOf(t.Elem, r), r, out)
		}
	case KStruct:
		st := types2.Unalias(goT).Underlying().(*types2.Struct)
		var fields []*types2.Var
		for i := 0; i < st.NumFields(); i++ {
			fields = append(fields, st.Field(i))
		}
		goOffs := c.sizes.Offsetsof(fields)
		for i, off := range fieldOffsetsOf(t, r) {
			out = c.segments(fields[i].Type(), t.Fields[i].Type, goOff+int(goOffs[i]), gpuOff+off, r, out)
		}
	}
	return out
}

// fieldLayout describes the fields of the struct t (Go type goT), laid
// out by the rules r, for the host package's Field: one
// name/offset/size/stride/len/depth record per field, nested fields
// following theirs with depth+1.
func (c *compiler) fieldLayout(goT types2.Type, t *Type, r Rules, depth int, out []string) []string {
	st := types2.Unalias(goT).Underlying().(*types2.Struct)
	for i, off := range fieldOffsetsOf(t, r) {
		ft, goFT := t.Fields[i].Type, st.Field(i).Type()
		size, _ := layoutOf(ft, r)
		elemStride, n := 0, 0
		inner, goInner := ft, goFT
		if ft.Kind == KArray {
			elemStride, n = strideOf(ft.Elem, r), ft.N
			inner, goInner = ft.Elem, types2.Unalias(goFT).Underlying().(*types2.Array).Elem()
		}
		out = append(out, fmt.Sprintf("%s/%d/%d/%d/%d/%d", st.Field(i).Name(), off, size, elemStride, n, depth))
		if inner.Kind == KStruct {
			out = c.fieldLayout(goInner, inner, r, depth+1, out)
		}
	}
	return out
}

// helperKey identifies a lowered helper: the Go function and, for a
// helper with gpu.Buffer, gpu.Texture2D or gpu.Sampler parameters, the
// entry point resources they are bound to.
type helperKey struct {
	obj   *types2.Func
	res   string
	targs string
}

// helper lowers the same-package function obj, called from GPU code.
//
// res are the entry point resource parameters passed for obj's
// gpu.Buffer, gpu.Texture2D and gpu.Sampler parameters, in order. Such a
// helper is specialized for them: each resource parameter is bound to
// its entry point resource, so the lowered helper refers to that
// resource directly and its Params hold only its value parameters.
// SPIR-V's logical addressing does not allow pointers to storage
// buffers as function parameters, and GLSL and WGSL resources are
// globals (GLSL has no separate samplers to pass), so this lets every
// backend use the resource the way the entry point does.
//
// A generic function is lowered for each list of type arguments targs
// (for a method of a generic type, the type's).
func (c *compiler) helper(pos syntax.Pos, obj *types2.Func, targs []types2.Type, entry *Func, res []*Var) *Func {
	obj = obj.Origin()
	key := helperKey{obj: obj, targs: typeArgsString(targs)}
	if len(res) > 0 {
		var b strings.Builder
		for _, v := range res {
			fmt.Fprintf(&b, "%p,", v)
		}
		key.res = b.String()
	}
	if h := c.helpers[key]; h != nil {
		return h
	}
	if c.lowering == nil {
		c.lowering = map[*types2.Func]bool{}
	}
	if c.lowering[obj] {
		c.errorf(pos, "recursive call to %s: recursion is not supported in GPU code", obj.Name())
		return nil
	}
	for _, e := range c.entryObjs {
		if e == obj {
			c.errorf(pos, "GPU code cannot call the GPU entry point %s", obj.Name())
			return nil
		}
	}
	fd := c.decls[obj]
	if fd == nil || fd.Body == nil {
		c.errorf(pos, "GPU code cannot call %s, which has no Go body", obj.Name())
		return nil
	}
	sig := obj.Type().(*types2.Signature)
	tparams := sig.TypeParams()
	if sig.RecvTypeParams().Len() > 0 {
		tparams = sig.RecvTypeParams()
	}
	if tparams.Len() != len(targs) {
		c.errorf(pos, "GPU code cannot call the generic function %s without its type arguments", obj.Name())
		return nil
	}
	if sig.Variadic() {
		c.errorf(pos, "GPU code cannot call the variadic function %s", obj.Name())
		return nil
	}
	c.lowering[obj] = true
	defer delete(c.lowering, obj)
	outer := c.subst
	defer func() { c.subst = outer }()
	c.subst = nil
	if len(targs) > 0 {
		c.subst = map[*types2.TypeParam]types2.Type{}
		for i, t := range targs {
			c.subst[tparams.At(i)] = t
		}
	}

	name := "fgo_f_" + sanitize(obj.Name())
	if sig.Recv() != nil {
		rt := sig.Recv().Type()
		if _, ok := rt.(*types2.Pointer); ok {
			c.errorf(pos, "GPU code cannot call %s, which has a pointer receiver", obj.Name())
			return nil
		}
		if n, ok := types2.Unalias(rt).(*types2.Named); ok {
			name = "fgo_m_" + sanitize(n.Obj().Name()) + "_" + sanitize(obj.Name())
		}
	}
	goName := obj.Name()
	if len(targs) > 0 {
		goName += "[" + typeArgsString(targs) + "]"
		name += "_" + sanitize(typeArgsString(targs))
	}
	h := &Func{Name: c.uniqueName(name), GoName: goName, key: funcKey(obj, targs), pkg: obj.Pkg().Name()}
	l := &fn{c: c, f: h, entry: entry, vars: map[*types2.Var]*Var{}, shared: map[*types2.Var]*Var{}, names: map[string]int{}}
	var params []*types2.Var
	var pnodes []syntax.Pos
	if sig.Recv() != nil {
		params = append(params, sig.Recv())
		pnodes = append(pnodes, fd.Recv.Pos())
	}
	for i := 0; i < sig.Params().Len(); i++ {
		params = append(params, sig.Params().At(i))
		pnodes = append(pnodes, fd.Type.ParamList[i].Pos())
	}
	ok := true
	nres := 0
	for i, p := range params {
		t, why := c.typeOf(p.Type())
		if t == nil {
			c.errorf(pnodes[i], "parameter %s of %s, called from GPU code: %s", p.Name(), obj.Name(), why)
			ok = false
			continue
		}
		if isResource(t) && nres < len(res) {
			l.vars[p] = res[nres]
			nres++
			continue
		}
		if !t.IsValue() {
			// Only a function of another package, which is not lowered
			// for the calling entry point, gets here.
			c.errorf(pnodes[i], "parameter %s of %s, called from GPU code: functions of other packages cannot take %s parameters", p.Name(), obj.Name(), types2.TypeString(p.Type(), func(p *types2.Package) string { return p.Name() }))
			ok = false
			continue
		}
		v := l.newVar(p.Name(), t)
		l.vars[p] = v
		h.Params = append(h.Params, v)
	}
	switch sig.Results().Len() {
	case 0:
	case 1:
		r := sig.Results().At(0)
		t, why := c.typeOf(r.Type())
		if t == nil {
			c.errorf(fd.Pos(), "result of %s, called from GPU code: %s", obj.Name(), why)
			ok = false
			break
		}
		h.Result = t
		if r.Name() != "" && r.Name() != "_" {
			v := l.newVar(r.Name(), t)
			l.vars[r] = v
			l.named = append(l.named, v)
		}
	default:
		// Several results return one struct holding them.
		st := c.resultsType(fd.Pos(), obj, sig.Results())
		if st == nil {
			ok = false
			break
		}
		h.Result = st
		l.nresults = sig.Results().Len()
		for i := range l.nresults {
			r := sig.Results().At(i)
			if r.Name() == "" {
				continue
			}
			// A result named _ still holds a value a bare return returns.
			v := l.newVar(r.Name(), st.Fields[i].Type)
			l.vars[r] = v
			l.named = append(l.named, v)
		}
	}
	if !ok {
		return nil
	}
	var body []Stmt
	for _, v := range l.named {
		body = append(body, &Decl{V: v})
	}
	body = append(body, l.block(fd.Body.List)...)
	body = l.structure(body)
	if h.Result != nil && !terminates(body) {
		c.errorf(fd.Body.Rbrace, "missing return")
	}
	h.Body = body
	c.helpers[key] = h
	return h
}

// isResource reports whether t is a resource type: a helper's
// parameters of such types are bound to the entry point's resources
// rather than passed.
func isResource(t *Type) bool {
	return t.Kind == KBuffer || t.Kind == KTexture || t.Kind == KSampler
}

// reach returns the helpers f calls, directly or not, callees first.
func (c *compiler) reach(f *Func) []*Func {
	var order []*Func
	seen := map[*Func]bool{}
	var visit func(*Func)
	visit = func(g *Func) {
		walkFunc(g, func(e Expr) {
			if call, ok := e.(*Call); ok && !seen[call.Fn] {
				seen[call.Fn] = true
				visit(call.Fn)
				order = append(order, call.Fn)
			}
		})
	}
	visit(f)
	return order
}

// structsOf returns every struct type f and its helpers use, each after
// the structs it contains.
func structsOf(f *Func) []*Type {
	var order []*Type
	seen := map[*Type]bool{}
	var add func(t *Type)
	add = func(t *Type) {
		if t == nil {
			return
		}
		switch t.Kind {
		case KArray, KBuffer, KVec:
			add(t.Elem)
		case KStruct:
			if seen[t] {
				return
			}
			seen[t] = true
			for _, fl := range t.Fields {
				add(fl.Type)
			}
			order = append(order, t)
		}
	}
	add(f.Varying)
	add(f.Output)
	for _, r := range f.Resources {
		add(r.Type)
	}
	if f.Params_ != nil {
		add(f.Params_.Type)
	}
	for _, g := range append(append([]*Func(nil), f.Helpers...), f) {
		add(g.Result)
		for _, p := range g.Params {
			add(p.Type)
		}
		walkFunc(g, func(e Expr) { add(e.Type()) })
		walkStmts(g.Body, func(s Stmt) {
			if d, ok := s.(*Decl); ok {
				add(d.V.Type)
			}
		})
	}
	for _, in := range f.Inputs {
		add(in.Var.Type)
	}
	for _, v := range f.Shared {
		add(v.Type)
	}
	return order
}

// walkFunc calls fn for every expression in g's body.
func walkFunc(g *Func, fn func(Expr)) {
	walkStmts(g.Body, func(s Stmt) {
		switch s := s.(type) {
		case *Decl:
			walkExpr(s.Init, fn)
		case *Assign:
			walkExpr(s.LHS, fn)
			walkExpr(s.RHS, fn)
		case *ExprStmt:
			walkExpr(s.X, fn)
		case *If:
			walkExpr(s.Cond, fn)
		case *Loop:
			walkExpr(s.Cond, fn)
		case *Return:
			for _, r := range s.Results {
				walkExpr(r, fn)
			}
		}
	})
}

func walkStmts(list []Stmt, fn func(Stmt)) {
	for _, s := range list {
		fn(s)
		switch s := s.(type) {
		case *If:
			walkStmts(s.Then, fn)
			walkStmts(s.Else, fn)
		case *Loop:
			walkStmts(s.Post, fn)
			walkStmts(s.Body, fn)
		case *Block:
			walkStmts(s.Body, fn)
		}
	}
}

func walkExpr(e Expr, fn func(Expr)) {
	if e == nil {
		return
	}
	fn(e)
	switch e := e.(type) {
	case *Unary:
		walkExpr(e.X, fn)
	case *Binary:
		walkExpr(e.X, fn)
		walkExpr(e.Y, fn)
	case *Conv:
		walkExpr(e.X, fn)
	case *Swizzle:
		walkExpr(e.X, fn)
	case *FieldOf:
		walkExpr(e.X, fn)
	case *Index:
		walkExpr(e.X, fn)
		walkExpr(e.I, fn)
	case *Call:
		for _, a := range e.Args {
			walkExpr(a, fn)
		}
	case *Intrinsic:
		for _, a := range e.Args {
			walkExpr(a, fn)
		}
	case *Composite:
		for _, a := range e.Elems {
			walkExpr(a, fn)
		}
	}
}

// terminates reports whether list ends in a statement that leaves the
// function.
func terminates(list []Stmt) bool {
	if len(list) == 0 {
		return false
	}
	switch s := list[len(list)-1].(type) {
	case *Return:
		return true
	case *Block:
		return terminates(s.Body)
	case *If:
		return terminates(s.Then) && terminates(s.Else)
	case *Loop:
		if s.Cond != nil {
			return false
		}
		hasBreak := false
		var scan func([]Stmt, int)
		scan = func(list []Stmt, depth int) {
			for _, st := range list {
				switch st := st.(type) {
				case *Branch:
					if st.Break && depth == 0 {
						hasBreak = true
					}
				case *If:
					scan(st.Then, depth)
					scan(st.Else, depth)
				case *Block:
					scan(st.Body, depth)
				case *Loop:
					scan(st.Body, depth+1)
				}
			}
		}
		scan(s.Body, 0)
		return !hasBreak
	}
	return false
}

// Statements.

func (l *fn) block(list []syntax.Stmt) []Stmt {
	l.depth++
	defer func() { l.depth-- }()
	var out []Stmt
	for _, s := range list {
		out = append(out, l.stmt(s)...)
	}
	return out
}

func (l *fn) stmt(s syntax.Stmt) []Stmt {
	c := l.c
	switch s := s.(type) {
	case nil, *syntax.EmptyStmt:
		return nil
	case *syntax.DeclStmt:
		var out []Stmt
		for _, d := range s.DeclList {
			vd, ok := d.(*syntax.VarDecl)
			if !ok {
				continue // constants are folded; local types need no code
			}
			values := syntax.UnpackListExpr(vd.Values)
			var inits []Expr
			if len(values) == 1 && len(vd.NameList) > 1 {
				var pre []Stmt
				pre, inits = l.results(values[0], len(vd.NameList))
				if inits == nil {
					continue
				}
				out = append(out, pre...)
			} else {
				for _, v := range values {
					inits = append(inits, l.expr(v))
				}
			}
			for i, n := range vd.NameList {
				obj, _ := c.info.Defs[n].(*types2.Var)
				if obj == nil {
					continue
				}
				if _, name := gpuNamed(obj.Type()); name == "Shared" && len(values) > 0 {
					c.errorf(n.Pos(), "gpu.Shared variable %s cannot have an initializer; its invocations write it", obj.Name())
					continue
				}
				var init Expr
				if inits != nil {
					init = inits[i]
				}
				out = append(out, l.declare(n.Pos(), obj, init, true)...)
			}
		}
		return out
	case *syntax.AssignStmt:
		return l.assign(s)
	case *syntax.ExprStmt:
		call, ok := syntax.Unparen(s.X).(*syntax.CallExpr)
		if !ok {
			c.errorf(s.Pos(), "only calls can be used as statements")
			return nil
		}
		e := l.expr(call)
		if e == nil {
			return nil
		}
		return []Stmt{&ExprStmt{X: e}}
	case *syntax.BlockStmt:
		return []Stmt{&Block{Body: l.block(s.List)}}
	case *syntax.IfStmt:
		var out []Stmt
		if s.Init != nil {
			out = append(out, l.stmt(s.Init)...)
		}
		is := &If{Cond: l.cond(s.Cond), Then: l.block(s.Then.List)}
		c.pos[is] = s.Pos()
		if s.Else != nil {
			is.Else = l.stmt(s.Else)
		}
		out = append(out, is)
		if s.Init != nil {
			return []Stmt{&Block{Body: out}}
		}
		return out
	case *syntax.ForStmt:
		return l.forStmt(s, "")
	case *syntax.BranchStmt:
		switch s.Tok {
		case syntax.Break, syntax.Continue:
			if t := l.jumpTarget(s); t != nil {
				return []Stmt{&jump{to: t, brk: s.Tok == syntax.Break}}
			}
			return nil
		}
		c.errorf(s.Pos(), "%s is not supported in GPU code", s.Tok)
		return nil
	case *syntax.ReturnStmt:
		return l.returnStmt(s)
	case *syntax.CallStmt:
		if s.Tok == syntax.Go {
			c.errorf(s.Pos(), "goroutines are not supported in GPU code")
		} else {
			c.errorf(s.Pos(), "defer is not supported in GPU code")
		}
		return nil
	case *syntax.SendStmt:
		c.errorf(s.Pos(), "channels are not supported in GPU code")
		return nil
	case *syntax.SelectStmt:
		c.errorf(s.Pos(), "select is not supported in GPU code")
		return nil
	case *syntax.SwitchStmt:
		return l.switchStmt(s, "")
	case *syntax.LabeledStmt:
		switch t := s.Stmt.(type) {
		case *syntax.ForStmt:
			return l.forStmt(t, s.Label.Value)
		case *syntax.SwitchStmt:
			return l.switchStmt(t, s.Label.Value)
		}
		c.errorf(s.Pos(), "GPU code can only label for and switch statements")
		return nil
	}
	c.errorf(s.Pos(), "this statement is not supported in GPU code")
	return nil
}

// declare declares the local variable obj, in a var declaration when
// isVar is set and with := otherwise.
func (l *fn) declare(pos syntax.Pos, obj *types2.Var, init Expr, isVar bool) []Stmt {
	if obj.Name() == "_" {
		if call := sideEffect(init); call != nil {
			return []Stmt{&ExprStmt{X: call}}
		}
		return nil
	}
	if n, name := gpuNamed(obj.Type()); name == "Shared" {
		return l.declareShared(pos, obj, n, isVar)
	}
	t := l.c.posType(pos, obj.Type())
	if t == nil {
		return nil
	}
	if !t.IsValue() {
		l.c.errorf(pos, "a %s can only be used as a GPU function's parameter, not held in a variable", types2.TypeString(obj.Type(), func(p *types2.Package) string { return p.Name() }))
		return nil
	}
	v := l.newVar(obj.Name(), t)
	l.vars[obj] = v
	return []Stmt{&Decl{V: v, Init: init}}
}

// declareShared declares obj, a variable of type n, a gpu.Shared, which
// stmt has checked has no initializer. It lowers to a variable of the
// type n holds, which the backends declare in workgroup memory, and the
// variable can only be used through its V field (see selector).
func (l *fn) declareShared(pos syntax.Pos, obj *types2.Var, n *types2.Named, isVar bool) []Stmt {
	c := l.c
	if !isVar || l.f != l.entry || l.entry.Stage != Kernel || l.depth != 1 {
		c.errorf(pos, "%s", sharedOnly)
		return nil
	}
	elem := n.TypeArgs().At(0)
	t, why := c.typeOf(elem)
	if t == nil {
		c.errorf(pos, "gpu.Shared variable %s: %s", obj.Name(), why)
		return nil
	}
	if !t.IsValue() {
		c.errorf(pos, "gpu.Shared variable %s cannot hold a %s", obj.Name(), types2.TypeString(elem, func(p *types2.Package) string { return p.Name() }))
		return nil
	}
	total, _ := layout(t)
	for _, v := range l.entry.Shared {
		size, _ := layout(v.Type)
		total += size
	}
	if total > maxShared {
		c.errorf(pos, "gpu.Shared variable %s makes kernel %s use %d bytes of workgroup memory; the limit is %d", obj.Name(), l.entry.GoName, total, maxShared)
		return nil
	}
	v := &Var{Name: c.uniqueName("fgo_shared_" + sanitize(obj.Name())), Type: t, Shared: true}
	l.shared[obj] = v
	l.entry.Shared = append(l.entry.Shared, v)
	return nil
}

func sideEffect(e Expr) Expr {
	switch e := e.(type) {
	case *Call:
		return e
	case *Intrinsic:
		if e.Name == "AtomicAdd" || e.Name == "Barrier" || e.Name == "Discard" {
			return e
		}
	}
	return nil
}

func (l *fn) assign(s *syntax.AssignStmt) []Stmt {
	c := l.c
	if s.Rhs == nil { // x++, x--
		lhs := l.lvalue(s.Lhs)
		if lhs == nil {
			return nil
		}
		one := &Const{T: lhs.Type(), Val: constant.MakeInt64(1)}
		return []Stmt{&Assign{LHS: lhs, RHS: &Binary{Op: s.Op, X: lhs, Y: one, T: lhs.Type()}}}
	}
	if s.Op != 0 && s.Op != syntax.Def { // x op= y
		lhs := l.lvalue(s.Lhs)
		rhs := l.expr(s.Rhs)
		if lhs == nil || rhs == nil {
			return nil
		}
		return []Stmt{&Assign{LHS: lhs, RHS: l.binary(s.Pos(), s.Op, lhs, rhs, lhs.Type())}}
	}
	lhsList := syntax.UnpackListExpr(s.Lhs)
	rhsList := syntax.UnpackListExpr(s.Rhs)
	var rhs []Expr
	var out []Stmt
	if len(lhsList) > 1 && len(rhsList) == 1 {
		// a, b = f(): results holds f's results in a variable.
		out, rhs = l.results(rhsList[0], len(lhsList))
		if rhs == nil {
			return nil
		}
	} else {
		for _, r := range rhsList {
			rhs = append(rhs, l.expr(r))
		}
	}
	if len(lhsList) > 1 && len(rhsList) > 1 {
		// Evaluate every right-hand side first.
		for i, r := range rhs {
			if r == nil {
				return nil
			}
			tmp := l.newVar("tmp", r.Type())
			out = append(out, &Decl{V: tmp, Init: r})
			rhs[i] = &Ref{V: tmp}
		}
	}
	for i, x := range lhsList {
		if rhs[i] == nil {
			continue
		}
		if n, ok := x.(*syntax.Name); ok {
			if n.Value == "_" {
				if call := sideEffect(rhs[i]); call != nil {
					out = append(out, &ExprStmt{X: call})
				}
				continue
			}
			if s.Op == syntax.Def {
				if obj, _ := c.info.Defs[n].(*types2.Var); obj != nil {
					out = append(out, l.declare(n.Pos(), obj, rhs[i], false)...)
					continue
				}
			}
		}
		lhs := l.lvalue(x)
		if lhs == nil {
			continue
		}
		out = append(out, &Assign{LHS: lhs, RHS: rhs[i]})
	}
	return out
}

func (l *fn) forStmt(s *syntax.ForStmt, label string) []Stmt {
	c := l.c
	var out []Stmt
	loop := &Loop{}
	c.pos[loop] = s.Pos()
	loop.target = &jumpTarget{label: label, loop: loop, loops: l.loops + 1, pos: s.Pos(), what: "for loop"}
	if rc, ok := s.Init.(*syntax.RangeClause); ok {
		xt := c.concrete(rc.X.GetTypeInfo().Type)
		if b, ok := types2.Unalias(xt).Underlying().(*types2.Basic); !ok || b.Info()&types2.IsInteger == 0 {
			c.errorf(rc.X.Pos(), "GPU code can only range over integers")
			return nil
		}
		n := l.expr(rc.X)
		if n == nil {
			return nil
		}
		var iv *Var
		if name, ok := rc.Lhs.(*syntax.Name); ok && rc.Def && name.Value != "_" {
			obj, _ := c.info.Defs[name].(*types2.Var)
			if obj != nil {
				t := c.posType(name.Pos(), obj.Type())
				if t == nil {
					return nil
				}
				iv = l.newVar(obj.Name(), t)
				l.vars[obj] = iv
			}
		} else if rc.Lhs != nil && !rc.Def {
			c.errorf(rc.Pos(), "range loops in GPU code must declare their variable with :=")
			return nil
		}
		if iv == nil {
			iv = l.newVar("i", n.Type())
		}
		limit := l.newVar("n", n.Type())
		out = append(out, &Decl{V: limit, Init: n}, &Decl{V: iv, Init: &Const{T: iv.Type, Val: constant.MakeInt64(0)}})
		loop.Cond = &Binary{Op: syntax.Lss, X: &Ref{V: iv}, Y: &Ref{V: limit}, T: tBool}
		loop.Post = []Stmt{&Assign{LHS: &Ref{V: iv}, RHS: &Binary{Op: syntax.Add, X: &Ref{V: iv}, Y: &Const{T: iv.Type, Val: constant.MakeInt64(1)}, T: iv.Type}}}
	} else {
		if s.Init != nil {
			out = append(out, l.stmt(s.Init)...)
		}
		if s.Cond != nil {
			loop.Cond = l.cond(s.Cond)
		}
		if s.Post != nil {
			loop.Post = l.stmt(s.Post)
			for _, p := range loop.Post {
				if _, ok := p.(*Assign); !ok {
					c.errorf(s.Post.Pos(), "this for loop post statement is not supported in GPU code")
				}
			}
		}
	}
	l.loops++
	l.targets = append(l.targets, loop.target)
	loop.Body = l.block(s.Body.List)
	l.targets = l.targets[:len(l.targets)-1]
	l.loops--
	out = append(out, loop)
	return []Stmt{&Block{Body: out}}
}

func (l *fn) cond(x syntax.Expr) Expr {
	e := l.expr(x)
	if e != nil && e.Type().Kind != KBool {
		l.c.errorf(x.Pos(), "condition must be a bool")
		return nil
	}
	return e
}

// Expressions.

// expr lowers x. It returns nil after reporting an error.
func (l *fn) expr(x syntax.Expr) Expr {
	c := l.c
	tv := x.GetTypeInfo()
	if tv.Value != nil {
		t := c.posType(x.Pos(), tv.Type)
		if t == nil {
			return nil
		}
		if !t.IsScalar() {
			c.errorf(x.Pos(), "constant of type %s is not supported in GPU code", types2.TypeString(tv.Type, nil))
			return nil
		}
		return &Const{T: t, Val: tv.Value}
	}
	switch x := x.(type) {
	case *syntax.ParenExpr:
		return l.expr(x.X)
	case *syntax.Name:
		return l.name(x)
	case *syntax.SelectorExpr:
		return l.selector(x)
	case *syntax.Operation:
		return l.operation(x)
	case *syntax.CallExpr:
		return l.call(x)
	case *syntax.IndexExpr:
		return l.index(x)
	case *syntax.CompositeLit:
		return l.composite(x)
	case *syntax.FuncLit:
		c.errorf(x.Pos(), "closures are not supported in GPU code")
	case *syntax.SliceExpr:
		c.errorf(x.Pos(), "slicing is not supported in GPU code")
	case *syntax.AssertExpr, *syntax.TypeSwitchGuard:
		c.errorf(x.Pos(), "interfaces are not supported in GPU code")
	default:
		c.errorf(x.Pos(), "this expression is not supported in GPU code")
	}
	return nil
}

func (l *fn) name(x *syntax.Name) Expr {
	c := l.c
	obj := c.info.Uses[x]
	switch obj := obj.(type) {
	case *types2.Var:
		if v := l.vars[obj]; v != nil {
			return &Ref{V: v}
		}
		if l.shared[obj] != nil {
			c.errorf(x.Pos(), "gpu.Shared variable %s can only be used through its V field", obj.Name())
			return nil
		}
		if obj.Parent() == obj.Pkg().Scope() {
			c.errorf(x.Pos(), "package variable %s cannot be used in GPU code", obj.Name())
			return nil
		}
		// A local variable whose declaration was already reported.
	case *types2.Func:
		c.errorf(x.Pos(), "func values are not supported in GPU code")
	case *types2.Nil:
		c.errorf(x.Pos(), "pointers are not supported in GPU code")
	default:
		c.errorf(x.Pos(), "%s cannot be used in GPU code", x.Value)
	}
	return nil
}

var builtinVars = map[string]bool{
	"GlobalInvocationID": true,
	"LocalInvocationID":  true,
	"WorkgroupID":        true,
	"VertexIndex":        true,
	"InstanceIndex":      true,
	"FragCoord":          true,
	"FrontFacing":        true,
}

var builtinStage = map[string]Stage{
	"GlobalInvocationID": Kernel,
	"LocalInvocationID":  Kernel,
	"WorkgroupID":        Kernel,
	"VertexIndex":        Vertex,
	"InstanceIndex":      Vertex,
	"FragCoord":          Fragment,
	"FrontFacing":        Fragment,
}

func (l *fn) selector(x *syntax.SelectorExpr) Expr {
	c := l.c
	// v.V, for a gpu.Shared variable v, is the shared value itself.
	if n, ok := syntax.Unparen(x.X).(*syntax.Name); ok {
		if obj, ok := c.info.Uses[n].(*types2.Var); ok && l.shared[obj] != nil {
			if _, ok := c.info.Selections[x]; ok && x.Sel.Value == "V" {
				return &Ref{V: l.shared[obj]}
			}
		}
	}
	if sel, ok := c.info.Selections[x]; ok {
		switch sel.Kind() {
		case types2.FieldVal:
			e := l.expr(x.X)
			if e == nil {
				return nil
			}
			t := types2.Unalias(x.X.GetTypeInfo().Type)
			for _, i := range sel.Index() {
				et := e.Type()
				switch et.Kind {
				case KVec:
					e = &FieldOf{X: e, I: i, T: et.Elem}
				case KStruct:
					e = &FieldOf{X: e, I: i, T: et.Fields[i].Type}
				case KMat:
					c.errorf(x.Pos(), "a gpu.Mat%d's Cols can only be indexed in GPU code", et.N)
					return nil
				default:
					c.errorf(x.Pos(), "selecting a field of %s is not supported in GPU code", types2.TypeString(t, nil))
					return nil
				}
			}
			return e
		case types2.MethodVal, types2.MethodExpr:
			c.errorf(x.Pos(), "method values are not supported in GPU code")
			return nil
		}
	}
	// A qualified identifier.
	obj := c.info.Uses[x.Sel]
	if obj == nil || obj.Pkg() == nil {
		c.errorf(x.Pos(), "this expression is not supported in GPU code")
		return nil
	}
	if obj.Pkg().Path() == GPUPkg {
		if _, ok := obj.(*types2.Var); ok && builtinVars[obj.Name()] {
			name := obj.Name()
			if l.f != l.entry {
				c.errorf(x.Pos(), "gpu.%s can only be read in the GPU entry point itself; pass it to %s", name, l.f.GoName)
				return nil
			}
			if st := builtinStage[name]; st != l.entry.Stage {
				c.errorf(x.Pos(), "gpu.%s is only available in a %s", name, st)
				return nil
			}
			t := c.posType(x.Pos(), obj.Type())
			if t == nil {
				return nil
			}
			l.entry.Builtins[name] = true
			return &Builtin{Name: name, T: t}
		}
	}
	switch obj.(type) {
	case *types2.Var:
		c.errorf(x.Pos(), "package variable %s.%s cannot be used in GPU code", obj.Pkg().Name(), obj.Name())
	case *types2.Func:
		c.errorf(x.Pos(), "func values are not supported in GPU code")
	default:
		c.errorf(x.Pos(), "%s.%s cannot be used in GPU code", obj.Pkg().Name(), obj.Name())
	}
	return nil
}

func (l *fn) operation(x *syntax.Operation) Expr {
	c := l.c
	t := x.GetTypeInfo().Type
	if x.Y == nil {
		switch x.Op {
		case syntax.And:
			if _, ok := syntax.Unparen(x.X).(*syntax.CompositeLit); ok {
				c.errorf(x.Pos(), "allocation is not supported in GPU code")
			} else {
				c.errorf(x.Pos(), "taking addresses is not supported in GPU code")
			}
			return nil
		case syntax.Mul:
			c.errorf(x.Pos(), "pointers are not supported in GPU code")
			return nil
		case syntax.Recv:
			c.errorf(x.Pos(), "channels are not supported in GPU code")
			return nil
		}
		e := l.expr(x.X)
		if e == nil {
			return nil
		}
		switch x.Op {
		case syntax.Add:
			return e
		case syntax.Sub:
			if !e.Type().IsNumeric() && e.Type().Kind != KVec {
				break
			}
			return &Unary{Op: syntax.Sub, X: e}
		case syntax.Not:
			return &Unary{Op: syntax.Not, X: e}
		case syntax.Xor:
			if k := e.Type().Scalar().Kind; (k == KInt || k == KUint) && e.Type().Kind != KMat {
				return &Unary{Op: syntax.Xor, X: e}
			}
		}
		c.errorf(x.Pos(), "operator %s on %s is not supported in GPU code", x.Op, types2.TypeString(t, nil))
		return nil
	}
	a := l.expr(x.X)
	b := l.expr(x.Y)
	if a == nil || b == nil {
		return nil
	}
	rt := c.posType(x.Pos(), t)
	if rt == nil {
		return nil
	}
	return l.binary(x.Pos(), x.Op, a, b, rt)
}

func (l *fn) binary(pos syntax.Pos, op syntax.Operator, a, b Expr, rt *Type) Expr {
	c := l.c
	at := a.Type()
	if vecOperand(at) || vecOperand(b.Type()) {
		if e := l.vecBinary(op, a, b, rt); e != nil {
			return e
		}
	}
	switch op {
	case syntax.OrOr, syntax.AndAnd:
		e := &Binary{Op: op, X: a, Y: b, T: tBool}
		c.pos[e] = pos
		return e
	case syntax.Eql, syntax.Neq:
		if !at.IsScalar() {
			c.errorf(pos, "comparing %s values is not supported in GPU code; compare their components", at.Kind)
			return nil
		}
		return &Binary{Op: op, X: a, Y: b, T: tBool}
	case syntax.Lss, syntax.Leq, syntax.Gtr, syntax.Geq:
		if !at.IsNumeric() {
			c.errorf(pos, "operator %s on %s is not supported in GPU code", op, at.Kind)
			return nil
		}
		return &Binary{Op: op, X: a, Y: b, T: tBool}
	case syntax.Shl, syntax.Shr:
		if at.Kind != KInt && at.Kind != KUint {
			break
		}
		if b.Type() != at {
			b = &Conv{T: at, X: b}
		}
		return &Binary{Op: op, X: a, Y: b, T: at}
	case syntax.Add, syntax.Sub, syntax.Mul, syntax.Div:
		if !at.IsNumeric() {
			c.errorf(pos, "operator %s on %s is not supported in GPU code; use the Vec and Mat methods", op, at.Kind)
			return nil
		}
		return &Binary{Op: op, X: a, Y: b, T: rt}
	case syntax.Rem, syntax.And, syntax.Or, syntax.Xor, syntax.AndNot:
		if at.Kind != KInt && at.Kind != KUint {
			break
		}
		return &Binary{Op: op, X: a, Y: b, T: rt}
	}
	c.errorf(pos, "operator %s on %s is not supported in GPU code", op, at.Kind)
	return nil
}

func vecOperand(t *Type) bool { return t.Kind == KVec || t.Kind == KMat }

// vecBinary lowers an operator with a vector or matrix operand, which the
// type checker has already checked (see types2/forgo_gpuvec.go): the
// vector operators of the shading languages, with a number operand
// splatted to a vector, and the matrix products. It returns nil for
// operators it leaves to binary, such as comparisons.
func (l *fn) vecBinary(op syntax.Operator, a, b Expr, rt *Type) Expr {
	at, bt := a.Type(), b.Type()
	switch op {
	case syntax.Eql, syntax.Neq, syntax.OrOr, syntax.AndAnd, syntax.Lss, syntax.Leq, syntax.Gtr, syntax.Geq:
		return nil
	}
	if at.Kind == KMat {
		if bt.Kind == KMat {
			return &Intrinsic{Name: "Mat.Mul", Args: []Expr{a, b}, T: rt}
		}
		return &Intrinsic{Name: "Mat.MulVec", Args: []Expr{a, b}, T: rt}
	}
	if at.Kind != KVec || rt.Kind != KVec {
		if bt.Kind != KVec || rt.Kind != KVec {
			return nil
		}
		a = &Intrinsic{Name: "Splat", Args: []Expr{a}, T: rt}
	} else if bt.Kind != KVec {
		if b.Type() != at.Elem {
			b = &Conv{T: at.Elem, X: b} // a shift count of another integer type
		}
		b = &Intrinsic{Name: "Splat", Args: []Expr{b}, T: rt}
	} else if bt != at {
		b = &Conv{T: at, X: b}
	}
	return &Binary{Op: op, X: a, Y: b, T: rt}
}

// swizzleParts returns the components a swizzle method such as ZYX
// reads, or nil when name is not one.
func swizzleParts(name string, n int) []int {
	if len(name) < 2 || len(name) > 4 {
		return nil
	}
	var parts []int
	for _, r := range name {
		i := strings.IndexRune("XYZW", r)
		if i < 0 || i >= n {
			return nil
		}
		parts = append(parts, i)
	}
	return parts
}

func (l *fn) index(x *syntax.IndexExpr) Expr {
	c := l.c
	// m.Cols[i] indexes a matrix's columns.
	if sel, ok := syntax.Unparen(x.X).(*syntax.SelectorExpr); ok && sel.Sel.Value == "Cols" {
		if n, name := gpuNamed(c.concrete(sel.X.GetTypeInfo().Type)); n != nil && (name == "Mat2" || name == "Mat3" || name == "Mat4") {
			m := l.expr(sel.X)
			i := l.expr(x.Index)
			if m == nil || i == nil {
				return nil
			}
			return &Index{X: m, I: l.indexValue(i), T: m.Type().Elem}
		}
	}
	if _, ok := c.info.Instances[nameOf(x.X)]; ok {
		c.errorf(x.Pos(), "generic functions are not supported in GPU code")
		return nil
	}
	xe := l.expr(x.X)
	i := l.expr(x.Index)
	if xe == nil || i == nil {
		return nil
	}
	switch xt := xe.Type(); xt.Kind {
	case KArray:
		return &Index{X: xe, I: l.indexValue(i), T: xt.Elem}
	case KBuffer:
		return &Index{X: xe, I: l.indexValue(i), T: xt.Elem}
	}
	c.errorf(x.Pos(), "indexing %s is not supported in GPU code", xe.Type().Kind)
	return nil
}

// indexValue converts an index to uint32.
func (l *fn) indexValue(i Expr) Expr {
	if i.Type() == tUint {
		return i
	}
	if k, ok := i.(*Const); ok {
		return &Const{T: tUint, Val: k.Val}
	}
	return &Conv{T: tUint, X: i}
}

func nameOf(x syntax.Expr) *syntax.Name {
	switch x := syntax.Unparen(x).(type) {
	case *syntax.Name:
		return x
	case *syntax.SelectorExpr:
		return x.Sel
	}
	return nil
}

func (l *fn) composite(x *syntax.CompositeLit) Expr {
	c := l.c
	gt := c.concrete(x.GetTypeInfo().Type)
	t := c.posType(x.Pos(), gt)
	if t == nil {
		return nil
	}
	n := 0
	switch t.Kind {
	case KVec:
		n = t.N
	case KMat:
		return l.matLiteral(x, t)
	case KArray:
		n = t.N
	case KStruct:
		n = len(t.Fields)
	default:
		c.errorf(x.Pos(), "composite literals of %s are not supported in GPU code", types2.TypeString(gt, nil))
		return nil
	}
	elemType := func(i int) *Type {
		switch t.Kind {
		case KVec:
			return t.Elem
		case KArray:
			return t.Elem
		}
		return t.Fields[i].Type
	}
	elems := make([]Expr, n)
	pos := 0
	for _, el := range x.ElemList {
		v := el
		if kv, ok := el.(*syntax.KeyValueExpr); ok {
			v = kv.Value
			switch t.Kind {
			case KArray:
				kt := kv.Key.GetTypeInfo()
				if kt.Value == nil {
					c.errorf(kv.Key.Pos(), "array literal index must be constant")
					return nil
				}
				k, _ := constant.Int64Val(kt.Value)
				pos = int(k)
			default:
				name, _ := kv.Key.(*syntax.Name)
				if name == nil {
					return nil
				}
				pos = fieldIndex(types2.Unalias(gt).Underlying().(*types2.Struct), name.Value)
			}
		}
		if pos < 0 || pos >= n {
			return nil
		}
		e := l.expr(v)
		if e == nil {
			return nil
		}
		elems[pos] = e
		pos++
	}
	for i, e := range elems {
		if e == nil {
			elems[i] = &Zero{T: elemType(i)}
		}
	}
	return &Composite{T: t, Elems: elems}
}

func fieldIndex(st *types2.Struct, name string) int {
	for i := 0; i < st.NumFields(); i++ {
		if st.Field(i).Name() == name {
			return i
		}
	}
	return -1
}

func (l *fn) matLiteral(x *syntax.CompositeLit, t *Type) Expr {
	c := l.c
	cols := make([]Expr, t.N)
	for i := range cols {
		cols[i] = &Zero{T: t.Elem}
	}
	for _, el := range x.ElemList {
		v := el
		if kv, ok := el.(*syntax.KeyValueExpr); ok {
			v = kv.Value
		}
		arr, ok := syntax.Unparen(v).(*syntax.CompositeLit)
		if !ok {
			e := l.expr(v)
			if e == nil {
				return nil
			}
			c.errorf(v.Pos(), "a gpu.Mat%[1]d literal in GPU code must list its columns: gpu.Mat%[1]d{Cols: [%[1]d]gpu.Vec%[1]d[float32]{...}}", t.N)
			return nil
		}
		a := l.composite(arr)
		if a == nil {
			return nil
		}
		ca, ok := a.(*Composite)
		if !ok {
			return nil
		}
		cols = ca.Elems
	}
	return &Composite{T: t, Elems: cols}
}

var stageNoun = map[Stage]string{Kernel: "kernel", Vertex: "vertex shader", Fragment: "fragment shader"}

// fragmentOnly holds the intrinsics only fragment shaders can call.
var fragmentOnly = map[string]bool{"Discard": true, "Dpdx": true, "Dpdy": true, "Fwidth": true}

// intrinsics maps gpu package functions and Vec and Mat methods to their
// number of arguments (counting the receiver). Each backend implements
// every name in this one table.
var intrinsics = map[string]int{
	"Sqrt": 1, "InverseSqrt": 1, "Abs": 1, "Floor": 1, "Ceil": 1, "Trunc": 1, "Round": 1,
	"Fract": 1, "Sign": 1, "Sin": 1, "Cos": 1, "Tan": 1, "Asin": 1, "Acos": 1, "Atan": 1,
	"Sinh": 1, "Cosh": 1, "Tanh": 1, "Exp": 1, "Exp2": 1, "Log": 1, "Log2": 1,
	"Atan2": 2, "Pow": 2, "Mod": 2, "Step": 2, "Min": 2, "Max": 2,
	"Clamp": 3, "Mix": 3, "Smoothstep": 3,
	"Length": 1, "Normalize": 1, "Cross": 2, "Distance": 2, "Reflect": 2,
	"Float32bits": 1, "Float32frombits": 1,
	"AtomicAdd": 3, "Barrier": 0, "Sample": 3,
	"SampleLevel": 4, "SampleGrad": 5, "Load": 3, "TextureSize": 2,
	"Discard": 0, "Dpdx": 1, "Dpdy": 1, "Fwidth": 1,
	// reads of the other texture types; see texReads
	"Tex.Sample": -1, "Tex.SampleLevel": -1, "Tex.Load": -1, "Tex.Dimensions": 2, "Tex.Layers": 1,
	"Tex.SampleCompare": 4, "Tex.SampleCompareLevel": 4,
	// methods
	"Vec.Add": 2, "Vec.Sub": 2, "Vec.Mul": 2, "Vec.Div": 2, "Vec.Scale": 2, "Vec.Dot": 2,
	"Mat.MulVec": 2, "Mat.Mul": 2,
	"Transpose": 1, "Determinant": 1, "Inverse": 1,
	// conversions and splats, lowered to Conv and to the Splat intrinsic
	"Convert2": 1, "Convert3": 1, "Convert4": 1, "Splat2": 1, "Splat3": 1, "Splat4": 1,
}

func (l *fn) call(x *syntax.CallExpr) Expr {
	c := l.c
	ftv := x.Fun.GetTypeInfo()
	if ftv.IsType() {
		return l.conversion(x)
	}
	if x.HasDots {
		c.errorf(x.Pos(), "variadic calls are not supported in GPU code")
		return nil
	}
	fun := syntax.Unparen(x.Fun)
	if ix, ok := fun.(*syntax.IndexExpr); ok {
		fun = ix.X // explicit instantiation: gpu.Min[float32](...)
	}
	if ftv.IsBuiltin() {
		return l.builtinCall(x, fun)
	}
	var obj types2.Object
	var recv syntax.Expr
	switch f := fun.(type) {
	case *syntax.Name:
		obj = c.info.Uses[f]
	case *syntax.SelectorExpr:
		if sel, ok := c.info.Selections[f]; ok {
			if sel.Kind() != types2.MethodVal {
				c.errorf(x.Pos(), "calling func values is not supported in GPU code")
				return nil
			}
			obj = sel.Obj()
			recv = f.X
		} else {
			obj = c.info.Uses[f.Sel]
		}
	}
	fobj, _ := obj.(*types2.Func)
	if fobj == nil {
		c.errorf(x.Pos(), "calling func values is not supported in GPU code")
		return nil
	}
	var args []Expr
	if recv != nil {
		if r := l.expr(recv); r != nil {
			args = append(args, r)
		} else {
			return nil
		}
	}
	for _, a := range x.ArgList {
		if _, ok := a.GetTypeInfo().Type.(*types2.Tuple); ok {
			c.errorf(a.Pos(), "GPU code cannot pass the results of a call with several results as arguments; assign them to variables first")
			return nil
		}
		e := l.expr(a)
		if e == nil {
			return nil
		}
		args = append(args, e)
	}
	rt := x.GetTypeInfo().Type
	if fobj.Pkg() != nil && fobj.Pkg().Path() == GPUPkg {
		name := fobj.Name()
		if recv != nil {
			if n, tn := gpuNamed(derefRecv(c.concrete(recv.GetTypeInfo().Type))); n != nil {
				switch tn {
				case "Vec2", "Vec3", "Vec4":
					name = "Vec." + name
				case "Mat2", "Mat3", "Mat4":
					name = "Mat." + name
				default:
					name = tn + "." + name
				}
			}
		}
		if recv != nil && strings.HasPrefix(name, "Vec.") && len(args) == 1 {
			if parts := swizzleParts(fobj.Name(), args[0].Type().N); parts != nil {
				t := c.posType(x.Pos(), rt)
				if t == nil {
					return nil
				}
				return &Swizzle{X: args[0], Parts: parts, T: t}
			}
		}
		goName := name
		if canon, ok := texReads[name]; ok {
			name = canon
		}
		if _, ok := intrinsics[name]; !ok {
			c.errorf(x.Pos(), "gpu.%s cannot be called from GPU code", fobj.Name())
			return nil
		}
		if strings.HasPrefix(name, "Tex.") {
			e := l.texRead(x, name, goName, args, rt)
			if e != nil {
				c.pos[e] = x.Pos()
			}
			return e
		}
		e := l.intrinsic(x, name, args, rt)
		if e != nil {
			c.pos[e] = x.Pos()
		}
		return e
	}
	targs := l.typeArgs(fun, recv)
	if fobj.Pkg() != c.pkg {
		h := c.importedCall(x.Pos(), fobj, targs, l.entry)
		if h == nil {
			return nil
		}
		for _, a := range args {
			if isResource(a.Type()) {
				c.errorf(x.Pos(), "a %s cannot be passed to %s.%s, a function of another package", resourceTypeName(a.Type()), fobj.Pkg().Name(), fobj.Name())
				return nil
			}
		}
		if len(args) != len(h.Params) {
			return nil
		}
		call := &Call{Fn: h, Args: args}
		c.pos[call] = x.Pos()
		return call
	}
	// gpu.Buffer, gpu.Texture2D and gpu.Sampler arguments select the
	// helper's specialization rather than being passed; see helper.
	var res []*Var
	vals := args[:0:0]
	for _, a := range args {
		if !isResource(a.Type()) {
			vals = append(vals, a)
			continue
		}
		if !l.isResourceRef(a) {
			name := resourceTypeName(a.Type())
			c.errorf(x.Pos(), "a %s argument to %s must be a %s parameter", name, fobj.Name(), name)
			return nil
		}
		res = append(res, a.(*Ref).V)
	}
	h := c.helper(x.Pos(), fobj, targs, l.entry, res)
	if h == nil {
		return nil
	}
	if len(vals) != len(h.Params) {
		return nil
	}
	call := &Call{Fn: h, Args: vals}
	c.pos[call] = x.Pos()
	return call
}

// texReads maps the gpu package's reads of the texture types other than
// Texture2D, functions and methods, to their intrinsics. Each intrinsic
// takes the texture first, and the backends tell the texture types apart
// by its type.
var texReads = map[string]string{
	"SampleArray":        "Tex.Sample",
	"SampleCube":         "Tex.Sample",
	"Sample3D":           "Tex.Sample",
	"SampleCompare":      "Tex.SampleCompare",
	"SampleCompareLevel": "Tex.SampleCompareLevel",
}

func init() {
	for _, typ := range []string{"Texture2DArray", "TextureCube", "Texture3D", "DepthTexture2D"} {
		for _, m := range []string{"Sample", "SampleLevel", "Load", "Dimensions", "Layers", "SampleCompare", "SampleCompareLevel"} {
			texReads[typ+"."+m] = "Tex." + m
		}
	}
}

// texRead lowers a read of a texture other than a Texture2D: a call of
// the gpu function or Texture method goName, whose intrinsic is name.
func (l *fn) texRead(x *syntax.CallExpr, name, goName string, args []Expr, goResult types2.Type) Expr {
	c := l.c
	rt := c.posType(x.Pos(), goResult)
	if rt == nil {
		return nil
	}
	call := "gpu." + goName
	if i := strings.IndexByte(goName, '.'); i >= 0 {
		call = "the " + goName[:i] + " method " + goName[i+1:]
	}
	// The texture and sampler are the entry point's parameters, passed
	// down through helpers unchanged, which is all a texture or sampler
	// value can be in GPU code.
	for _, a := range args {
		if k := a.Type().Kind; (k == KTexture || k == KSampler) && !l.isResourceRef(a) {
			return nil
		}
	}
	tex := args[0].(*Ref).V.Res
	// texExpr returns the texture argument's syntax.
	texExpr := func() syntax.Expr {
		if sel, ok := syntax.Unparen(x.Fun).(*syntax.SelectorExpr); ok && strings.Contains(goName, ".") {
			return sel.X
		}
		return x.ArgList[0]
	}
	switch name {
	case "Tex.Sample", "Tex.SampleCompare":
		if l.entry.Stage != Fragment {
			c.errorf(x.Pos(), "%s is only available in a fragment shader; read an explicit level with SampleLevel or SampleCompareLevel instead", call)
			return nil
		}
	}
	if args[0].Type().Dim() == TexDepth2D {
		compare := name == "Tex.SampleCompare" || name == "Tex.SampleCompareLevel"
		switch {
		case name == "Tex.Dimensions":
		case compare && tex.Read, !compare && tex.Compare:
			c.errorf(x.Pos(), "%s: shader %s both compares and reads the depths of %s; OpenGL binds one kind of sampler to a texture, so pass the depth texture twice, as two parameters", call, l.entry.GoName, syntax.String(texExpr()))
			return nil
		case compare:
			tex.Compare = true
		default:
			tex.Read = true
			if name == "Tex.Sample" || name == "Tex.SampleLevel" {
				// WebGPU reads depths only through a non-filtering sampler.
				args[1].(*Ref).V.Res.Read = true
			}
		}
	}
	return &Intrinsic{Name: name, Args: args, T: rt}
}

// isResourceRef reports whether e names one of the entry point's
// resource parameters (passed down through helpers unchanged).
func (l *fn) isResourceRef(e Expr) bool {
	r, ok := e.(*Ref)
	if !ok || r.V.Res == nil {
		return false
	}
	switch r.V.Res.Kind {
	case RBuffer:
		return e.Type().Kind == KBuffer
	case RTexture:
		return e.Type().Kind == KTexture
	case RSampler:
		return e.Type().Kind == KSampler
	}
	return false
}

func resourceTypeName(t *Type) string {
	switch t.Kind {
	case KTexture:
		return "gpu." + [...]string{Tex2D: "Texture2D", Tex2DArray: "Texture2DArray", TexCube: "TextureCube", Tex3D: "Texture3D", TexDepth2D: "DepthTexture2D"}[t.Dim()]
	case KSampler:
		if t.N == 1 {
			return "gpu.ComparisonSampler"
		}
		return "gpu.Sampler"
	}
	return "gpu.Buffer"
}

func derefRecv(t types2.Type) types2.Type {
	if p, ok := types2.Unalias(t).(*types2.Pointer); ok {
		return p.Elem()
	}
	return t
}

// typeArgs returns the type arguments of a call of fun: those of a
// generic function, or of the generic type of a method's receiver recv.
func (l *fn) typeArgs(fun, recv syntax.Expr) []types2.Type {
	c := l.c
	var list *types2.TypeList
	if recv != nil {
		if n, ok := derefRecv(c.concrete(recv.GetTypeInfo().Type)).(*types2.Named); ok {
			list = n.TypeArgs()
		}
	} else {
		var id *syntax.Name
		switch f := fun.(type) {
		case *syntax.Name:
			id = f
		case *syntax.SelectorExpr:
			id = f.Sel
		}
		if inst, ok := c.info.Instances[id]; ok {
			list = inst.TypeArgs
		}
	}
	var targs []types2.Type
	for i := range list.Len() {
		targs = append(targs, c.concrete(list.At(i)))
	}
	return targs
}

// concrete returns t with the type arguments of the function being
// lowered in place of its type parameters.
func (c *compiler) concrete(t types2.Type) types2.Type {
	if len(c.subst) == 0 || t == nil {
		return t
	}
	switch u := types2.Unalias(t).(type) {
	case *types2.TypeParam:
		if s := c.subst[u]; s != nil {
			return s
		}
	case *types2.Named:
		targs := u.TypeArgs()
		if targs.Len() == 0 {
			break
		}
		args := make([]types2.Type, targs.Len())
		changed := false
		for i := range args {
			args[i] = c.concrete(targs.At(i))
			changed = changed || args[i] != targs.At(i)
		}
		if changed {
			if inst, err := types2.Instantiate(c.tctxt, u.Origin(), args, false); err == nil {
				return inst
			}
		}
	case *types2.Array:
		if e := c.concrete(u.Elem()); e != u.Elem() {
			return types2.NewArray(e, u.Len())
		}
	case *types2.Struct:
		var fields []*types2.Var
		var tags []string
		changed := false
		for i := range u.NumFields() {
			f := u.Field(i)
			ft := c.concrete(f.Type())
			changed = changed || ft != f.Type()
			fields = append(fields, types2.NewField(f.Pos(), f.Pkg(), f.Name(), ft, f.Embedded()))
			tags = append(tags, u.Tag(i))
		}
		if changed {
			return types2.NewStruct(fields, tags)
		}
	}
	return t
}

// typeArgsString returns the Go text of a list of type arguments.
func typeArgsString(targs []types2.Type) string {
	var parts []string
	for _, t := range targs {
		parts = append(parts, types2.TypeString(t, nil))
	}
	return strings.Join(parts, ",")
}

func (l *fn) intrinsic(x *syntax.CallExpr, name string, args []Expr, goResult types2.Type) Expr {
	c := l.c
	var rt *Type
	if tup, ok := goResult.(*types2.Tuple); !ok || tup.Len() > 0 {
		if rt = c.posType(x.Pos(), goResult); rt == nil {
			return nil
		}
	}
	switch name {
	case "Sample", "SampleLevel", "SampleGrad", "Load", "TextureSize":
		if name == "Sample" && l.entry.Stage != Fragment {
			if l.f != l.entry {
				what := "vertex shader"
				if l.entry.Stage == Kernel {
					what = "kernel"
				}
				c.errorf(x.Pos(), "gpu.Sample is only available in a fragment shader, but %s is called from the %s %s (use gpu.SampleLevel)", l.f.GoName, what, l.entry.GoName)
			} else {
				c.errorf(x.Pos(), "gpu.Sample is only available in a fragment shader (use gpu.SampleLevel)")
			}
			return nil
		}
		for _, a := range args {
			if (a.Type().Kind == KTexture || a.Type().Kind == KSampler) && !l.isResourceRef(a) {
				return nil
			}
		}
	case "Discard", "Dpdx", "Dpdy", "Fwidth":
		if l.entry.Stage != Fragment {
			c.errorf(x.Pos(), "gpu.%s is only available in a fragment shader", name)
			return nil
		}
	case "Barrier":
		if l.entry.Stage != Kernel {
			c.errorf(x.Pos(), "gpu.Barrier is only available in a kernel")
			return nil
		}
		l.entry.Barrier = true
	case "Convert2", "Convert3", "Convert4":
		if args[0].Type() == rt {
			return args[0]
		}
		return &Conv{T: rt, X: args[0]}
	case "Splat2", "Splat3", "Splat4":
		return &Intrinsic{Name: "Splat", Args: args, T: rt}
	case "AtomicAdd":
		if l.entry.Stage != Kernel {
			c.errorf(x.Pos(), "gpu.AtomicAdd is only available in a kernel")
			return nil
		}
		if r, ok := args[0].(*Ref); !ok || r.V.Res == nil {
			c.errorf(x.Pos(), "gpu.AtomicAdd needs a gpu.Buffer parameter of the kernel")
			return nil
		}
		args[1] = l.indexValue(args[1])
	}
	for _, a := range args {
		if a.Type().Kind == KBuffer && name != "AtomicAdd" {
			c.errorf(x.Pos(), "a gpu.Buffer cannot be passed to gpu.%s", name)
			return nil
		}
	}
	return &Intrinsic{Name: name, Args: args, T: rt}
}

func (l *fn) builtinCall(x *syntax.CallExpr, fun syntax.Expr) Expr {
	c := l.c
	name := ""
	if n, ok := fun.(*syntax.Name); ok {
		name = n.Value
	}
	switch name {
	case "len":
		e := l.expr(x.ArgList[0])
		if e == nil {
			return nil
		}
		if r, ok := e.(*Ref); ok && r.V.Res != nil && r.V.Res.Kind == RBuffer {
			return &Len{Buf: r.V}
		}
		c.errorf(x.Pos(), "len is only supported on gpu.Buffer parameters and arrays in GPU code")
		return nil
	case "min", "max":
		var args []Expr
		for _, a := range x.ArgList {
			e := l.expr(a)
			if e == nil {
				return nil
			}
			args = append(args, e)
		}
		rt := c.posType(x.Pos(), x.GetTypeInfo().Type)
		if rt == nil || !rt.IsNumeric() {
			return nil
		}
		iname := "Min"
		if name == "max" {
			iname = "Max"
		}
		e := args[0]
		for _, a := range args[1:] {
			e = &Intrinsic{Name: iname, Args: []Expr{e, a}, T: rt}
		}
		return e
	case "make", "new", "append":
		c.errorf(x.Pos(), "allocation (%s) is not supported in GPU code", name)
	case "panic", "print", "println":
		c.errorf(x.Pos(), "%s is not supported in GPU code", name)
	case "close":
		c.errorf(x.Pos(), "channels are not supported in GPU code")
	default:
		c.errorf(x.Pos(), "the built-in function %s is not supported in GPU code", name)
	}
	return nil
}

func (l *fn) conversion(x *syntax.CallExpr) Expr {
	c := l.c
	t := c.posType(x.Pos(), x.GetTypeInfo().Type)
	if t == nil || len(x.ArgList) != 1 {
		return nil
	}
	e := l.expr(x.ArgList[0])
	if e == nil {
		return nil
	}
	if e.Type() == t {
		return e
	}
	if t.IsScalar() && e.Type().IsScalar() && t.Kind != KBool && e.Type().Kind != KBool {
		return &Conv{T: t, X: e}
	}
	c.errorf(x.Pos(), "converting %s to %s is not supported in GPU code", e.Type().Kind, t.Kind)
	return nil
}

// lvalue lowers an assignment target.
func (l *fn) lvalue(x syntax.Expr) Expr {
	c := l.c
	switch y := syntax.Unparen(x).(type) {
	case *syntax.Name:
		e := l.name(y)
		if e == nil {
			return nil
		}
		if r := e.(*Ref); r.V.Res != nil {
			c.errorf(x.Pos(), "cannot assign to the %s parameter %s", r.V.Type.Kind, y.Value)
			return nil
		}
		return e
	case *syntax.SelectorExpr:
		if _, ok := c.info.Selections[y]; !ok {
			if obj := c.info.Uses[y.Sel]; obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == GPUPkg && builtinVars[obj.Name()] {
				c.errorf(x.Pos(), "gpu.%s is read-only", obj.Name())
				return nil
			}
		}
		e := l.selector(y)
		if e == nil {
			return nil
		}
		if b := builtinRoot(e); b != nil {
			c.errorf(x.Pos(), "gpu.%s is read-only", b.Name)
			return nil
		}
		if !l.assignable(e) {
			c.errorf(x.Pos(), "cannot assign to this in GPU code")
			return nil
		}
		return e
	case *syntax.IndexExpr:
		e := l.index(y)
		if e == nil {
			return nil
		}
		if !l.assignable(e) {
			c.errorf(x.Pos(), "cannot assign to this in GPU code")
			return nil
		}
		c.pos[e] = x.Pos() // for checkVertexStores
		return e
	case *syntax.Operation:
		if y.Op == syntax.Mul && y.Y == nil {
			c.errorf(x.Pos(), "pointers are not supported in GPU code")
			return nil
		}
	}
	c.errorf(x.Pos(), "cannot assign to this in GPU code")
	return nil
}

func builtinRoot(e Expr) *Builtin {
	for {
		switch x := e.(type) {
		case *Builtin:
			return x
		case *FieldOf:
			e = x.X
		default:
			return nil
		}
	}
}

func (l *fn) assignable(e Expr) bool {
	switch e := e.(type) {
	case *Ref:
		return e.V.Res == nil
	case *FieldOf:
		return l.assignable(e.X)
	case *Index:
		if r, ok := e.X.(*Ref); ok && r.V.Res != nil {
			return r.V.Res.Kind == RBuffer
		}
		return l.assignable(e.X)
	}
	return false
}

// describe encodes what gpu.Register needs to know about f.
func describe(f *Func, c *compiler) string {
	var b strings.Builder
	put := func(k, v string) {
		fmt.Fprintf(&b, "%s %d %s\n", k, len(v), v)
	}
	put("name", f.GoName)
	put("stage", f.Stage.String())
	put("entry", f.Name)
	if f.Stage == Kernel {
		put("workgroup", fmt.Sprintf("%d,%d,%d", f.Workgroup[0], f.Workgroup[1], f.Workgroup[2]))
	}
	if f.Barrier {
		put("barrier", "1")
	}
	if len(f.Shared) > 0 {
		put("shared", "1")
	}
	if f.Depth >= 0 {
		put("depth", "1")
	}
	if f.Stage == Kernel {
		var args []string
		var offs []int
		if f.Params_ != nil {
			offs = fieldOffsets(f.Params_.Type)
			size, _ := layout(f.Params_.Type)
			put("params", fmt.Sprintf("%d,%d", size, f.Params_.Binding))
		}
		inputs := map[*Var]*Input{}
		for _, in := range f.Inputs {
			inputs[in.Var] = in
		}
		slots := mslSlots(f)
		for _, v := range c.entryParams(f) {
			if r := v.Res; r != nil {
				switch r.Kind {
				case RTexture:
					args = append(args, fmt.Sprintf("t%d,%d", r.Binding, slots[r]))
				case RSampler:
					args = append(args, fmt.Sprintf("m%d,%d", r.Binding, slots[r]))
				default:
					args = append(args, fmt.Sprintf("b%d,%d", r.Binding, stride(r.Type)))
				}
				continue
			}
			in := inputs[v]
			if in == nil {
				args = append(args, "u")
				continue
			}
			segs := c.segments(c.goTypes[v], v.Type, 0, offs[in.Field], Std430, nil)
			var parts []string
			for _, s := range segs {
				parts = append(parts, fmt.Sprintf("%d/%d/%d", s[0], s[1], s[2]))
			}
			args = append(args, "u"+strings.Join(parts, ","))
		}
		put("args", strings.Join(args, ";"))
	} else {
		put("args", shaderArgs(f, c))
		put("layout", shaderLayout(f, c))
		put("bind", shaderBindings(f, c))
	}
	put("bindings", bindings(f))
	put("spirv", string(SPIRV(f)))
	put("msl", MSL(f))
	put("glsl", GLSL(f))
	if src, err := GLSLES(f); err != nil {
		put("glsles.err", err.Error())
	} else {
		put("glsles", src)
	}
	put("wgsl", WGSL(f))
	if f.Stage == Kernel {
		if usesTextures(f) {
			// Only some devices run kernels that take textures or
			// samplers; the CUDA device needs to know which texture
			// objects the PTX takes.
			put("textures", "1")
			put("ptxtex", PTXTextures(f))
		}
		put("opencl", OpenCL(f))
		put("ptx", PTX(f))
	}
	return b.String()
}

// usesTextures reports whether the entry point f takes a texture or a
// sampler.
func usesTextures(f *Func) bool {
	for _, r := range f.Resources {
		if r.Kind == RTexture || r.Kind == RSampler {
			return true
		}
	}
	return false
}

// shaderArgs encodes how host code binds each parameter of the shader
// f on Metal, separated by semicolons:
//
//	a<location>,<f|i|u>,<components>  a vertex attribute
//	c<slot>,<size>,<segment>...      a uniform block; segments are
//	                                  host offset/block offset/size
//	b<slot>,<stride>                  a buffer
//	t<slot>,<dim>                     a texture of TexDim dim
//	m<slot>,<kind>                    a sampler: kind 1 is a ComparisonSampler, 2 a
//	                                  Sampler that reads a DepthTexture2D, else 0
//	v                                 the fragment shader's varyings
func shaderArgs(f *Func, c *compiler) string {
	slots := mslSlots(f)
	inputs := map[*Var]*Input{}
	for _, in := range f.Inputs {
		inputs[in.Var] = in
	}
	var args []string
	for _, v := range c.entryParams(f) {
		if r := v.Res; r != nil {
			switch r.Kind {
			case RBuffer:
				args = append(args, fmt.Sprintf("b%d,%d", slots[r], stride(r.Type)))
			case RTexture:
				args = append(args, fmt.Sprintf("t%d,%d", slots[r], v.Type.Dim()))
			case RSampler:
				kind := v.Type.N
				if r.Read {
					kind = 2
				}
				args = append(args, fmt.Sprintf("m%d,%d", slots[r], kind))
			}
			continue
		}
		in := inputs[v]
		if in == nil {
			args = append(args, "")
			continue
		}
		switch in.Kind {
		case InAttribute:
			comps := 1
			if v.Type.Kind == KVec {
				comps = v.Type.N
			}
			kind := map[Kind]string{KFloat: "f", KInt: "i", KUint: "u"}[v.Type.Scalar().Kind]
			args = append(args, fmt.Sprintf("a%d,%s,%d", in.Location, kind, comps))
		case InUniform:
			size, _ := layoutOf(v.Type, in.Res.Rules())
			a := fmt.Sprintf("c%d,%d", slots[in.Res], size)
			for _, s := range c.segments(c.goTypes[v], v.Type, 0, 0, in.Res.Rules(), nil) {
				a += fmt.Sprintf(",%d/%d/%d", s[0], s[1], s[2])
			}
			args = append(args, a)
		case InVarying:
			args = append(args, "v")
		}
	}
	return strings.Join(args, ";")
}

// shaderLayout encodes, for the host package's Bindings, where each
// parameter of the shader f is bound, separated by semicolons. Each
// parameter is a record of |-separated fields:
//
//	a|name|location                   a vertex attribute
//	v|name                            the fragment shader's varyings
//	K|name|group|binding|glsl|msl|slot|size|fields|type
//
// where K is u for a uniform buffer, s for a uniform struct in a
// read-only storage buffer, b for a storage buffer, t for a texture and
// m for a sampler; group and binding are the SPIR-V and WGSL bind group
// and binding, glsl the GLSL binding, msl the Metal argument table
// index, slot the N of the GLSL ES names (see GLSLES); size is a
// uniform block's size or a buffer's element stride; fields are a uniform struct's fields (see fieldLayout), separated by
// commas; and type is the parameter's Go type.
func shaderLayout(f *Func, c *compiler) string {
	slots := mslSlots(f)
	inputs := map[*Var]*Input{}
	for _, in := range f.Inputs {
		inputs[in.Var] = in
	}
	var recs []string
	for i, v := range c.entryParams(f) {
		name := c.paramNames[f][i]
		r := v.Res
		if in := inputs[v]; in != nil {
			switch in.Kind {
			case InAttribute:
				recs = append(recs, fmt.Sprintf("a|%s|%d", name, in.Location))
				continue
			case InVarying:
				recs = append(recs, "v|"+name)
				continue
			case InUniform:
				r = in.Res
			}
		}
		if r == nil {
			recs = append(recs, "")
			continue
		}
		kind, size, fields := "", 0, ""
		switch r.Kind {
		case RUniform:
			kind = "u"
			if r.Large {
				kind = "s"
			}
			size, _ = layoutOf(r.Type, r.Rules())
			fields = strings.Join(c.fieldLayout(c.goTypes[v], r.Type, r.Rules(), 0, nil), ",")
		case RBuffer:
			kind, size = "b", stride(r.Type)
		case RTexture:
			kind = "t"
		case RSampler:
			kind = "m"
		}
		goType := strings.ReplaceAll(types2.TypeString(c.goTypes[v], func(p *types2.Package) string { return p.Name() }), ";", ",")
		recs = append(recs, fmt.Sprintf("%s|%s|%d|%d|%d|%d|%d|%d|%s|%s", kind, name, r.Group, r.Binding, glslBinding(f, r), slots[r], r.Slot, size, fields, goType))
	}
	return strings.Join(recs, ";")
}

// glslBinding returns the GLSL binding of the resource r of f: its
// binding, moved up by 8 in a fragment shader whose directive did not
// choose it, so that it does not collide with the vertex shader's.
func glslBinding(f *Func, r *Resource) int {
	if f.Stage == Fragment && !r.Explicit {
		return r.Binding + 8
	}
	return r.Binding
}

// shaderBindings lists, separated by semicolons, the SPIR-V and WGSL
// place of each parameter of the shader f that is a resource or a
// uniform block, as group.binding (its descriptor set or bind group and
// binding), followed by .s for a uniform struct too big for a uniform
// buffer, which is a read-only storage buffer; and nothing for the
// other parameters. Unlike shaderArgs' Metal slots, which count
// buffers, textures and samplers separately, these are unique within
// the shader.
func shaderBindings(f *Func, c *compiler) string {
	uniforms := map[*Var]*Resource{}
	for _, in := range f.Inputs {
		if in.Kind == InUniform {
			uniforms[in.Var] = in.Res
		}
	}
	var binds []string
	for _, v := range c.entryParams(f) {
		r := v.Res
		if r == nil {
			r = uniforms[v]
		}
		if r == nil {
			binds = append(binds, "")
			continue
		}
		b := strconv.Itoa(r.Group) + "." + strconv.Itoa(r.Binding)
		if r.Kind == RUniform && r.Large {
			b += ".s"
		}
		binds = append(binds, b)
	}
	return strings.Join(binds, ";")
}

// bindings describes f's resources for people.
func bindings(f *Func) string {
	var lines []string
	all := append([]*Resource(nil), f.Resources...)
	if f.Params_ != nil {
		all = append(all, f.Params_)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Group != all[j].Group {
			return all[i].Group < all[j].Group
		}
		return all[i].Binding < all[j].Binding
	})
	for _, r := range all {
		what := ""
		switch r.Kind {
		case RBuffer:
			what = "buffer " + r.Var.Name
		case RUniform:
			what = "uniform " + r.Var.Name
		case RParams:
			what = "parameters"
		case RTexture:
			what = "texture " + r.Var.Name
		case RSampler:
			what = "sampler " + r.Var.Name
		}
		if f.Stage == Kernel {
			lines = append(lines, fmt.Sprintf("%d: %s", r.Binding, what))
		} else {
			lines = append(lines, fmt.Sprintf("%d.%d: %s", r.Group, r.Binding, what))
		}
	}
	return strings.Join(lines, "\n")
}

// checkVertexStores reports a store into a gpu.Buffer by the vertex
// shader f or a helper it calls. WebGPU only lets a vertex shader read
// storage buffers, so the WGSL binds them read-only.
func (c *compiler) checkVertexStores(f *Func) {
	for _, g := range append(append([]*Func(nil), f.Helpers...), f) {
		walkStmts(g.Body, func(s Stmt) {
			a, ok := s.(*Assign)
			if !ok {
				return
			}
			x := a.LHS
			for {
				switch y := x.(type) {
				case *FieldOf:
					x = y.X
					continue
				case *Index:
					if y.X.Type().Kind == KBuffer {
						c.errorf(c.pos[y], "vertex shader %s cannot write to a gpu.Buffer (WebGPU only lets vertex shaders read buffers)", f.GoName)
						return
					}
					x = y.X
					continue
				}
				return
			}
		})
	}
}
