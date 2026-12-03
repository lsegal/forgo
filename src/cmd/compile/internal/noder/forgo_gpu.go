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
// arguments of gpu.NewPipeline, whose two shaders' varyings must match.
// Both can also be passed to gpu.Source, gpu.EntryPoint and
// gpu.WorkgroupSize.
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
		if imp.Path() == fgogpu.GPUPkg {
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
	entries, errs := fgogpu.Compile(info, sizes, files, forgoGPUDirective)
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
			case name == "Source" || name == "EntryPoint" || name == "WorkgroupSize":
				if len(call.ArgList) > 0 {
					if n, ok := syntax.Unparen(call.ArgList[0]).(*syntax.Name); ok && byObj[info.Uses[n]] != nil {
						allowed[n] = true
					}
				}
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
				errorAt(name.Pos(), "GPU %s shader %s can only be passed to gpu.NewPipeline (or gpu.Source or gpu.EntryPoint)", e.Stage, name.Value)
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
