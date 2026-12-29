// Copyright 2026 The forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// forgo hot reload: linking new code against a program that is already running.
//
// A hot link is an ordinary full link of the whole program with one twist:
// every symbol whose contents are byte-for-byte what they were when the
// running program was linked is *pinned* to the address it already occupies in
// that process, instead of being laid out again. Only the symbols that
// actually changed — plus anything genuinely new — get fresh addresses, drawn
// from a region the running process reserved for exactly this purpose.
//
// The consequence is the whole point of the feature: the new code refers to
// the same package-level variables, the same runtime, the same type
// descriptors and the same itabs as the code it replaces. Nothing is copied
// and no state is migrated, because nothing moved.
//
// No change is refused. A type that changed is thrown away and rebuilt: the
// image carries a fresh descriptor, and everything read-only that refers to
// it — other descriptors, itabs, the functions using it — is rebuilt too (see
// fgohotRebuildReferrers), so the new code uses the new type throughout.
//
// Two flags drive it:
//
//	-fgohotsyms file    when linking normally, record what was linked, so a
//	                    later hot link knows what is already in the process
//	-fgohotpin file     link in hot mode against such a record
//	-fgohotmanifest f   where to describe the resulting image to the agent
//
// The output of a hot link is an ordinary executable file that is never
// executed: `forgo run --watch` maps its loadable segments into the running
// process at the addresses this linker chose, then redirects the entry point
// of each changed function to its new body.

package ld

import (
	"bufio"
	"cmd/internal/objabi"
	"cmd/link/internal/loader"
	"cmd/link/internal/sym"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

var (
	flagFgoHotSyms     = flag.String("fgohotsyms", "", "record the linked symbol table in `file` for later forgo hot reloads")
	flagFgoHotPin      = flag.String("fgohotpin", "", "hot reload: link against the symbol record in `file`, reusing the addresses it names")
	flagFgoHotManifest = flag.String("fgohotmanifest", "", "hot reload: describe the resulting image in `file`")
	flagFgoHotPIE      = flag.Bool("fgohotpie", false, "hot reload: allow recording/pinning a PIE binary's addresses, on the caller's assurance it will correct them for the OS's ASLR slide before reuse")
)

// fgohotPkgPath is runtime/fgohot's own package path.
const fgohotPkgPath = "runtime/fgohot"

// fgohotPageSize is the granularity fgohotPageAlign pads to. 16KB covers
// every VM page size forgo hot reload's protection dance needs to worry
// about (darwin's is always 16KB; padding a little extra on a platform
// whose real page size is smaller, e.g. 4KB, is harmless).
const fgohotPageSize = 1 << 14

// fgohotPageAlign rounds va up to a page boundary when the layout walk is
// about to cross into or out of package runtime/fgohot's symbols.
//
// Why: on a platform that cannot mark a page both writable and executable
// at once (darwin/arm64 — see runtime/fgohot's fgohot.go), applying a hot
// patch briefly removes exec permission from the page it's writing to.
// runtime/fgohot's own code is what makes that mprotect call; if it landed
// on the very page being patched, the call's own return would fault the
// instant exec permission vanished — a real, observed crash, not a
// theoretical one, because a blank `import _ "runtime/fgohot"` (which every
// watched build adds) tends to place the package immediately next to its
// importer rather than safely far away. This is called for every symbol
// during layout, in both the small-program and trampoline-aware passes in
// address() (data.go), and is a no-op unless this is an -fgohotsyms or
// -fgohotpin link.
func fgohotPageAlign(ldr *loader.Loader, s loader.Sym, curPkg *string, va uint64) uint64 {
	if !fgohotActive() {
		return va
	}
	pkg := ldr.SymPkg(s)
	if (pkg == fgohotPkgPath) != (*curPkg == fgohotPkgPath) {
		va = uint64(Rnd(int64(va), fgohotPageSize))
	}
	*curPkg = pkg
	return va
}

// fgohotLinking reports whether this is a hot link — a link against a program
// that is already running.
func fgohotLinking() bool { return *flagFgoHotPin != "" }

// fgohotRecording reports whether this link should record its symbol table for
// later hot links.
func fgohotRecording() bool { return *flagFgoHotSyms != "" }

// fgohotActive reports whether either half of the feature is in play, and so
// whether the snapshot below needs taking.
func fgohotActive() bool { return fgohotLinking() || fgohotRecording() }

// fgohotPEBase returns the PE ImageBase a hot link should use, or 0 if this
// isn't one.
//
// A hot-linked image is never loaded by the OS loader — the watcher gives it
// an explicit load address via -T, chosen to sit within jump range of the
// running program's own code, and runtime/fgohot maps it there directly. PE
// addresses are RVAs relative to ImageBase, so ImageBase has to be derived
// from that chosen address (backing out the section header region that sits
// in front of it) rather than the fixed default cmd/link normally uses, or
// the RVAs it computes would describe a different address than the one the
// image actually ends up at.
func fgohotPEBase(sectHeadr int32) int64 {
	if !fgohotLinking() || *FlagTextAddr == -1 {
		return 0
	}
	return *FlagTextAddr - int64(sectHeadr)
}

// fgohotSym is what a hot link needs to know about one symbol of the running
// program.
type fgohotSym struct {
	name string
	abi  int
	kind sym.SymKind
	hash string // digest of the symbol's contents and relocation targets
	args int    // argument frame size, for text symbols
	addr uint64 // address in the running program; only set in a record
}

// fgohotState is gathered once, straight after dead code elimination, while
// symbol contents are still exactly as the compiler emitted them.
type fgohotState struct {
	// snapshot of every reachable symbol, by loader index. Names are taken
	// here because mangleTypeSym rewrites some of them later on.
	snap map[loader.Sym]*fgohotSym

	// symbols this link reused from the running program rather than laying
	// out again.
	isPinned map[loader.Sym]bool

	// functions that changed and so need their old entry point redirected.
	patches []fgohotPatch

	// method slots of reused itabs that the running program filled with
	// runtime.unreachableMethod and that this image has to fill in.
	slots []fgohotSlot

	// method table entries of reused type descriptors that the running
	// program filled with -1 and that this image has to fill in.
	methodOffs []fgohotSlot

	// stable entry addresses inherited from the prior generation. A symbol
	// may be laid out fresh for dependency reasons without becoming active;
	// its throwaway image address must never replace this one in the record.
	stableText map[loader.Sym]uint64

	// packages that are new in this image and whose init must still run.
	newInitTasks []loader.Sym

	// things the watcher should tell the user about this reload.
	notes []string
}

type fgohotKey struct {
	name string
	abi  int
}

type fgohotPatch struct {
	name string
	sym  loader.Sym
	old  uint64
}

// fgohotSlot is a word in the running program that has to be pointed at a
// symbol of this image: a pointer-sized address, or, in a method table, a
// 32-bit offset from the start of its module's text or types.
type fgohotSlot struct {
	addr     uint64     // address of the word in the running program
	sym      loader.Sym // symbol the word must point at
	add      int64
	writable bool // whether the word lives in a writable segment
	text     bool // for a method table entry: whether it is a text offset
}

var fgohot fgohotState

// fgohotNeverPin names the symbols that describe a module's own layout. Every
// module needs its own, so they are laid out fresh even though the running
// program has them too.
var fgohotNeverPin = map[string]bool{
	"runtime.text": true, "runtime.etext": true,
	"runtime.rodata": true, "runtime.erodata": true,
	"runtime.types": true, "runtime.etypes": true,
	"runtime.noptrdata": true, "runtime.enoptrdata": true,
	"runtime.data": true, "runtime.edata": true,
	"runtime.bss": true, "runtime.ebss": true,
	"runtime.noptrbss": true, "runtime.enoptrbss": true,
	"runtime.covctrs": true, "runtime.ecovctrs": true,
	"runtime.end": true, "runtime.gcdata": true, "runtime.gcbss": true,
	"runtime.pclntab": true, "runtime.epclntab": true,
	"runtime.findfunctab": true, "runtime.textsectionmap": true,
	"runtime.typelink": true, "runtime.itablink": true,
	"runtime.runtime_inittasks": true,
	"go:func.*":                 true,
	// The image's own list of init tasks to run. It names its tasks rather
	// than describing them, so it digests the same when a task it lists
	// changed, and reusing the running program's copy would point the image
	// at the old, already finished task instead of the fresh one.
	"go:main.inittasks": true,
	"go:buildid":        true,
}

// fgohotAlwaysPin names the runtime's module list. A hot image describes
// itself with its own moduledata (local.pluginmoduledata, see loadlib), so in
// a hot link these are ordinary runtime variables, and any runtime code the
// image carries must walk the running program's list through them. A fresh
// copy would be an empty list: code in the image that resolves a type offset
// would find no module at all. They are reused by name, whatever their
// digest, because the linker defines runtime.firstmoduledata itself in a
// normal link but not in a hot one.
var fgohotAlwaysPin = map[string]bool{
	"runtime.firstmoduledata": true,
	"runtime.lastmoduledatap": true,
}

// fgohotNeverPinKind names symbol kinds that are never pinned regardless of
// content: symbols resolved by a platform-specific per-link mechanism rather
// than actually laid out by cmd/link. SDYNIMPORT covers Windows DLL imports —
// even a trivial Go program depends on a handful, since the runtime itself
// calls into kernel32.dll — SHOSTOBJ and SUNDEFEXT cover the equivalent for
// external/cgo linking.
var fgohotNeverPinKind = map[sym.SymKind]bool{
	sym.SDYNIMPORT: true,
	sym.SHOSTOBJ:   true,
	sym.SUNDEFEXT:  true,
}

// fgohotSnapshot records what every reachable symbol contains. It runs
// immediately after deadcode, and, when a pin record was supplied, decides
// there and then which symbols this link may reuse from the running program.
func fgohotSnapshot(ctxt *Link) {
	if ctxt.BuildMode == BuildModePIE && !*flagFgoHotPIE {
		// A PIE binary's addresses only describe the running process up to
		// the OS's per-launch ASLR slide — meaningless to record unless the
		// caller has a way to recover that slide and correct for it
		// (-fgohotpie asserts it does; forgo run --watch passes it on
		// platforms, such as darwin/arm64, where the OS forces PIE and
		// -buildmode=exe cannot avoid it).
		Exitf("hot reload requires a non-PIE binary (-buildmode=exe), or -fgohotpie with a caller that corrects for ASLR")
	}

	ldr := ctxt.loader
	fgohot.snap = make(map[loader.Sym]*fgohotSym, ldr.NSym())
	shallow := make(map[loader.Sym]string, ldr.NSym())
	for s := loader.Sym(1); s < loader.Sym(ldr.NSym()); s++ {
		if ldr.AttrReachable(s) {
			shallow[s] = fgohotShallow(ldr, s)
		}
	}
	for s := range shallow {
		fgohot.snap[s] = &fgohotSym{
			name: ldr.SymName(s),
			abi:  ldr.SymVersion(s),
			kind: ldr.SymType(s),
			hash: fgohotHash(ldr, s, shallow),
			args: fgohotArgs(ldr, s),
		}
	}
	if fgohotLinking() {
		fgohotPin(ctxt)
	}
}

// fgohotArgs returns a text symbol's argument frame size, which is part of its
// calling convention and so must not change under a running caller.
func fgohotArgs(ldr *loader.Loader, s loader.Sym) int {
	if ldr.SymType(s) != sym.STEXT {
		return -1
	}
	fi := ldr.FuncInfo(s)
	if !fi.Valid() {
		return -1
	}
	fi.Preload()
	return fi.Args()
}

// fgohotShallow digests a symbol's own bytes and the shape of its relocations,
// but nothing about what those relocations point at.
//
// Much of a Go binary is made of symbols the compiler leaves unnamed and
// identifies purely by content — stack maps, argument maps, and most read-only
// data. This digest is the only identity such a symbol has, so it is what the
// record keys them by.
func fgohotShallow(ldr *loader.Loader, s loader.Sym) string {
	h := sha256.New()
	var buf [8]byte
	put := func(v uint64) {
		binary.LittleEndian.PutUint64(buf[:], v)
		h.Write(buf[:])
	}
	put(uint64(ldr.SymType(s)))
	put(uint64(ldr.SymSize(s)))
	put(uint64(ldr.SymAlign(s)))
	h.Write(ldr.Data(s))
	relocs := ldr.Relocs(s)
	put(uint64(relocs.Count()))
	for i := 0; i < relocs.Count(); i++ {
		r := relocs.At(i)
		put(uint64(r.Off()))
		put(uint64(r.Siz()))
		put(uint64(r.Type()))
		put(uint64(r.Add()))
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// fgohotHash digests a symbol's contents together with the identity of
// everything its relocations point at — by name, or by content for the unnamed
// ones, and deliberately never by address, since addresses are exactly what
// differ between the running program and this link.
//
// Two symbols with the same digest behave identically, so the running
// program's copy of one can be reused in place of the other.
func fgohotHash(ldr *loader.Loader, s loader.Sym, shallow map[loader.Sym]string) string {
	h := sha256.New()
	h.Write([]byte(shallow[s]))
	relocs := ldr.Relocs(s)
	for i := 0; i < relocs.Count(); i++ {
		rs := relocs.At(i).Sym()
		if rs == 0 {
			h.Write([]byte{0})
			continue
		}
		if name := ldr.SymName(rs); name != "" {
			h.Write([]byte(name))
			h.Write([]byte{byte(ldr.SymVersion(rs))})
		} else {
			h.Write([]byte(shallow[rs]))
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// fgohotIdentity is what a symbol is keyed by in the record: its name, or, for
// the unnamed content-addressed ones, its contents.
func fgohotIdentity(e *fgohotSym) fgohotKey {
	if e.name != "" {
		return fgohotKey{e.name, e.abi}
	}
	return fgohotKey{"#" + e.hash, 0}
}

// fgohotPin reads the record of the running program and decides, for every
// symbol, whether this link reuses the running program's copy or lays out a
// fresh one.
func fgohotPin(ctxt *Link) {
	// Debug information describes a whole program at fixed addresses; an image
	// that deliberately leaves most of the program out cannot produce coherent
	// DWARF, and nothing consumes it here.
	*FlagW = true

	ldr := ctxt.loader
	rec, err := fgohotReadRecord(*flagFgoHotPin)
	if err != nil {
		Exitf("hot reload: %v", err)
	}
	fgohot.isPinned = make(map[loader.Sym]bool, len(rec))
	fgohot.stableText = make(map[loader.Sym]uint64)

	// Symbols whose change has to be carried to everything that refers to
	// them, and init tasks of packages the process already has that changed.
	var retyped, changedInits []loader.Sym

	for s, cur := range fgohot.snap {
		if fgohotNeverPinKind[cur.kind] || ldr.AttrSubSymbol(s) || ldr.SubSym(s) != 0 {
			// A subsymbol's address is never assigned on its own — only its
			// outermost container ever goes through assignAddress, which
			// then walks the whole chain (see resetAddress/assignAddress in
			// data.go). Pinning a subsymbol independently of its container
			// (or a container independently of its subsymbols) can leave
			// one half of the pair with a real address and the other stuck
			// at its unresolved offset — observed with cgo's generated
			// call stubs, whose per-build-random names never match the
			// host record, so a container that does (its content is
			// otherwise identical) gets pinned and removed from this
			// link's layout while its now-orphaned subsymbol still expects
			// one. Laying out the whole chain fresh every time sidesteps
			// the mismatch entirely, same as fgohotNeverPinKind below.
			//
			// Not really "laid out" at all — resolved per-link by a
			// platform-specific mechanism (the PE import table on Windows,
			// the PLT/GOT for cgo elsewhere). A hash comparison here would be
			// meaningless, and reusing the host's copy would leave this
			// image's own generated import structures pointing at a symbol
			// that isn't actually part of it.
			continue
		}
		old := rec[fgohotIdentity(cur)]
		if old == nil {
			continue // genuinely new; lay it out fresh
		}
		if cur.kind == sym.STEXT {
			fgohot.stableText[s] = old.addr
		}
		if (old.hash == cur.hash && !fgohotNeverPin[cur.name]) || fgohotAlwaysPin[cur.name] {
			ldr.SetSymValue(s, int64(old.addr))
			// A pinned symbol is not part of this image, so it has no section
			// and does not belong in the image's symbol table either.
			ldr.SetAttrNotInSymbolTable(s, true)
			fgohot.isPinned[s] = true
			continue
		}

		// The symbol changed.
		switch {
		case strings.HasPrefix(cur.name, "type:"):
			// A changed type is thrown away and rebuilt: this image lays out
			// a fresh descriptor (and fresh equality and hash functions,
			// which belong to it rather than being redirected), and
			// fgohotRebuildReferrers below rebuilds everything that refers
			// to it so the new code uses the new type throughout. Values
			// already in the process keep the descriptor they were built
			// with.
			retyped = append(retyped, s)
		case strings.HasSuffix(cur.name, "..inittask"):
			changedInits = append(changedInits, s)
		case cur.kind == sym.STEXT && !fgohotNeverPin[cur.name]:
			fgohot.patches = append(fgohot.patches, fgohotPatch{cur.name, s, old.addr})
			if old.args >= 0 && cur.args >= 0 && old.args != cur.args {
				// Its calling convention changed: rebuild everything that
				// refers to it too, so no caller left in the process keeps
				// passing arguments the old way.
				retyped = append(retyped, s)
			}
		case cur.kind > sym.STEXTEND && cur.kind < sym.SFirstWritable && !fgohotNeverPin[cur.name]:
			// Other read-only data that changed under the same name, such
			// as the static temporaries (pkg..stmp_N) the compiler numbers
			// per package: what refers to it has to be rebuilt to see the
			// new contents, exactly as for a type.
			retyped = append(retyped, s)
		}
	}

	fgohotRebuildReferrers(ldr, rec, retyped)
	fgohotTrimInitTasks(ctxt, rec, changedInits)

	// Package initialization runs exactly once per package for the life of the
	// process. A package the running program already has keeps the state its
	// init built; only a package that is new here gets initialized.
	for s, cur := range fgohot.snap {
		if strings.HasSuffix(cur.name, "..inittask") && rec[fgohotIdentity(cur)] == nil {
			fgohot.newInitTasks = append(fgohot.newInitTasks, s)
		}
	}
	sort.Slice(fgohot.newInitTasks, func(i, j int) bool {
		return ldr.SymName(fgohot.newInitTasks[i]) < ldr.SymName(fgohot.newInitTasks[j])
	})

	fgohotUnpinSectionRelative(ctxt)
	fgohotPatchFreshText(ldr, rec)
	fgohotFillDeadSlots(ldr, rec)
	fgohotFillDeadMethodOffs(ldr, rec)

	if os.Getenv("FORGO_HOT_DEBUG") != "" {
		var changed []string
		for s, cur := range fgohot.snap {
			if !fgohot.isPinned[s] && cur.name != "" {
				changed = append(changed, cur.name)
			}
		}
		sort.Strings(changed)
		fmt.Fprintf(os.Stderr, "fgohot: %d symbols, %d reused from the running program\n",
			len(fgohot.snap), len(fgohot.isPinned))
		fmt.Fprintf(os.Stderr, "fgohot: in this image: %s\n", strings.Join(changed, " "))
	}

	// Everything pinned keeps the address it already has, so drop it from the
	// text list; the layout, pclntab and symbol table passes all work from
	// there and will now cover only the code this image actually contains.
	textp := ctxt.Textp[:0]
	for _, s := range ctxt.Textp {
		if !fgohot.isPinned[s] {
			textp = append(textp, s)
		}
	}
	ctxt.Textp = textp

}

// fgohotRebuildReferrers throws away the running program's copy of
// everything that refers to a changed type (or other changed read-only data),
// or to a function whose calling convention changed, and rebuilds it in this
// image.
//
// Digests name relocation targets rather than describing them, so a symbol
// that only refers to a changed type digests the same as before and would
// otherwise be reused: the running program's `*T`, `[]T`, itabs and method
// tables would keep pointing at the old descriptor, and its functions would
// keep allocating, comparing and converting with it. Instead, every read-only
// symbol that refers to one is laid out fresh, and so is everything that
// refers to that, transitively. A function reached this way is laid out
// fresh and its stable entry point redirected to the new body, which is as
// far as the change has to travel: everything that calls it already enters
// through that entry point.
//
// Writable data is never rebuilt. It is the program's state — package-level
// variables, including any that hold values of the old type — and keeps the
// address and contents it has.
func fgohotRebuildReferrers(ldr *loader.Loader, rec map[fgohotKey]*fgohotSym, seeds []loader.Sym) {
	if len(seeds) == 0 {
		return
	}
	referrers := make(map[loader.Sym][]loader.Sym)
	for s := range fgohot.snap {
		if !fgohot.isPinned[s] {
			continue
		}
		relocs := ldr.Relocs(s)
		for i := 0; i < relocs.Count(); i++ {
			if rs := relocs.At(i).Sym(); rs != 0 {
				referrers[rs] = append(referrers[rs], s)
			}
		}
	}
	done := make(map[loader.Sym]bool, len(seeds))
	work := append([]loader.Sym(nil), seeds...)
	for _, s := range seeds {
		done[s] = true
	}
	for len(work) > 0 {
		x := work[len(work)-1]
		work = work[:len(work)-1]
		for _, s := range referrers[x] {
			if done[s] || !fgohot.isPinned[s] || fgohotAlwaysPin[ldr.SymName(s)] {
				continue
			}
			cur := fgohot.snap[s]
			if cur.kind >= sym.SFirstWritable && cur.kind < sym.SFirstUnallocated {
				continue
			}
			done[s] = true
			delete(fgohot.isPinned, s)
			ldr.SetSymValue(s, 0)
			ldr.SetAttrNotInSymbolTable(s, false)
			if cur.kind == sym.STEXT && !strings.HasPrefix(cur.name, "type:") {
				if old := rec[fgohotIdentity(cur)]; old != nil && !fgohotNeverPin[cur.name] {
					fgohot.patches = append(fgohot.patches, fgohotPatch{cur.name, s, old.addr})
				}
				continue
			}
			work = append(work, s)
		}
	}
}

// fgohotTrimInitTasks reduces the changed init task of a package the
// process already has to the init functions that are new to the process.
//
// Package initialization runs once per process, and the state it built is
// exactly what a reload keeps, so the init functions the running program has
// already run are not run again. A new `func init` runs, once. A package's
// variable initialization is a single function covering every variable;
// when that changed it is not re-run, since doing so would reset the
// variables that already hold state, and the watcher says so.
func fgohotTrimInitTasks(ctxt *Link, rec map[fgohotKey]*fgohotSym, tasks []loader.Sym) {
	ldr := ctxt.loader
	sort.Slice(tasks, func(i, j int) bool { return ldr.SymName(tasks[i]) < ldr.SymName(tasks[j]) })
	for _, t := range tasks {
		pkg := strings.TrimSuffix(ldr.SymName(t), "..inittask")
		var deps, fns []loader.Sym
		relocs := ldr.Relocs(t)
		for i := 0; i < relocs.Count(); i++ {
			r := relocs.At(i)
			switch {
			case r.Type() == objabi.R_INITORDER:
				deps = append(deps, r.Sym())
			case r.Sym() == 0:
			case rec[fgohotKey{ldr.SymName(r.Sym()), ldr.SymVersion(r.Sym())}] == nil:
				fns = append(fns, r.Sym())
			case ldr.SymName(r.Sym()) == pkg+".init" && fgohot.snap[r.Sym()] != nil && !fgohot.isPinned[r.Sym()]:
				fgohot.notes = append(fgohot.notes, "the variable initialization of package "+pkg+
					" changed; its variables keep the values they have, and new ones that need code to initialize start out zero")
			}
		}
		sb := ldr.MakeSymbolUpdater(t)
		sb.SetData(make([]byte, 8))
		sb.SetSize(8)
		sb.ResetRelocs()
		for _, d := range deps {
			r, _ := sb.AddRel(objabi.R_INITORDER)
			r.SetSym(d)
		}
		sb.SetUint32(ctxt.Arch, 4, uint32(len(fns)))
		for _, f := range fns {
			sb.AddAddr(ctxt.Arch, f)
		}
	}
}

// fgohotPatchFreshText redirects fresh callers of changed functions. A caller
// in an older hot generation can refer directly to that generation's callee,
// rather than its stable original entry. If the caller was forced out of
// pinning for section-layout reasons, redirect it too so the active call graph
// moves forward as a unit. Repeat because that caller may itself have a fresh
// caller in an older generation.
func fgohotPatchFreshText(ldr *loader.Loader, rec map[fgohotKey]*fgohotSym) {
	patched := make(map[loader.Sym]bool, len(fgohot.patches))
	for _, patch := range fgohot.patches {
		patched[patch.sym] = true
	}
	for changed := true; changed; {
		changed = false
		for s, cur := range fgohot.snap {
			if cur.kind != sym.STEXT || patched[s] || fgohotNeverPin[cur.name] {
				continue
			}
			old := rec[fgohotIdentity(cur)]
			if old == nil || !fgohotRefersToPatched(ldr, s, patched) {
				continue
			}
			if fgohot.isPinned[s] {
				delete(fgohot.isPinned, s)
				ldr.SetSymValue(s, 0)
				ldr.SetAttrNotInSymbolTable(s, false)
			}
			fgohot.patches = append(fgohot.patches, fgohotPatch{cur.name, s, old.addr})
			patched[s] = true
			changed = true
		}
	}
}

// fgohotFillDeadSlots finds the method slots of reused itabs that this
// image needs filled in.
//
// The running program's linker pointed every itab slot whose method it found
// unreachable at runtime.unreachableMethod (see relocsym). Such a slot
// digests the same either way, since digests name relocation targets, so the
// itab is reused; if the new code calls the method, the call would land in
// the running program's placeholder. The method is new to the process, so
// this image lays it out, and the agent writes its address into the slot.
// Reusing the itab rather than laying out a copy matters: interface values
// compare their itab pointers, so a copy would make an interface value built
// by the new code unequal to the same value built by the old.
func fgohotFillDeadSlots(ldr *loader.Loader, rec map[fgohotKey]*fgohotSym) {
	for s, cur := range fgohot.snap {
		if !fgohot.isPinned[s] {
			continue
		}
		old := rec[fgohotIdentity(cur)]
		relocs := ldr.Relocs(s)
		for i := 0; i < relocs.Count(); i++ {
			r := relocs.At(i)
			rs := r.Sym()
			if !r.Weak() || r.Type() != objabi.R_ADDR || rs == 0 || !ldr.AttrReachable(rs) {
				continue
			}
			if e := fgohot.snap[rs]; e == nil || rec[fgohotIdentity(e)] != nil {
				continue // the running program has the method; the slot points at it
			}
			fgohot.slots = append(fgohot.slots, fgohotSlot{
				addr:     old.addr + uint64(r.Off()),
				sym:      rs,
				add:      r.Add(),
				writable: old.kind >= sym.SFirstWritable && old.kind < sym.SFirstUnallocated,
			})
		}
	}
	sort.Slice(fgohot.slots, func(i, j int) bool { return fgohot.slots[i].addr < fgohot.slots[j].addr })
}

// fgohotFillDeadMethodOffs finds the method table entries of reused type
// descriptors that this image needs filled in.
//
// It is fgohotFillDeadSlots for the other way a method is reached: through
// the method table of the receiver's type descriptor, which the runtime reads
// when it builds an itab at run time (getitab) and reflect reads for
// Value.Method and friends. Each entry holds 32-bit offsets of the method's
// type and code, and the running program's linker wrote -1 for every one whose
// target it found unreachable (see relocsym). As with itabs, the descriptor
// itself digests the same either way and is reused; this image lays out the
// targets the new code reaches, and the agent writes their offsets, relative
// to the module the descriptor lives in, into the entries.
func fgohotFillDeadMethodOffs(ldr *loader.Loader, rec map[fgohotKey]*fgohotSym) {
	for s, cur := range fgohot.snap {
		if !fgohot.isPinned[s] {
			continue
		}
		old := rec[fgohotIdentity(cur)]
		relocs := ldr.Relocs(s)
		for i := 0; i < relocs.Count(); i++ {
			r := relocs.At(i)
			rs := r.Sym()
			if r.Type() != objabi.R_METHODOFF || rs == 0 || !ldr.AttrReachable(rs) {
				continue
			}
			e := fgohot.snap[rs]
			if e == nil || rec[fgohotIdentity(e)] != nil {
				continue // the running program has the target; the entry is filled
			}
			fgohot.methodOffs = append(fgohot.methodOffs, fgohotSlot{
				addr:     old.addr + uint64(r.Off()),
				sym:      rs,
				add:      r.Add(),
				writable: old.kind >= sym.SFirstWritable && old.kind < sym.SFirstUnallocated,
				text:     e.kind == sym.STEXT,
			})
		}
	}
	sort.Slice(fgohot.methodOffs, func(i, j int) bool { return fgohot.methodOffs[i].addr < fgohot.methodOffs[j].addr })
}

func fgohotRefersToPatched(ldr *loader.Loader, s loader.Sym, patched map[loader.Sym]bool) bool {
	relocs := ldr.Relocs(s)
	for i := 0; i < relocs.Count(); i++ {
		if patched[relocs.At(i).Sym()] {
			return true
		}
	}
	return false
}

// fgohotSectionRelative reports whether a relocation is resolved as an offset
// from the start of its target's section rather than as an address.
func fgohotSectionRelative(t objabi.RelocType) bool {
	switch t {
	case objabi.R_ADDROFF, objabi.R_WEAKADDROFF, objabi.R_METHODOFF,
		objabi.R_DWARFSECREF, objabi.R_PEIMAGEOFF:
		return true
	}
	return false
}

// fgohotUnpinSectionRelative gives up on reusing symbols that new code refers
// to by section offset.
//
// Such a reference is only meaningful within one module: the runtime reads it
// as a distance from this image's own rodata or type area. A symbol still
// sitting in the running program is not at any such distance, so it has to be
// copied into the image after all. In practice this is the garbage collection
// bitmaps and name tables that stack maps point at — data with no identity of
// its own, which is why copying it is harmless.
//
// A type descriptor is the exception. It has an identity, so it is never
// copied for this; the image refers to the running program's copy by an
// offset that reaches outside its own types (fgohotPinnedTypeOff).
//
// Only what this image contains can refer to anything, so the walk starts
// from that: the reachable symbols it lays out fresh, and the funcdata of its
// functions. It must not start from symbols dead code elimination dropped.
// The loader holds plenty of those, such as interface and shape types, and
// they refer to type descriptors by offset; copying a descriptor the running
// program already has gives the image a second descriptor for the same type,
// and code comparing descriptors by address, as a type assertion does, then
// tells values from the two generations apart (lsegal/forgo#246).
func fgohotUnpinSectionRelative(ctxt *Link) {
	ldr := ctxt.loader
	work := make([]loader.Sym, 0, len(fgohot.snap)-len(fgohot.isPinned))
	for s := range fgohot.snap {
		if !fgohot.isPinned[s] {
			work = append(work, s)
		}
	}
	// The stack maps and argument maps of every function this image contains
	// are copied into it wholesale, so they and anything they point at by
	// offset have to be part of the image too. They only become reachable
	// when the pclntab is generated, well after this, so the loop above does
	// not see them.
	var fd []loader.Sym
	for _, s := range ctxt.Textp {
		if fgohot.isPinned[s] {
			continue
		}
		fi := ldr.FuncInfo(s)
		if !fi.Valid() {
			continue
		}
		fi.Preload()
		for _, fdSym := range funcData(ldr, s, fi, 0, fd[:0]) {
			if fdSym == 0 {
				continue
			}
			if fgohot.isPinned[fdSym] {
				delete(fgohot.isPinned, fdSym)
				ldr.SetSymValue(fdSym, 0)
				ldr.SetAttrNotInSymbolTable(fdSym, false)
			}
			work = append(work, fdSym)
		}
	}

	for len(work) > 0 {
		s := work[len(work)-1]
		work = work[:len(work)-1]
		relocs := ldr.Relocs(s)
		for i := 0; i < relocs.Count(); i++ {
			r := relocs.At(i)
			rs := r.Sym()
			if rs == 0 || !fgohot.isPinned[rs] || !fgohotSectionRelative(r.Type()) {
				continue
			}
			if fgohotTypeOffReloc(r.Type()) && fgohotTypeDescriptor(fgohot.snap[rs]) {
				// A type descriptor keeps its identity: the image refers
				// to the running program's copy (fgohotPinnedTypeOff).
				continue
			}
			delete(fgohot.isPinned, rs)
			ldr.SetSymValue(rs, 0)
			ldr.SetAttrNotInSymbolTable(rs, false)
			work = append(work, rs)
		}
	}
}

// fgohotTypeDescriptor reports whether e, an entry of the snapshot, is a type
// descriptor, as opposed to the names, import paths and other data the
// compiler emits under the same type: prefix.
//
// A type descriptor is the type's identity: code compares descriptors by
// address, as a type assertion or a type switch does, so there is one per
// type in the process.
func fgohotTypeDescriptor(e *fgohotSym) bool {
	return e != nil && strings.HasPrefix(e.name, "type:") && !strings.HasPrefix(e.name, "type:.")
}

// fgohotTypeOffReloc reports whether a relocation of type t is resolved as an
// offset from the start of the types of the module that holds it, as the
// runtime resolves a typeOff (resolveTypeOff).
func fgohotTypeOffReloc(t objabi.RelocType) bool {
	switch t {
	case objabi.R_ADDROFF, objabi.R_WEAKADDROFF, objabi.R_METHODOFF:
		return true
	}
	return false
}

// fgohotPinnedTypeOff returns the offset at which this image refers to rs, a
// type descriptor it reuses from the running program, and whether rs is one.
//
// The runtime resolves a type offset found in this image from the start of
// this image's types, and finds a descriptor past either end of them in
// whichever module holds it (resolveTypeOff, fgohotTypeAt). So the offset is
// the distance from there to the running program's copy, which keeps the
// descriptor's identity: the new code builds, asserts and compares values
// with the very descriptor the running program uses.
func fgohotPinnedTypeOff(ldr *loader.Loader, rs loader.Sym) (int64, bool) {
	if !fgohotPinnedSym(rs) || !fgohotTypeDescriptor(fgohot.snap[rs]) {
		return 0, false
	}
	types := ldr.SymSect(ldr.Lookup("runtime.types", 0))
	if types == nil {
		return 0, false
	}
	return ldr.SymValue(rs) - int64(types.Vaddr), true
}

// fgohotPinnedSym reports whether s keeps an address it already has in the
// running program, and so must be left out of this image's layout.
func fgohotPinnedSym(s loader.Sym) bool {
	return fgohot.isPinned != nil && fgohot.isPinned[s]
}

// fgohotFinish writes out whatever this link owes: a record of its symbol
// table, a manifest for the agent, or both. It runs once addresses are final.
func fgohotFinish(ctxt *Link) {
	if fgohotRecording() {
		fgohotWriteRecord(ctxt, *flagFgoHotSyms)
	}
	if fgohotLinking() {
		fgohotWriteManifest(ctxt)
	}
}

// fgohotWriteRecord saves the address, contents digest and calling convention
// of every symbol in this link, so a later hot link can tell what is already
// in the running process and where.
func fgohotWriteRecord(ctxt *Link, path string) {
	f, err := os.Create(path)
	if err != nil {
		Exitf("hot reload: %v", err)
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	defer w.Flush()

	ldr := ctxt.loader
	syms := make([]loader.Sym, 0, len(fgohot.snap))
	for s := range fgohot.snap {
		syms = append(syms, s)
	}
	sort.Slice(syms, func(i, j int) bool { return syms[i] < syms[j] })

	fmt.Fprintln(w, "forgohot 1")
	for _, s := range syms {
		e := fgohot.snap[s]
		v := uint64(ldr.SymValue(s))
		if addr, ok := fgohot.stableText[s]; ok {
			// Fresh text is linked into a throwaway location in the reload
			// region. Calls enter through the original address forever, so
			// preserve that address even when dependency layout forced an
			// otherwise unchanged function into this image without a patch.
			v = addr
		}
		if v == 0 || ldr.AttrSpecial(s) {
			// Either never placed, or placed by hand — stack maps and the
			// like, whose "value" is an offset inside a generated container
			// rather than an address. Nothing a later link could reuse.
			continue
		}
		fmt.Fprintf(w, "%s\t%d\t%d\t%s\t%d\t%x\n", e.name, e.abi, e.kind, e.hash, e.args, v)
	}
}

// fgohotReadRecord parses a record written by fgohotWriteRecord.
func fgohotReadRecord(path string) (map[fgohotKey]*fgohotSym, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "forgohot ") {
		return nil, fmt.Errorf("%s is not a forgo hot reload symbol record", path)
	}
	out := make(map[fgohotKey]*fgohotSym, len(lines))
	for _, line := range lines[1:] {
		f := strings.Split(line, "\t")
		if len(f) != 6 {
			continue
		}
		abi, _ := strconv.Atoi(f[1])
		kind, _ := strconv.Atoi(f[2])
		args, _ := strconv.Atoi(f[4])
		addr, _ := strconv.ParseUint(f[5], 16, 64)
		e := &fgohotSym{
			name: f[0], abi: abi, kind: sym.SymKind(kind),
			hash: f[3], args: args, addr: addr,
		}
		out[fgohotIdentity(e)] = e
	}
	return out, nil
}

// fgohotWriteManifest tells the agent what to do with this image: which of the
// output file's segments to map where, where the moduledata is, which inits to
// run, which entry points to redirect, and which itab slots and method table
// entries to fill in.
func fgohotWriteManifest(ctxt *Link) {
	if *flagFgoHotManifest == "" {
		return
	}
	f, err := os.Create(*flagFgoHotManifest)
	if err != nil {
		Exitf("hot reload: %v", err)
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	defer w.Flush()

	ldr := ctxt.loader
	fmt.Fprintf(w, "moduledata %x\n", uint64(ldr.SymValue(ctxt.Moduledata)))
	for _, p := range fgohot.patches {
		if v := ldr.SymValue(p.sym); v != 0 {
			fmt.Fprintf(w, "patch %x %x # %s\n", p.old, uint64(v), p.name)
		}
	}
	for _, s := range fgohot.slots {
		prot := "r"
		if s.writable {
			prot = "rw"
		}
		if v := ldr.SymValue(s.sym); v != 0 {
			fmt.Fprintf(w, "slot %x %x %s # %s\n", s.addr, uint64(v+s.add), prot, ldr.SymName(s.sym))
		}
	}
	for _, s := range fgohot.methodOffs {
		prot := "r"
		if s.writable {
			prot = "rw"
		}
		base := "type"
		if s.text {
			base = "text"
		}
		if v := ldr.SymValue(s.sym); v != 0 {
			fmt.Fprintf(w, "methodoff %x %x %s %s # %s\n", s.addr, uint64(v+s.add), base, prot, ldr.SymName(s.sym))
		}
	}
	for _, s := range fgohot.newInitTasks {
		fmt.Fprintf(w, "newpkg %s\n", strings.TrimSuffix(ldr.SymName(s), "..inittask"))
	}
	for _, n := range fgohot.notes {
		fmt.Fprintf(w, "note %s\n", n)
	}
}
