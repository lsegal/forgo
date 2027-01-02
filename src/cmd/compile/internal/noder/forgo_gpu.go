// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"fmt"
	"internal/buildcfg"
	"strconv"
	"strings"

	"cmd/compile/internal/base"
	"cmd/compile/internal/fgogpu"
	"cmd/compile/internal/syntax"
	"cmd/compile/internal/types2"
)

// forgoGPU compiles the package's GPU functions (//fgo:kernel,
// //fgo:vertex, //fgo:fragment; see package fgo/gpu) with fgogpu, and
// checks how host code uses them: a kernel can only be named as the
// kernel argument of a gpu.LaunchN call in its own package, with
// arguments of exactly its parameter types, and shaders only as the
// arguments of gpu.NewPipeline, whose two shaders' varyings must match,
// and as the first argument of gpu.VertexArgs or gpu.FragmentArgs, whose
// other arguments must match the shader's parameters.
// Both can also be passed to gpu.Source, gpu.EntryPoint,
// gpu.WorkgroupSize and gpu.Bindings.
//
// GPU code can call the exported functions of other packages, which
// their packages lower with fgogpu.ExportLibrary when they import fgo/gpu
// or such a package, and put in their export data.
//
// For each GPU function it adds
//
//	var _ = gpu.Register(fn, "<generated code>")
//
// to a file importing fgo/gpu, so the generated code is in the binary
// and found by the function's address at run time. It reports whether it
// added declarations, so that the package must be type checked again.
func forgoGPU(m posMap, pkg *types2.Package, info *types2.Info, files []*syntax.File) bool {
	marked := false
	for _, file := range files {
		for _, d := range file.DeclList {
			if fd, ok := d.(*syntax.FuncDecl); ok && forgoGPUDirective(fd) != "" {
				marked = true
			}
		}
	}
	importsGPU := false
	for _, imp := range pkg.Imports() {
		if imp.Path() == fgogpu.GPUPkg || forgoGPULibrary(imp.Path()) != "" {
			importsGPU = true
		}
	}
	if !marked && !importsGPU {
		return false
	}
	errorAt := func(pos syntax.Pos, format string, args ...any) {
		base.ErrorfAt(m.makeXPos(pos), 0, "gpu: %s", fmt.Sprintf(format, args...))
	}

	sizes := types2.SizesFor("gc", buildcfg.GOARCH)
	// Lower the functions that GPU code of other packages can call. The
	// standard library's functions have float64 signatures, and fgo/gpu's
	// are intrinsics.
	if importsGPU && !base.Flag.Std && pkg.Name() != "main" && pkg.Path() != fgogpu.GPUPkg {
		forgoExport.gpu = fgogpu.ExportLibrary(pkg, info, sizes, files, forgoGPULibrary, func(pos syntax.Pos) string {
			return fmt.Sprintf("%s:%d:%d", trimFilename(pos.Base()), pos.RelLine(), pos.RelCol())
		})
	}
	entries, errs := fgogpu.Compile(pkg, info, sizes, files, forgoGPUDirective, forgoGPULibrary)
	for _, e := range errs {
		errorAt(e.Pos, "%s", e.Msg)
	}
	byObj := map[types2.Object]*fgogpu.Entry{}
	for _, e := range entries {
		byObj[e.Obj] = e
	}

	// Host uses of GPU functions.
	allowed := map[*syntax.Name]bool{}
	entryArg := func(x syntax.Expr, what string, stage fgogpu.Stage) *fgogpu.Entry {
		n, _ := syntax.Unparen(x).(*syntax.Name)
		var e *fgogpu.Entry
		if n != nil {
			e = byObj[info.Uses[n]]
		}
		if e == nil || e.Stage != stage {
			errorAt(x.Pos(), "%s must be a //fgo:%s function of this package", what, stage)
			return nil
		}
		allowed[n] = true
		return e
	}
	for _, file := range files {
		syntax.Inspect(file, func(n syntax.Node) bool {
			call, ok := n.(*syntax.CallExpr)
			if !ok {
				return true
			}
			name := forgoGPUFunc(info, call.Fun)
			switch {
			case strings.HasPrefix(name, "Launch"):
				if len(call.ArgList) < 3 || call.HasDots {
					return true
				}
				e := entryArg(call.ArgList[2], "the kernel argument of gpu."+name, fgogpu.Kernel)
				if e == nil {
					return true
				}
				params := e.Obj.Type().(*types2.Signature).Params()
				for i, a := range call.ArgList[3:] {
					if i >= params.Len() {
						break
					}
					p := params.At(i)
					at := a.GetTypeInfo().Type
					if at != nil && !types2.Identical(at, p.Type()) {
						qual := func(p *types2.Package) string { return p.Name() }
						pt := types2.TypeString(p.Type(), qual)
						errorAt(a.Pos(), "cannot pass a value of type %s as parameter %s (%s) of GPU kernel %s; convert it with %s(...)",
							types2.TypeString(at, qual), p.Name(), pt, e.Obj.Name(), pt)
					}
				}
			case name == "Source" || name == "EntryPoint" || name == "WorkgroupSize" || name == "Bindings":
				if len(call.ArgList) > 0 {
					if n, ok := syntax.Unparen(call.ArgList[0]).(*syntax.Name); ok && byObj[info.Uses[n]] != nil {
						allowed[n] = true
					}
				}
			case name == "VertexArgs" || name == "FragmentArgs":
				stage, what := fgogpu.Vertex, "vertex"
				if name == "FragmentArgs" {
					stage, what = fgogpu.Fragment, "fragment"
				}
				if len(call.ArgList) == 0 {
					return true
				}
				e := entryArg(call.ArgList[0], "the first argument of gpu."+name, stage)
				if e == nil || e.Func == nil {
					return true
				}
				if call.HasDots {
					errorAt(call.Pos(), "gpu.%s needs the arguments of %s shader %s listed one by one", name, what, e.Obj.Name())
					return true
				}
				forgoGPUShaderArgs(info, e, call, name, errorAt)
			case name == "NewPipeline":
				if len(call.ArgList) != 2 {
					return true
				}
				v := entryArg(call.ArgList[0], "the first argument of gpu.NewPipeline", fgogpu.Vertex)
				f := entryArg(call.ArgList[1], "the second argument of gpu.NewPipeline", fgogpu.Fragment)
				if v == nil || f == nil {
					return true
				}
				qual := func(p *types2.Package) string { return "" }
				switch {
				case f.VaryingGo != nil && v.VaryingGo == nil:
					errorAt(call.Pos(), "fragment shader %s reads varyings %s, but vertex shader %s writes none", f.Obj.Name(), types2.TypeString(f.VaryingGo, qual), v.Obj.Name())
				case f.VaryingGo != nil && !types2.Identical(f.VaryingGo, v.VaryingGo):
					if name, flatIn, other, ok := flatMismatch(v, f); ok && types2.IdenticalIgnoreTags(f.VaryingGo, v.VaryingGo) {
						errorAt(call.Pos(), "varying %s is flat in %s shader %s but interpolated in %s shader %s; tag it gpu:\"flat\" in both", name, flatIn.Stage, flatIn.Obj.Name(), other.Stage, other.Obj.Name())
						break
					}
					errorAt(call.Pos(), "vertex shader %s writes varyings %s, but fragment shader %s reads %s", v.Obj.Name(), types2.TypeString(v.VaryingGo, qual), f.Obj.Name(), types2.TypeString(f.VaryingGo, qual))
				}
			}
			return true
		})
	}
	for _, file := range files {
		syntax.Inspect(file, func(n syntax.Node) bool {
			name, ok := n.(*syntax.Name)
			if !ok || allowed[name] {
				return true
			}
			e := byObj[info.Uses[name]]
			if e == nil {
				return true
			}
			if e.Stage == fgogpu.Kernel {
				errorAt(name.Pos(), "GPU kernel %s can only be launched with gpu.LaunchN (or passed to gpu.Source, gpu.EntryPoint or gpu.WorkgroupSize)", name.Value)
			} else {
				errorAt(name.Pos(), "GPU %s shader %s can only be passed to gpu.NewPipeline, gpu.VertexArgs, gpu.FragmentArgs, gpu.Source, gpu.EntryPoint or gpu.Bindings", e.Stage, name.Value)
			}
			return true
		})
	}
	// gpu.Shared outside GPU functions. fgogpu checks its uses in GPU
	// functions, where only kernels can declare shared variables.
	for _, file := range files {
		for _, d := range file.DeclList {
			if fd, ok := d.(*syntax.FuncDecl); ok && forgoGPUDirective(fd) != "" {
				continue
			}
			syntax.Inspect(d, func(n syntax.Node) bool {
				name, ok := n.(*syntax.Name)
				if !ok {
					return true
				}
				if tn, ok := info.Uses[name].(*types2.TypeName); ok && tn.Pkg() != nil && tn.Pkg().Path() == fgogpu.GPUPkg && tn.Name() == "Shared" {
					errorAt(name.Pos(), "gpu.Shared can only be used in a //fgo:kernel function")
				}
				return true
			})
		}
	}
	base.ExitIfErrors()

	// Register the generated code.
	added := false
	for _, e := range entries {
		file, gpuName := forgoGPUFile(files, e.Decl)
		if file == nil {
			continue // nothing in the package can launch it
		}
		pos := e.Decl.Pos()
		var fun syntax.Expr = syntax.NewName(pos, "Register")
		if gpuName != "." {
			sel := &syntax.SelectorExpr{X: syntax.NewName(pos, gpuName), Sel: syntax.NewName(pos, "Register")}
			sel.SetPos(pos)
			fun = sel
		}
		lit := &syntax.BasicLit{Value: strconv.Quote(e.Desc), Kind: syntax.StringLit}
		lit.SetPos(pos)
		call := &syntax.CallExpr{Fun: fun, ArgList: []syntax.Expr{syntax.NewName(pos, e.Obj.Name()), lit}}
		call.SetPos(pos)
		decl := &syntax.VarDecl{NameList: []*syntax.Name{syntax.NewName(pos, "_")}, Values: call}
		decl.SetPos(pos)
		file.DeclList = append(file.DeclList, decl)
		added = true
	}
	return added
}

// forgoGPUShaderArgs checks the arguments a gpu.VertexArgs or
// gpu.FragmentArgs call binds to the parameters of the shader e: one per
// parameter (but none for a fragment shader's varyings), each of exactly
// the parameter's type, except that a vertex attribute of type T is
// bound to a gpu.Buffer[T] holding one T per vertex.
func forgoGPUShaderArgs(info *types2.Info, e *fgogpu.Entry, call *syntax.CallExpr, name string, errorAt func(syntax.Pos, string, ...any)) {
	params := e.Obj.Type().(*types2.Signature).Params()
	first := 0
	if e.VaryingParam {
		first = 1
	}
	args := call.ArgList[1:]
	qual := func(p *types2.Package) string {
		if p == e.Obj.Pkg() {
			return ""
		}
		return p.Name()
	}
	if want := params.Len() - first; len(args) != want {
		var names []string
		for i := first; i < params.Len(); i++ {
			names = append(names, params.At(i).Name())
		}
		errorAt(call.Pos(), "gpu.%s(%s, ...) needs %d arguments after the shader, one for each of its parameters (%s), but has %d", name, e.Obj.Name(), want, strings.Join(names, ", "), len(args))
		return
	}
	for i, a := range args {
		p := params.At(first + i)
		at := a.GetTypeInfo().Type
		if at == nil {
			continue
		}
		pt := types2.TypeString(p.Type(), qual)
		if first+i < len(e.Attribute) && e.Attribute[first+i] {
			if n, ok := types2.Unalias(at).(*types2.Named); !ok || n.Obj().Pkg() == nil || n.Obj().Pkg().Path() != fgogpu.GPUPkg || n.Obj().Name() != "Buffer" || !types2.Identical(n.TypeArgs().At(0), p.Type()) {
				errorAt(a.Pos(), "vertex attribute %s (%s) of vertex shader %s is bound to a gpu.Buffer[%s], not a value of type %s", p.Name(), pt, e.Obj.Name(), pt, types2.TypeString(at, qual))
			}
			continue
		}
		if !types2.Identical(at, p.Type()) {
			errorAt(a.Pos(), "cannot bind a value of type %s to parameter %s (%s) of GPU %s shader %s", types2.TypeString(at, qual), p.Name(), pt, e.Stage, e.Obj.Name())
		}
	}
}

// forgoGPULibrary returns the GPU code that the export data of the
// imported package with the given path has for GPU code of other packages
// to call (see fgogpu.ExportLibrary), or "".
func forgoGPULibrary(path string) string {
	imp, err := openImport(path)
	if err != nil {
		return ""
	}
	return imp.pr.ForgoGPU()
}

// forgoGPUDirective returns fd's GPU directive text, or "".
func forgoGPUDirective(fd *syntax.FuncDecl) string {
	pr, _ := fd.Pragma.(*pragmas)
	if pr == nil {
		return ""
	}
	return pr.GPU
}

// forgoGPUFunc returns the name of the fgo/gpu function fun calls, or "".
func forgoGPUFunc(info *types2.Info, fun syntax.Expr) string {
	fun = syntax.Unparen(fun)
	if ix, ok := fun.(*syntax.IndexExpr); ok {
		fun = ix.X
	}
	var n *syntax.Name
	switch f := fun.(type) {
	case *syntax.Name:
		n = f
	case *syntax.SelectorExpr:
		n = f.Sel
	}
	if n == nil {
		return ""
	}
	obj, _ := info.Uses[n].(*types2.Func)
	if obj == nil || obj.Pkg() == nil || obj.Pkg().Path() != fgogpu.GPUPkg {
		return ""
	}
	return obj.Name()
}

// forgoGPUFile returns a file importing fgo/gpu, preferring the one
// declaring fd, and the name it imports the package under.
func forgoGPUFile(files []*syntax.File, fd *syntax.FuncDecl) (*syntax.File, string) {
	importName := func(f *syntax.File) string {
		for _, d := range f.DeclList {
			imp, ok := d.(*syntax.ImportDecl)
			if !ok || imp.Path == nil {
				continue
			}
			if p, err := strconv.Unquote(imp.Path.Value); err != nil || p != fgogpu.GPUPkg {
				continue
			}
			if imp.LocalPkgName == nil {
				return "gpu"
			}
			if imp.LocalPkgName.Value != "_" {
				return imp.LocalPkgName.Value
			}
		}
		return ""
	}
	for _, f := range files {
		for _, d := range f.DeclList {
			if d == fd {
				if name := importName(f); name != "" {
					return f, name
				}
			}
		}
	}
	for _, f := range files {
		if name := importName(f); name != "" {
			return f, name
		}
	}
	return nil, ""
}

// flatMismatch finds a varying that is flat in one of the shaders v and
// f and interpolated in the other. It returns its name, the shader it is
// flat in, and the other shader, or ok=false.
func flatMismatch(v, f *fgogpu.Entry) (name string, flatIn, other *fgogpu.Entry, ok bool) {
	if v.Func == nil || f.Func == nil || len(v.Func.Flat) != len(f.Func.Flat) {
		return "", nil, nil, false
	}
	for i := range v.Func.Flat {
		if v.Func.Flat[i] == f.Func.Flat[i] {
			continue
		}
		name = v.VaryingGo.Underlying().(*types2.Struct).Field(i).Name()
		if v.Func.Flat[i] {
			return name, v, f, true
		}
		return name, f, v, true
	}
	return "", nil, nil, false
}
