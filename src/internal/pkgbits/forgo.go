// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package pkgbits

// ForgoLibraries returns the source of the macros and comptime functions
// that importers of the package can run, encoded by
// internal/fgoeval.EncodeLibraries, or "" if it exports none. The compiler
// puts it at the end of the public root, where readers that don't know
// about it stop before it.
func (pr *PkgDecoder) ForgoLibraries() string {
	r := pr.NewDecoder(SectionMeta, PublicRootIdx, SyncPublic)
	r.Sync(SyncPkg)
	r.Reloc(SectionPkg)
	if r.Version().Has(HasInit) {
		r.Bool()
	}
	r.forgoObjects(func(RelElemIdx) {})
	if r.Data.Len() == 0 {
		return ""
	}
	return r.String()
}

// ForgoGPU returns the GPU code of the functions that GPU code of
// importers can call, encoded by cmd/compile/internal/fgogpu.ExportLibrary,
// or "" if there is none. The compiler puts it after ForgoLibraries.
func (pr *PkgDecoder) ForgoGPU() string {
	r := pr.NewDecoder(SectionMeta, PublicRootIdx, SyncPublic)
	r.Sync(SyncPkg)
	r.Reloc(SectionPkg)
	if r.Version().Has(HasInit) {
		r.Bool()
	}
	r.forgoObjects(func(RelElemIdx) {})
	if r.Data.Len() == 0 {
		return ""
	}
	_ = r.String() // ForgoLibraries
	if r.Data.Len() == 0 {
		return ""
	}
	return r.String()
}

// ForgoPackage returns the package's name.
func (pr *PkgDecoder) ForgoPackage() string {
	r := pr.NewDecoder(SectionMeta, PublicRootIdx, SyncPublic)
	r.Sync(SyncPkg)
	p := pr.NewDecoder(SectionPkg, r.Reloc(SectionPkg), SyncPkgDef)
	_ = p.String() // path
	return p.String()
}

// ForgoObjects returns the package-level declarations of the package that
// its export data has.
func (pr *PkgDecoder) ForgoObjects() map[string]CodeObj {
	r := pr.NewDecoder(SectionMeta, PublicRootIdx, SyncPublic)
	r.Sync(SyncPkg)
	r.Reloc(SectionPkg)
	if r.Version().Has(HasInit) {
		r.Bool()
	}
	objs := map[string]CodeObj{}
	r.forgoObjects(func(idx RelElemIdx) {
		if path, name, tag := pr.PeekObj(idx); path == pr.PkgPath() {
			objs[name] = tag
		}
	})
	return objs
}

// forgoObjects reads the public root's list of objects.
func (r *Decoder) forgoObjects(f func(RelElemIdx)) {
	for i, n := 0, r.Len(); i < n; i++ {
		r.Sync(SyncObject)
		if r.Version().Has(DerivedFuncInstance) {
			assert(!r.Bool())
		}
		f(r.Reloc(SectionObj))
		assert(r.Len() == 0)
	}
	r.Sync(SyncEOF)
}
