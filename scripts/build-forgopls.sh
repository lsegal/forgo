#!/usr/bin/env bash
# Builds forgopls: gopls (golang.org/x/tools/gopls), compiled with the forgo
# toolchain so it links against this repo's patched go/parser, go/ast, and
# go/types (see src/go/types/expr.go and friends) instead of vanilla Go's —
# enough to parse and type-check ? and throw instead of erroring on them.
#
# That alone isn't sufficient: gopls also depends on x/tools packages that
# do their own hand-written, exhaustive switches over every known ast.Node
# type (distinct from go/ast.Walk, which this repo's go/ast/walk.go already
# handles) — go/ast/inspector (a fast AST walker gopls uses pervasively) and
# go/analysis/passes/unreachable (a vet-style check) are the two known so
# far; both hard-fail (panic, or log.Fatal — an outright process exit) on
# an unrecognized node type. This script patches a local copy of x/tools to
# add cases for *ast.TryExpr, *ast.ThrowStmt, *ast.PostfixIfStmt and
# *ast.WithStmt in both (plus *ast.EnumType and *ast.EnumVariant in the
# walker), and builds gopls against that patched copy via a
# go.mod replace directive. There may be other such switches elsewhere in x/tools not yet
# hit/patched; if forgopls dies with "internal error" or "unexpected
# node/statement type" pointing at one of these three from a different
# file, that file needs the same treatment — search x/tools for other
# exhaustive ast.Stmt/ast.Expr type switches with a default/panic case.
#
# It also vendors three forgo-specific quick-fix analyzers (source lives
# in forgopls/errtry, forgopls/comptimeconst, and forgopls/postfixif at
# the repo root, developed and tested standalone as their own Go module)
# into a similarly patched copy of the gopls module itself, and registers
# them in gopls' analyzer list — see the "forgo's own gopls analyzers"
# section below.
#
# Finally, it makes gopls type check an expanded copy of every package that
# declares or imports //fgo:macro functions, and transfer the types to the
# source, and pass macros and comptime functions on to importing packages: see
# the "//fgo:macro" section below. forgopls/macros_test.go and
# forgopls/library_test.go test the result.
#
# Usage:
#   GOROOT=/path/to/forgo GOTOOLCHAIN=local scripts/build-forgopls.sh [gopls version] [output path]
#
# Requires GOROOT to already point at a built forgo toolchain (bin/forgo).
set -euo pipefail

GOPLS_VERSION="${1:-v0.23.0}"
OUT="${2:-$GOROOT/bin/forgopls}"

if [ -z "${GOROOT:-}" ] || [ ! -x "$GOROOT/bin/forgo" ]; then
	echo "error: GOROOT must point at a built forgo toolchain (missing \$GOROOT/bin/forgo)" >&2
	exit 1
fi
export GOTOOLCHAIN=local
FORGO="$GOROOT/bin/forgo"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
cd "$WORK"

"$FORGO" mod init forgopls-build >/dev/null
"$FORGO" get "golang.org/x/tools/gopls@${GOPLS_VERSION}" >/dev/null

TOOLS_VERSION="$("$FORGO" list -m -f '{{.Version}}' golang.org/x/tools)"
TOOLS_SRC="$("$FORGO" list -m -f '{{.Dir}}' golang.org/x/tools)"
PATCHED="$WORK/x-tools-patched"
cp -R "$TOOLS_SRC" "$PATCHED"
chmod -R u+w "$PATCHED"

PYTHON="$(command -v python3 || command -v python)"

WALK_FILE="$PATCHED/go/ast/inspector/walk.go"
if ! grep -q 'ast.TryExpr' "$WALK_FILE"; then
	"$PYTHON" - "$WALK_FILE" <<'PYEOF'
import sys
path = sys.argv[1]
s = open(path, encoding="utf-8", newline="").read()

kv = "\tcase *ast.KeyValueExpr:\n\t\twalk(v, edge.KeyValueExpr_Key, -1, n.Key)\n\t\twalk(v, edge.KeyValueExpr_Value, -1, n.Value)\n"
assert kv in s, "KeyValueExpr case not found; x/tools/go/ast/inspector/walk.go layout may have changed"
s = s.replace(kv, kv + "\n\tcase *ast.TryExpr:\n\t\t// forgo: X?\n\t\twalk(v, edge.Invalid, -1, n.X)\n", 1)

ret = "\tcase *ast.ReturnStmt:\n\t\twalkList(v, edge.ReturnStmt_Results, n.Results)\n"
assert ret in s, "ReturnStmt case not found; x/tools/go/ast/inspector/walk.go layout may have changed"
s = s.replace(
    ret,
    ret
    + "\n\tcase *ast.ThrowStmt:\n\t\t// forgo: throw X\n\t\twalk(v, edge.Invalid, -1, n.X)\n"
    + "\n\tcase *ast.PostfixIfStmt:\n\t\t// forgo: STMT if COND\n\t\twalk(v, edge.Invalid, -1, n.Stmt)\n\t\twalk(v, edge.Invalid, -1, n.Cond)\n"
    + "\n\tcase *ast.WithStmt:\n\t\t// forgo: with NAME := VALUE { BODY }\n\t\twalk(v, edge.Invalid, -1, n.Name)\n\t\twalk(v, edge.Invalid, -1, n.Value)\n\t\twalk(v, edge.Invalid, -1, n.Body)\n"
    + "\n\tcase *ast.EnumType:\n\t\t// forgo: enum { VARIANTS }\n\t\twalkList(v, edge.Invalid, n.Variants)\n"
    + "\n\tcase *ast.EnumVariant:\n\t\t// forgo: NAME(PARAMS)\n\t\twalk(v, edge.Invalid, -1, n.Name)\n\t\tif n.Params != nil {\n\t\t\twalk(v, edge.Invalid, -1, n.Params)\n\t\t}\n",
    1,
)

leaf = "\tcase *ast.BadExpr, *ast.Ident, *ast.BasicLit:\n\t\t// nothing to do\n"
assert leaf in s, "BasicLit case not found; x/tools/go/ast/inspector/walk.go layout may have changed"
s = s.replace(
    leaf,
    "\tcase *ast.BadExpr, *ast.Ident:\n\t\t// nothing to do\n"
    + "\n\tcase *ast.BasicLit:\n\t\t// forgo: ${X}\n\t\twalkList(v, edge.Invalid, n.Holes)\n",
    1,
)

open(path, "w", encoding="utf-8", newline="").write(s)
PYEOF
	echo "patched $WALK_FILE for TryExpr/ThrowStmt/PostfixIfStmt/WithStmt/EnumType"
fi

# The same for the tokens of a string literal with holes: those around them.
"$PYTHON" - "$PATCHED/go/ast/astutil/enclosing.go" <<'PYEOF'
import sys
path = sys.argv[1]
s = open(path, encoding="utf-8", newline="").read()
lit = "\tcase *ast.BasicLit:\n\t\tchildren = append(children,\n\t\t\ttok(n.ValuePos, len(n.Value)))\n"
assert lit in s, "BasicLit case not found; x/tools/go/ast/astutil/enclosing.go layout may have changed"
s = s.replace(
    lit,
    """\
	case *ast.BasicLit:
		pos := n.ValuePos
		for _, h := range n.Holes {
			children = append(children, tok(pos, int(h.Pos()-pos)))
			pos = h.End()
		}
		children = append(children, tok(pos, int(n.End()-pos)))
""",
    1,
)
open(path, "w", encoding="utf-8", newline="").write(s)
PYEOF

UNREACHABLE_FILE="$PATCHED/go/analysis/passes/unreachable/unreachable.go"
if ! grep -q 'ast.ThrowStmt' "$UNREACHABLE_FILE"; then
	"$PYTHON" - "$UNREACHABLE_FILE" <<'PYEOF'
import sys
path = sys.argv[1]
s = open(path, encoding="utf-8", newline="").read()

labels = "\tcase *ast.AssignStmt,\n\t\t*ast.BadStmt,\n\t\t*ast.DeclStmt,\n\t\t*ast.DeferStmt,\n\t\t*ast.EmptyStmt,\n\t\t*ast.ExprStmt,\n\t\t*ast.GoStmt,\n\t\t*ast.IncDecStmt,\n\t\t*ast.ReturnStmt,\n\t\t*ast.SendStmt:\n\t\t// no statements inside\n"
assert labels in s, "findLabels leaf-statement case not found; x/tools/go/analysis/passes/unreachable/unreachable.go layout may have changed"
s = s.replace(
    labels,
    labels.replace("*ast.SendStmt:", "*ast.SendStmt,\n\t\t*ast.ThrowStmt:"),  # forgo: throw X has no statements inside, like return
    1,
)

# forgo: STMT if COND is conditional, like a plain "if COND { STMT }" with
# no else -- it has one nested statement (unlike throw/return, which are
# leaves) and doesn't always transfer control (unlike throw), so it needs
# its own cases in both passes rather than joining the leaf-statement list
# above. findLabels must still recurse into the wrapped statement to find
# any nested labels/breaks it contains.
findlabels_if = "\tcase *ast.IfStmt:\n\t\td.findLabels(x.Body)\n\t\tif x.Else != nil {\n\t\t\td.findLabels(x.Else)\n\t\t}\n"
assert findlabels_if in s, "findLabels IfStmt case not found; x/tools/go/analysis/passes/unreachable/unreachable.go layout may have changed"
s = s.replace(findlabels_if, findlabels_if + "\n\tcase *ast.PostfixIfStmt:\n\t\td.findLabels(x.Stmt)\n\n\tcase *ast.WithStmt:\n\t\td.findLabels(x.Body)\n", 1)

dead = "\tcase *ast.ReturnStmt:\n\t\td.reachable = false\n"
assert dead in s, "findDead ReturnStmt case not found; x/tools/go/analysis/passes/unreachable/unreachable.go layout may have changed"
s = s.replace(dead, dead + "\n\tcase *ast.ThrowStmt:\n\t\t// forgo: throw X always transfers control, like return\n\t\td.reachable = false\n\n\tcase *ast.WithStmt:\n\t\t// forgo: with runs its body, a block\n\t\td.findDead(x.Body)\n", 1)

# findDead's *ast.IfStmt case (with an Else) is a multi-line block, not a
# single fixed-text case like the others above, so match on its header line
# and insert PostfixIfStmt's own case (no-else "if" semantics: code after it
# is reachable regardless of whether the wrapped statement dead-ends) right
# before it instead of trying to reuse its body verbatim.
finddead_if_header = "\tcase *ast.IfStmt:\n\t\td.findDead(x.Body)\n"
assert finddead_if_header in s, "findDead IfStmt case not found; x/tools/go/analysis/passes/unreachable/unreachable.go layout may have changed"
s = s.replace(
    finddead_if_header,
    "\tcase *ast.PostfixIfStmt:\n\t\td.findDead(x.Stmt)\n\t\td.reachable = true // might not have executed\n\n"
    + finddead_if_header,
    1,
)

open(path, "w", encoding="utf-8", newline="").write(s)
PYEOF
	echo "patched $UNREACHABLE_FILE for ThrowStmt/PostfixIfStmt"
fi

COPYLOCK_FILE="$PATCHED/go/analysis/passes/copylock/copylock.go"
if ! grep -q 'fgo:"nogc"' "$COPYLOCK_FILE"; then
	"$PYTHON" - "$COPYLOCK_FILE" <<'PYEOF'
import sys
path = sys.argv[1]
s = open(path, encoding="utf-8", newline="").read()

# forgo: a struct holding a field tagged fgo:"nogc" must not be copied
# (the compiler rejects it); report copies the way copylocks reports
# copies of locks.
loop = "\tnfields := styp.NumFields()\n\tfor i := range nfields {\n\t\tftyp := styp.Field(i).Type()\n"
assert loop in s, "copylock lockPath field loop not found; x/tools/go/analysis/passes/copylock/copylock.go layout may have changed"
s = s.replace(
    loop,
    "\tnfields := styp.NumFields()\n\tfor i := range nfields {\n"
    + "\t\tif reflect.StructTag(styp.Tag(i)).Get(\"fgo\") == \"nogc\" {\n"
    + "\t\t\treturn []string{typ.String() + \".\" + styp.Field(i).Name() + ` (fgo:\"nogc\")`}\n\t\t}\n"
    + "\t\tftyp := styp.Field(i).Type()\n",
    1,
)
s = s.replace("import (\n", "import (\n\t\"reflect\"\n", 1)
open(path, "w", encoding="utf-8", newline="").write(s)
PYEOF
	echo "patched $COPYLOCK_FILE for fgo:\"nogc\" fields"
fi

# gopls loads packages by running "go list" and friends, but a forgo
# toolchain's go command is bin/forgo (make.bash renames it), so a plain
# "go" finds nothing, or another Go installation on PATH that knows
# nothing of .fgo files ("no package metadata for file"). Run
# $GOROOT/bin/forgo if it exists, else forgo on PATH, else go.
INVOKE_FILE="$PATCHED/internal/gocommand/invoke.go"
if ! grep -q 'forgoCommand' "$INVOKE_FILE"; then
	"$PYTHON" - "$INVOKE_FILE" <<'PYEOF'
import sys
path = sys.argv[1]
s = open(path, encoding="utf-8", newline="").read()

call = '\tcmd := exec.Command("go", goArgs...)\n'
assert call in s, 'exec.Command("go", goArgs...) not found; x/tools/internal/gocommand/invoke.go layout may have changed'
s = s.replace(call, '\tcmd := exec.Command(forgoCommand(), goArgs...)\n', 1)
s += '''
// forgoCommand returns the go command to run: forgo's is bin/forgo.
func forgoCommand() string {
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	if goroot := os.Getenv("GOROOT"); goroot != "" {
		if p := filepath.Join(goroot, "bin", "forgo"+exe); fileExists(p) {
			return p
		}
	}
	if p, err := exec.LookPath("forgo"); err == nil {
		return p
	}
	return "go"
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
'''
for imp in ('"os"', '"path/filepath"', '"runtime"'):
	if '\t' + imp + '\n' not in s:
		s = s.replace('import (\n', 'import (\n\t' + imp + '\n', 1)
open(path, "w", encoding="utf-8", newline="").write(s)
PYEOF
	echo "patched $INVOKE_FILE to run forgo"
fi

# gopls passes type information between packages in its own export data. It
# must include what the expansions of a package's macros refer to, exported or
# not, and constants that //fgo:comptime functions return that are structs,
# maps or slices, which it would panic on.
"$PYTHON" - "$PATCHED/internal/gcimporter" <<'PYEOF'
import os, sys

def patch(file, *edits):
    path = os.path.join(sys.argv[1], file)
    s = open(path, encoding="utf-8", newline="").read()
    for old, new in edits:
        assert old in s, "%r not found; x/tools/internal/gcimporter/%s layout may have changed" % (old, file)
        s = s.replace(old, new, 1)
    open(path, "w", encoding="utf-8", newline="").write(s)

push = """\
			if token.IsExported(name) {
				p.pushDecl(scope.Lookup(name))
			}
		}
"""
switch = "\tswitch b := typ.Underlying().(*types.Basic); b.Info() & types.IsConstType {\n"
patch(
    "iexport.go",
    (
        push,
        push
        + """\
		if shallow && ForgoRefs != nil {
			for _, name := range ForgoRefs(pkg) {
				if obj := scope.Lookup(name); obj != nil {
					p.pushDecl(obj)
				}
			}
		}
""",
    ),
    (
        switch,
        """\
	if v.Kind() == constant.Composite {
		w.forgoComposite(v)
		return
	}

"""
        + switch,
    ),
)
patch(
    "iimport.go",
    ("\t\t_ = constant.Kind(r.int64())\n\t}\n", "\t\tif constant.Kind(r.int64()) == constant.Composite {\n\t\t\treturn typ, r.forgoComposite()\n\t\t}\n\t}\n"),
)
PYEOF
cat >"$PATCHED/internal/gcimporter/forgo.go" <<'GOEOF'
package gcimporter

import (
	"go/constant"
	"go/types"
)

// ForgoRefs returns the names of the declarations of pkg that shallow export
// data must have in addition to the exported ones.
var ForgoRefs func(pkg *types.Package) []string

// forgoComposite writes v, a struct, map or slice.
func (w *exportWriter) forgoComposite(v constant.Value) {
	isArray := constant.CompositeIsArray(v)
	w.bool(isArray)
	if isArray {
		elems := constant.CompositeElems(v)
		w.uint64(uint64(len(elems)))
		for _, e := range elems {
			w.forgoElem(e)
		}
		return
	}
	keys := constant.CompositeKeys(v)
	w.uint64(uint64(len(keys)))
	for _, k := range keys {
		f, _ := constant.CompositeField(v, k)
		w.string(k)
		w.forgoElem(f)
	}
}

func (w *exportWriter) forgoElem(v constant.Value) {
	// The type only tells how the value is written.
	kind := types.Invalid
	switch v.Kind() {
	case constant.Bool:
		kind = types.UntypedBool
	case constant.String:
		kind = types.UntypedString
	case constant.Int:
		kind = types.UntypedInt
	case constant.Float:
		kind = types.UntypedFloat
	case constant.Complex:
		kind = types.UntypedComplex
	}
	w.value(types.Typ[kind], v)
}

// forgoComposite is the inverse of exportWriter.forgoComposite.
func (r *importReader) forgoComposite() constant.Value {
	isArray := r.bool()
	n := r.uint64()
	if isArray {
		elems := make([]constant.Value, n)
		for i := range elems {
			_, elems[i] = r.value()
		}
		return constant.MakeCompositeArray(elems)
	}
	keys := make([]string, n)
	fields := make(map[string]constant.Value, n)
	for i := range keys {
		keys[i] = r.string()
		_, fields[keys[i]] = r.value()
	}
	return constant.MakeCompositeStruct(keys, fields)
}
GOEOF
echo "patched $PATCHED/internal/gcimporter for macros and comptime constants"

"$FORGO" mod edit -replace "golang.org/x/tools@${TOOLS_VERSION}=${PATCHED}"

# Register forgo's own gopls analyzers (see forgopls/errtry and
# forgopls/comptimeconst at the repo root, which are developed and tested
# standalone as their own module) as suggested-fix quick fixes: one for
# converting a manual "if err != nil { return zero..., err }" check to "?"
# (AGENTS.md rule 1), one for suggesting "//fgo:comptime" on a function
# used to compute a package-level "var" from constant arguments (AGENTS.md
# rule 2). This vendors their source into a patched copy of the gopls
# module (gopls is itself a nested module inside x/tools, so it needs the
# same copy-patch-replace treatment as x/tools above) and wires them into
# gopls' analyzer registry.
GOPLS_SRC="$("$FORGO" list -m -f '{{.Dir}}' golang.org/x/tools/gopls)"
PATCHED_GOPLS="$WORK/gopls-patched"
cp -R "$GOPLS_SRC" "$PATCHED_GOPLS"
chmod -R u+w "$PATCHED_GOPLS"

mkdir -p "$PATCHED_GOPLS/internal/analysis/errtry" "$PATCHED_GOPLS/internal/analysis/comptimeconst" "$PATCHED_GOPLS/internal/analysis/postfixif"
cp "$REPO_ROOT/forgopls/errtry/errtry.go" "$PATCHED_GOPLS/internal/analysis/errtry/"
cp "$REPO_ROOT/forgopls/comptimeconst/comptimeconst.go" "$PATCHED_GOPLS/internal/analysis/comptimeconst/"
cp "$REPO_ROOT/forgopls/postfixif/postfixif.go" "$PATCHED_GOPLS/internal/analysis/postfixif/"

ANALYSIS_FILE="$PATCHED_GOPLS/internal/settings/analysis.go"
if ! grep -q 'analysis/errtry' "$ANALYSIS_FILE"; then
	"$PYTHON" - "$ANALYSIS_FILE" <<'PYEOF'
import sys
path = sys.argv[1]
s = open(path, encoding="utf-8", newline="").read()

deprecated_import = '\t"golang.org/x/tools/gopls/internal/analysis/deprecated"\n'
assert deprecated_import in s, "deprecated import not found; gopls/internal/settings/analysis.go layout may have changed"
s = s.replace(deprecated_import, '\t"golang.org/x/tools/gopls/internal/analysis/comptimeconst"\n' + deprecated_import, 1)

fillreturns_import = '\t"golang.org/x/tools/gopls/internal/analysis/fillreturns"\n'
assert fillreturns_import in s, "fillreturns import not found; gopls/internal/settings/analysis.go layout may have changed"
s = s.replace(fillreturns_import, '\t"golang.org/x/tools/gopls/internal/analysis/errtry"\n' + fillreturns_import, 1)

nonewvars_import = '\t"golang.org/x/tools/gopls/internal/analysis/nonewvars"\n'
assert nonewvars_import in s, "nonewvars import not found; gopls/internal/settings/analysis.go layout may have changed"
s = s.replace(nonewvars_import, '\t"golang.org/x/tools/gopls/internal/analysis/postfixif"\n' + nonewvars_import, 1)

unusedwrite = '{analyzer: unusedwrite.Analyzer, severity: protocol.SeverityInformation}, // uses go/ssa\n'
assert unusedwrite in s, "unusedwrite entry not found; gopls/internal/settings/analysis.go layout may have changed"
forgo_entries = (
	'\n\t\t// forgo-specific suggestions (not part of upstream gopls; see AGENTS.md)\n'
	'\t\t{analyzer: errtry.Analyzer, severity: protocol.SeverityHint},\n'
	'\t\t{analyzer: comptimeconst.Analyzer, severity: protocol.SeverityHint},\n'
	'\t\t{analyzer: postfixif.Analyzer, severity: protocol.SeverityHint},\n'
)
s = s.replace(unusedwrite, unusedwrite + forgo_entries, 1)

open(path, "w", encoding="utf-8", newline="").write(s)
PYEOF
	echo "patched $ANALYSIS_FILE to register errtry/comptimeconst/postfixif"
fi

# //fgo:macro: gopls type checks an expanded copy of a package's files, then
# src/internal/forgo/macrotypes transfers the types, objects and errors to the
# source files, which every editing feature keeps using. Analyzers run on the
# expanded files, as in go vet.
#
# gopls can't import the standard library's internal packages, and a copy of
# them would not do: typed macros expand while go/types type checks, and
# go/types only knows its own internal/forgo. So build gopls with an overlay
# that adds a package to the standard library, forgopls/macros, which has what
# gopls needs of them. The overlay changes no files in GOROOT.
#
# The macros and comptime functions importers can run (internal/fgoeval's
# Library) are in a field of *types.Package, where go/types looks for them.
# gopls gets them from the source of a package, and keeps them along with its
# export data.
cat >"$WORK/macros.go" <<'GOEOF'
// Package macros has the parts of the standard library's internal packages
// that forgopls uses.
package macros

import (
	"go/types"
	"internal/fgoeval"
	"internal/forgo"
	"internal/forgo/macrotypes"
)

type (
	Package    = macrotypes.Package
	SourceFile = forgo.SourceFile
	Inputs     = fgoeval.Inputs
	Input      = fgoeval.Input
)

const (
	OpDir        = fgoeval.OpDir
	StateMissing = fgoeval.StateMissing
)

var (
	HasMacros     = macrotypes.HasMacros
	Expand        = macrotypes.Expand
	Libraries     = macrotypes.Libraries
	DeclareMacros = macrotypes.DeclareMacros
	LibraryErrors = macrotypes.LibraryErrors
	TrackInputs   = macrotypes.TrackInputs

	DecodeLibraries = fgoeval.DecodeLibraries
	SplitQualified  = fgoeval.SplitQualified
)

func SetPackageLibraries(pkg *types.Package, data string) { forgo.SetPackageLibraries(pkg, data) }

func PackageLibraries(pkg *types.Package) string { return forgo.PackageLibraries(pkg) }
GOEOF
"$PYTHON" - "$GOROOT/src/forgopls/macros/macros.go" "$WORK/macros.go" >"$WORK/overlay.json" <<'PYEOF'
import json, sys
print(json.dumps({"Replace": {sys.argv[1]: sys.argv[2]}}))
PYEOF
cat >"$PATCHED_GOPLS/internal/cache/macros.go" <<'GOEOF'
package cache

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"forgopls/macros"
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/gopls/internal/cache/parsego"
	"golang.org/x/tools/gopls/internal/cache/typerefs"
	"golang.org/x/tools/gopls/internal/file"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/settings"
	"golang.org/x/tools/gopls/internal/util/bug"
	"golang.org/x/tools/internal/gcimporter"
)

func init() {
	// Packages that pass a library on refer to the package it is from, so
	// each package only has to export its own declarations.
	gcimporter.ForgoRefs = func(pkg *types.Package) (names []string) {
		libs, _ := macros.DecodeLibraries(macros.PackageLibraries(pkg))
		for _, lib := range libs {
			for _, ref := range lib.Refs {
				if path, name, _ := macros.SplitQualified(ref); path == pkg.Path() {
					names = append(names, name)
				}
			}
		}
		return names
	}
}

// hasForgoFuncs reports whether fhs may declare macros or comptime functions.
func hasForgoFuncs(fhs ...file.Handle) bool {
	for _, fh := range fhs {
		content, err := fh.Content()
		if err == nil && (bytes.Contains(content, []byte("//fgo:macro")) || bytes.Contains(content, []byte("//fgo:comptime"))) {
			return true
		}
	}
	return false
}

// setLibraries makes the macros and comptime functions in pgfs, the files of
// pkg, available to its importers.
func setLibraries(fset *token.FileSet, pkg *types.Package, pgfs []*parsego.File, imp types.Importer) {
	files := make([]macros.SourceFile, len(pgfs))
	for i, pgf := range pgfs {
		files[i] = macros.SourceFile{File: pgf.File, Src: pgf.Src}
	}
	macros.SetPackageLibraries(pkg, macros.Libraries(fset, pkg.Path(), files, imp))
}

// declareMacros calls [setLibraries] and makes files, the syntax trees of
// pgfs, ready for type checking for import.
func declareMacros(fset *token.FileSet, pkg *types.Package, pgfs []*parsego.File, files []*ast.File, imp types.Importer) {
	setLibraries(fset, pkg, pgfs, imp)
	macros.DeclareMacros(files)
}

// exportPackage returns the export data of pkg, followed by its libraries and
// their length.
func exportPackage(fset *token.FileSet, pkg *types.Package) ([]byte, error) {
	data, err := gcimporter.IExportShallow(fset, pkg, bug.Reportf)
	if err != nil {
		return nil, err
	}
	libs := macros.PackageLibraries(pkg)
	data = append(data, libs...)
	return binary.LittleEndian.AppendUint64(data, uint64(len(libs))), nil
}

// splitExport returns the parts of what exportPackage returned.
func splitExport(data []byte) (export []byte, libs string, err error) {
	end := len(data) - 8
	if end < 0 {
		return nil, "", errors.New("invalid export data")
	}
	n := binary.LittleEndian.Uint64(data[end:])
	if n > uint64(end) {
		return nil, "", errors.New("invalid export data")
	}
	start := end - int(n)
	return data[:start], string(data[start:end]), nil
}

// importLibraries makes libs available to importers of pkg, along with the
// packages they refer to. The type checker looks for those among the imports
// of pkg, but export data only has the ones that pkg's own declarations need.
func (b *typeCheckBatch) importLibraries(ctx context.Context, pkg *types.Package, libs string, lookup func(PackagePath) (id, altID PackageID)) error {
	if libs == "" {
		return nil
	}
	decoded, err := macros.DecodeLibraries(libs)
	if err != nil {
		return err
	}
	imports := pkg.Imports()
	imported := map[string]bool{pkg.Path(): true, "unsafe": true}
	for _, imp := range imports {
		imported[imp.Path()] = true
	}
	for _, lib := range decoded {
		for _, path := range lib.Imports {
			if imported[path] {
				continue
			}
			imported[path] = true
			id, alt := lookup(PackagePath(path))
			if id == "" || alt != "" {
				continue
			}
			imp, err := b.getImportPackage(ctx, id)
			if err != nil {
				return err
			}
			imports = append(imports, imp)
		}
	}
	pkg.SetImports(imports)
	macros.SetPackageLibraries(pkg, libs)
	return nil
}

// libraryDeps returns all packages that n depends on if it has macros or
// comptime functions, and nil otherwise. What such a function does in an
// importing package can depend on any of them, while the symbol reference
// graph leaves out function bodies.
func (b *packageHandleBuilder) libraryDeps(n *handleNode) *typerefs.PackageSet {
	b.transitiveRefsMu.Lock()
	defer b.transitiveRefsMu.Unlock()
	return b.libraryDepsLocked(n)
}

func (b *packageHandleBuilder) libraryDepsLocked(n *handleNode) *typerefs.PackageSet {
	if !n.ph.hasForgoFuncs {
		return nil
	}
	var deps func(n *handleNode) *typerefs.PackageSet
	deps = func(n *handleNode) *typerefs.PackageSet {
		set := b.allDeps[n.idxID]
		if set == nil {
			set = b.s.view.pkgIndex.NewSet()
			b.allDeps[n.idxID] = set
			for _, succ := range n.succs {
				set.Add(succ.idxID)
				set.Union(deps(succ))
			}
		}
		return set
	}
	return deps(n)
}

// adjustMacroDiagnostic makes d, which a found in files with macro calls
// expanded, apply to the source. It reports whether d is worth showing: a
// hint about a macro's own code is of no use to its callers, and neither is
// anything about the code of another package's macro, which go vet leaves out
// too.
func adjustMacroDiagnostic(expanded *macros.Package, a *analysis.Analyzer, d *analysis.Diagnostic) bool {
	if expanded.InLibrary(d.Pos) || a.Name == "unusedfunc" && expanded.UsedByMacro(d.Pos, d.End) {
		return false
	}
	var inMacro bool
	d.Pos, d.End, inMacro = expanded.Range(d.Pos, d.Pos, max(d.Pos, d.End))
	if inMacro {
		for _, sa := range settings.AllAnalyzers {
			if sa.Analyzer() == a && sa.Severity() > protocol.SeverityWarning {
				return false
			}
		}
	}
	for i := range d.Related {
		r := &d.Related[i]
		r.Pos, r.End, _ = expanded.Range(r.Pos, r.Pos, max(r.Pos, r.End))
	}
	// Edits computed from the expansion can't be applied to a macro call.
	for _, fix := range d.SuggestedFixes {
		for _, edit := range fix.TextEdits {
			if expanded.Overlaps(edit.Pos, edit.End) {
				d.SuggestedFixes = nil
				return true
			}
		}
	}
	return true
}
GOEOF
cat >"$PATCHED_GOPLS/internal/golang/holes.go" <<'GOEOF'
package golang

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ast/astutil"
	"golang.org/x/tools/gopls/internal/cache"
	"golang.org/x/tools/gopls/internal/cache/parsego"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/internal/refactor"
)

// This file has what changing signatures needs for string literals with holes
// (ast.BasicLit.Holes).

func hasHoles(f *ast.File) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		found = found || ok && len(lit.Holes) > 0
		return !found
	})
	return found
}

// escapeEdits returns edits, which replace calls in f, with the escapes that
// the literals around them need. src is the source of f.
func escapeEdits(fset *token.FileSet, f *ast.File, src []byte, edits []refactor.Edit) ([]refactor.Edit, error) {
	edits = slices.Clone(edits)
	for i := range edits {
		e := &edits[i]
		var lits []*ast.BasicLit // around e, outermost first
		ast.Inspect(f, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok {
				for _, h := range lit.Holes {
					if h.Pos() <= e.Pos && e.End <= h.End() {
						lits = append(lits, lit)
					}
				}
			}
			return true
		})
		if len(lits) == 0 {
			continue
		}
		fail := func(why string) error {
			return fmt.Errorf("%v: can't rewrite this call in a string: %s", fset.Position(e.Pos), why)
		}
		if src[e.End-f.FileStart-1] != ')' {
			return nil, fail("its closing parenthesis is an escape sequence")
		}
		text := string(e.NewText)
		for _, lit := range slices.Backward(lits) {
			if lit.Value[0] != '`' {
				text = strconv.Quote(text)
				text = text[1 : len(text)-1]
			} else if strings.ContainsAny(text, "`\r") {
				return nil, fail("the new code can't be written in a raw string")
			}
		}
		e.NewText = []byte(text)
	}
	return edits, nil
}

// parseContents parses those of contents that are files of pkg.
func parseContents(pkg *cache.Package, contents map[protocol.DocumentURI][]byte) (map[protocol.DocumentURI]*ast.File, error) {
	files := make(map[protocol.DocumentURI]*ast.File)
	for _, pgf := range pkg.CompiledGoFiles() {
		if src, ok := contents[pgf.URI]; ok {
			f, err := parser.ParseFile(pkg.FileSet(), pgf.URI.Path(), src, parser.ParseComments)
			if err != nil {
				return nil, fmt.Errorf("parsing rewritten file: %v", err)
			}
			files[pgf.URI] = f
		}
	}
	return files, nil
}

// removeUnusedImports returns the content of the file of pkg at uri without
// the imports that are not used if the files of pkg have the given contents.
// Only type checking finds that out: an import can be used in a hole, which is
// just text to the functions that go by syntax.
func removeUnusedImports(pkg *cache.Package, contents map[protocol.DocumentURI][]byte, uri protocol.DocumentURI) ([]byte, error) {
	files, err := parseContents(pkg, contents)
	if err != nil {
		return nil, err
	}
	f := files[uri]
	var unused []*ast.ImportSpec
	_, _, err = reTypeCheck(func(string, ...any) {}, pkg, files, true, func(err error) {
		if err, ok := err.(types.Error); ok && err.Soft {
			for _, spec := range f.Imports {
				if spec.Pos() <= err.Pos && err.Pos < spec.End() {
					unused = append(unused, spec)
				}
			}
		}
	})
	if err != nil || len(unused) == 0 {
		return contents[uri], err
	}
	for _, spec := range unused {
		name := ""
		if spec.Name != nil {
			name = spec.Name.Name
		}
		path, _ := strconv.Unquote(spec.Path.Value)
		astutil.DeleteNamedImport(pkg.FileSet(), f, name, path)
	}
	var out bytes.Buffer
	err = format.Node(&out, pkg.FileSet(), f)
	return out.Bytes(), err
}

// checkHoles completes contents, the files that changing the signature of a
// function in pgf rewrote, if pkg, which pgf is a file of, has holes. Macros
// can do anything with those, so it also checks that pkg is still valid.
func checkHoles(pkg *cache.Package, pgf *parsego.File, contents map[protocol.DocumentURI][]byte) error {
	if !slices.ContainsFunc(pkg.CompiledGoFiles(), func(pgf *parsego.File) bool { return hasHoles(pgf.File) }) {
		return nil
	}
	if hasHoles(pgf.File) {
		src, err := removeUnusedImports(pkg, contents, pgf.URI)
		if err != nil {
			return err
		}
		contents[pgf.URI] = src
	}
	files, err := parseContents(pkg, contents)
	if err != nil {
		return err
	}
	_, _, err = reTypeCheck(func(string, ...any) {}, pkg, files, false)
	return err
}
GOEOF
cat >"$PATCHED_GOPLS/internal/cache/comptime.go" <<'GOEOF'
package cache

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"forgopls/macros"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/gopls/internal/file"
	"golang.org/x/tools/gopls/internal/filecache"
	"golang.org/x/tools/gopls/internal/protocol"
	"golang.org/x/tools/gopls/internal/util/pathutil"
	"golang.org/x/tools/internal/event"
)

// What comptime code reads with comptime/embed is an input of type checking,
// like the source files. But which files that are is only known afterwards, so
// they can't be part of a package handle's key. Instead, each type checked
// package has a list of the inputs that it and the packages it imports used,
// with the state each was in. The list is in the file cache under the
// package's key. The package's results are there under a key made from that
// key and the list. To find them, get the list, replace the states by the
// current ones, and make the key from that (see lookup).
//
// So no result is found unless every input that it depends on is as it was. A
// package without a list is type checked. One that can't reach comptime/embed
// reads no files, and has no list: its results are under its own key.
const (
	inputsKind       = "comptimeinputs" // lists of checkPackage
	importInputsKind = "comptimeimport" // lists of checkPackageForImport, which ignores function bodies
)

type comptimeInput = macros.Input

func comptimeHash(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// withInputs returns the key for what was computed from inputs and what key
// covers.
func withInputs(key file.Hash, inputs []comptimeInput) file.Hash {
	if len(inputs) == 0 {
		return key
	}
	h := sha256.New()
	h.Write(key[:])
	for _, in := range inputs {
		fmt.Fprintf(h, "%s %q %q\n", in.Op, in.Path, in.State)
	}
	var hash file.Hash
	h.Sum(hash[:0])
	return hash
}

// sortInputs returns inputs in the order withInputs needs.
func sortInputs(inputs []comptimeInput) []comptimeInput {
	slices.SortFunc(inputs, func(a, b comptimeInput) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Op, b.Op), cmp.Compare(a.State, b.State))
	})
	return slices.Compact(inputs)
}

func decodeInputs(data []byte) []comptimeInput {
	var inputs []comptimeInput
	if err := json.Unmarshal(data, &inputs); err != nil {
		// Impossible: the file cache verifies its contents. This is not a
		// state anything has.
		return []comptimeInput{{Op: "invalid"}}
	}
	return inputs
}

// storeInputs stores the list for ph, if it needs one. The results must be in
// the file cache already.
func storeInputs(ctx context.Context, kind string, ph *packageHandle, inputs []comptimeInput) {
	if !ph.mayReadFiles {
		return
	}
	data, err := json.Marshal(inputs)
	if err == nil {
		err = filecache.Set(kind, ph.key, data)
	}
	if err != nil {
		event.Error(ctx, fmt.Sprintf("storing comptime inputs for %s", ph.mp.ID), err)
	}
}

// A comptimeTracker knows the inputs of packages. Each snapshot has its own,
// which looks at each input once.
type comptimeTracker struct {
	known *knownInputs // shared by the snapshots of a view

	mu     sync.Mutex
	states map[comptimeInput]string // by Op and Path
}

// knownInputs has the last known inputs of each package that may have any, by
// the kind of list.
type knownInputs struct {
	mu       sync.Mutex
	packages map[PackageID]map[string][]comptimeInput
}

func newComptimeTracker() *comptimeTracker {
	return &comptimeTracker{known: &knownInputs{packages: make(map[PackageID]map[string][]comptimeInput)}}
}

// next returns the tracker for the next snapshot.
func (t *comptimeTracker) next() *comptimeTracker { return &comptimeTracker{known: t.known} }

func (t *comptimeTracker) setState(in comptimeInput) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.states == nil {
		t.states = make(map[comptimeInput]string)
	}
	t.states[comptimeInput{Op: in.Op, Path: in.Path}] = in.State
}

// current returns inputs with the states they are in now.
func (t *comptimeTracker) current(inputs []comptimeInput) []comptimeInput {
	if len(inputs) == 0 {
		return nil
	}
	list := make([]comptimeInput, len(inputs))
	for i, in := range inputs {
		t.mu.Lock()
		state, ok := t.states[comptimeInput{Op: in.Op, Path: in.Path}]
		t.mu.Unlock()
		if ok {
			in.State = state
		} else {
			cwd, _ := os.Getwd()
			in = in.Current("", cwd, comptimeHash)
			t.setState(in)
		}
		list[i] = in
	}
	return sortInputs(list)
}

// lookup returns ph's list of the given kind, with the current states. It
// reports whether there is one, or ph needs none.
func (t *comptimeTracker) lookup(ph *packageHandle, kind string) ([]comptimeInput, bool) {
	if !ph.mayReadFiles {
		return nil, true
	}
	inputs, ok := filecache.GetOrFatal(kind, ph.key, decodeInputs)
	if !ok {
		return nil, false
	}
	inputs = t.current(inputs)
	t.known.set(ph.mp.ID, kind, inputs)
	return inputs, true
}

// cachedResult is filecache.GetOrFatal for the results of type checking ph.
func cachedResult[T any](t *comptimeTracker, kind string, ph *packageHandle, decode func([]byte) T) (T, bool) {
	inputs, ok := t.lookup(ph, inputsKind)
	if !ok {
		return *new(T), false
	}
	return filecache.GetOrFatal(kind, withInputs(ph.key, inputs), decode)
}

// track has cfg record what comptime code reads while ph is type checked with
// it. It returns nil if that can't be anything.
func track(ph *packageHandle, cfg *types.Config) *macros.Inputs {
	if !ph.mayReadFiles {
		return nil
	}
	return macros.TrackInputs(cfg, comptimeHash)
}

// finish returns ph's list of the given kind, after type checking it. Own is
// what track returned, and imported has the inputs of its imports.
func (t *comptimeTracker) finish(ph *packageHandle, kind string, own *macros.Inputs, imported []comptimeInput) []comptimeInput {
	if own == nil {
		return nil
	}
	for _, in := range own.List() {
		t.setState(in)
	}
	inputs := sortInputs(slices.Concat(own.List(), imported))
	t.known.set(ph.mp.ID, kind, inputs)
	return inputs
}

// cachedExport returns the export data of ph from the file cache, if it is
// there.
func (b *typeCheckBatch) cachedExport(ph *packageHandle) ([]byte, bool) {
	kinds := []string{inputsKind, importInputsKind}
	if !ph.mayReadFiles {
		kinds = kinds[:1]
	}
	for _, kind := range kinds {
		if inputs, ok := b.comptime.lookup(ph, kind); ok {
			if data, ok := filecache.GetOrFatal(exportDataKind, withInputs(ph.key, inputs), filecache.Bytes); ok {
				b.importInputs.Store(ph.mp.ID, inputs)
				return data, true
			}
		}
	}
	return nil, false
}

// inputsOfImports returns the inputs of the packages ph imports, which the
// batch must have imported.
func (b *typeCheckBatch) inputsOfImports(ph *packageHandle) []comptimeInput {
	var inputs []comptimeInput
	if ph.mayReadFiles {
		for _, id := range ph.mp.DepsByPkgPath {
			if list, ok := b.importInputs.Load(id); ok {
				inputs = append(inputs, list.([]comptimeInput)...)
			}
		}
	}
	return sortInputs(inputs)
}

func (k *knownInputs) set(id PackageID, kind string, inputs []comptimeInput) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.packages[id] == nil {
		k.packages[id] = make(map[string][]comptimeInput)
	}
	k.packages[id][kind] = inputs
}

// all returns the inputs of each package that may have any.
func (k *knownInputs) all() map[PackageID][]comptimeInput {
	k.mu.Lock()
	defer k.mu.Unlock()
	all := make(map[PackageID][]comptimeInput, len(k.packages))
	for id, lists := range k.packages {
		for _, list := range lists {
			all[id] = append(all[id], list...)
		}
	}
	return all
}

func inputPath(in comptimeInput) string {
	if in.Path == "" {
		return "" // the working directory, which doesn't change
	}
	return filepath.FromSlash(in.Path)
}

// affectsInput reports whether a change to the file or directory called name
// can be one to in. Editors may only report a directory that came or went, or
// only the files in it.
func affectsInput(name string, in comptimeInput) bool {
	p := inputPath(in)
	return p != "" && (pathutil.InDir(name, p) || pathutil.InDir(p, name))
}

// readsIn reports whether a change to uri can be one to an input.
func (t *comptimeTracker) readsIn(uri protocol.DocumentURI) bool {
	for _, inputs := range t.known.all() {
		if slices.ContainsFunc(inputs, func(in comptimeInput) bool { return affectsInput(uri.Path(), in) }) {
			return true
		}
	}
	return false
}

// inputs returns the inputs of what d still has.
func (d *packageData) inputs() []comptimeInput {
	if d == nil {
		return nil
	}
	if d.pkg != nil {
		return d.pkg.pkg.inputs
	}
	return d.importInputs
}

// affectedByInputs returns the packages with inputs that a change to the files
// and directories in changed can affect. The caller must hold s.mu.
func (s *Snapshot) affectedByInputs(changed map[protocol.DocumentURI]file.Handle) (ids []PackageID) {
	if len(changed) == 0 {
		return nil
	}
	for id, inputs := range s.comptime.known.all() {
		if s.meta.Packages[id] == nil {
			continue
		}
		if ph, ok := s.packages.Get(id); ok {
			inputs = append(inputs, ph.pkgData.inputs()...)
		}
		if slices.ContainsFunc(inputs, func(in comptimeInput) bool {
			for uri := range changed {
				if affectsInput(uri.Path(), in) {
					return true
				}
			}
			return false
		}) {
			ids = append(ids, id)
		}
	}
	return ids
}

// isCurrent reports whether all inputs are in the states they have now.
func (t *comptimeTracker) isCurrent(inputs []comptimeInput) bool {
	return slices.Equal(t.current(inputs), inputs)
}

// ReadsFiles reports whether comptime code in one of the packages reads files.
func (s *Snapshot) ReadsFiles() bool {
	for _, inputs := range s.comptime.known.all() {
		if len(inputs) > 0 {
			return true
		}
	}
	return false
}

// watchInputs adds patterns for the inputs of the snapshot's packages.
func (s *Snapshot) watchInputs(patterns map[protocol.RelativePattern]unit) {
	meta := s.MetadataGraph()
	env := s.view.folder.Env
	root := s.view.folder.Dir.Path()
	watch := func(dir, name string) {
		if strings.ContainsAny(name, `*?[]{}\`) {
			name = "*" // there is no portable way to quote these
		}
		patterns[protocol.RelativePattern{BaseURI: protocol.URIFromPath(dir), Pattern: name}] = unit{}
	}
	for id, inputs := range s.comptime.known.all() {
		if meta.Packages[id] == nil {
			continue
		}
		for _, in := range inputs {
			p := inputPath(in)
			if p == "" || env.GOMODCACHE != "" && pathutil.InDir(env.GOMODCACHE, p) || env.GOROOT != "" && pathutil.InDir(env.GOROOT, p) {
				continue // never changes
			}
			if in.Op == macros.OpDir || in.State == macros.StateMissing {
				watch(p, "*")
			}
			// See affectsInput for why the directories it is in matter.
			for first := true; first || p != root && pathutil.InDir(root, p); first = false {
				dir := filepath.Dir(p)
				if dir == p {
					break
				}
				watch(dir, filepath.Base(p))
				p = dir
			}
		}
	}
}
GOEOF
"$PYTHON" - "$PATCHED_GOPLS" <<'PYEOF'
import os, sys
root = sys.argv[1]

def patch(file, *edits):
    path = os.path.join(root, *file.split("/"))
    s = open(path, encoding="utf-8", newline="").read()
    for old, new in edits:
        assert old in s, "%r not found; gopls/%s layout may have changed" % (old, file)
        s = s.replace(old, new, 1)
    open(path, "w", encoding="utf-8", newline="").write(s)

protocol = '\t"golang.org/x/tools/gopls/internal/protocol"\n'
add_import = (protocol, '\t"forgopls/macros"\n' + protocol)

patch(
    "internal/cache/package.go",
    add_import,
    (
        "\ttypesInfo       *types.Info\n",
        "\ttypesInfo       *types.Info\n"
        "\tmacros          *macros.Package // forgo: expanded files; nil if the package can call no macros\n"
        "\tinputs          []comptimeInput // forgo: what comptime code read, here and in imports; see comptime.go\n"
        "\timportInputs    []comptimeInput // forgo: the part of inputs that is from imports\n",
    ),
)

patch(
    "internal/cache/check.go",
    add_import,
    # checkPackage
    ("\t\tcheck := types.NewChecker(cfg, pkg.fset, pkg.types, pkg.typesInfo)\n", "\t\town := track(ph, cfg)\n"),
    (
        "\t\t_ = check.Files(files) // 50us-15ms, depending on size of package\n",
        """\
		info := pkg.typesInfo
		if macros.HasMacros(files, cfg.Importer) {
			for _, cgf := range pkg.compiledGoFiles {
				cgf.Resolve()
			}
		}
		pkg.macros = macros.Expand(cfg, pkg.types.Path(), pkg.fset, files)
		if pkg.macros != nil {
			files, info = pkg.macros.Files, pkg.macros.Info
		}
		_ = types.NewChecker(cfg, pkg.fset, pkg.types, info).Files(files)
		pkg.typeErrors = macros.LibraryErrors(pkg.fset, pkg.typeErrors)
		if pkg.macros != nil {
			pkg.typeErrors = pkg.macros.Finish(cfg, pkg.types, pkg.typesInfo, pkg.typeErrors)
		}
		if ph.hasForgoFuncs {
			setLibraries(pkg.fset, pkg.types, pkg.compiledGoFiles, cfg.Importer)
		}
		if ph.state >= validImports {
			pkg.importInputs = ph.pkgData.importInputs
		} else {
			pkg.importInputs = b.inputsOfImports(ph)
		}
		if ctx.Err() == nil {
			pkg.inputs = b.comptime.finish(ph, inputsKind, own, pkg.importInputs)
		}
		if pkg.macros != nil {
			for i, f := range pkg.macros.Source {
				pkg.compiledGoFiles[i] = pkg.compiledGoFiles[i].WithHoles(f, pkg.macros.Ends)
			}
		}
""",
    ),
    # storePackageResults
    (
        "\t\tif err := filecache.Set(kind, ph.key, data); err != nil {\n"
        "\t\t\tevent.Error(ctx, fmt.Sprintf(\"storing %s data for %s\", kind, ph.mp.ID), err)\n\t\t}\n\t}\n",
        "\t\tif err := filecache.Set(kind, withInputs(ph.key, p.pkg.inputs), data); err != nil {\n"
        "\t\t\tevent.Error(ctx, fmt.Sprintf(\"storing %s data for %s\", kind, ph.mp.ID), err)\n\t\t}\n\t}\n"
        "\tstoreInputs(ctx, inputsKind, ph, p.pkg.inputs)\n",
    ),
    ("gcimporter.IExportShallow(p.pkg.fset, p.pkg.types, bug.Reportf)", "exportPackage(p.pkg.fset, p.pkg.types)"),
    # importPackage
    (
        "\timported, err := gcimporter.IImportShallow(",
        """\
	data, libs, err := splitExport(data)
	if err != nil {
		return nil, fmt.Errorf("import failed for %q: %v", mp.ID, err)
	}
	imported, err := gcimporter.IImportShallow(""",
    ),
    (
        "\treturn imported, nil\n",
        """\
	if err := b.importLibraries(ctx, imported, libs, importLookup); err != nil {
		return nil, fmt.Errorf("import failed for %q: %v", mp.ID, err)
	}
	return imported, nil
""",
    ),
    # getImportPackage
    ("filecache.GetOrFatal(exportDataKind, ph.key, filecache.Bytes)", "b.cachedExport(ph)"),
    # checkPackageForImport
    ("\tcfg.IgnoreFuncBodies = true\n", "\tcfg.IgnoreFuncBodies = true\n\town := track(ph, cfg)\n"),
    (
        "\t// Asynchronously record export data.\n",
        """\
	inputs := b.comptime.finish(ph, importInputsKind, own, b.inputsOfImports(ph))
	b.importInputs.Store(ph.mp.ID, inputs)

	// Asynchronously record export data.
""",
    ),
    (
        "\t\tif err := filecache.Set(exportDataKind, ph.key, exportData); err != nil {\n"
        "\t\t\tevent.Error(ctx, fmt.Sprintf(\"storing export data for %s\", ph.mp.ID), err)\n\t\t}\n",
        "\t\tif err := filecache.Set(exportDataKind, withInputs(ph.key, inputs), exportData); err != nil {\n"
        "\t\t\tevent.Error(ctx, fmt.Sprintf(\"storing export data for %s\", ph.mp.ID), err)\n\t\t}\n"
        "\t\tstoreInputs(ctx, importInputsKind, ph, inputs)\n",
    ),
    (
        "\t\t\t\tpgf, err := parseGoImpl(ctx, b.fset, fh, parser.SkipObjectResolution, false)\n",
        """\
				mode := parser.SkipObjectResolution
				if hasForgoFuncs(fh) {
					mode |= parser.ParseComments // for the directives
				}
				pgf, err := parseGoImpl(ctx, b.fset, fh, mode, false)
""",
    ),
    (
        "\t_ = check.Files(files) // ignore errors\n",
        """\
	if ph.hasForgoFuncs {
		declareMacros(b.fset, pkg, pgfs, files, cfg.Importer)
	}
	_ = check.Files(files) // ignore errors
""",
    ),
    ("gcimporter.IExportShallow(b.fset, pkg, bug.Reportf)", "exportPackage(b.fset, pkg)"),
    # Cache keys: see libraryDeps.
    (
        "\tisOpen bool\n",
        "\tisOpen bool\n"
        "\t// hasForgoFuncs reports whether the package may have macros or comptime\n"
        "\t// functions. Derived from localInputs.\n"
        "\thasForgoFuncs bool\n"
        "\t// mayReadFiles reports whether the package may run comptime code that\n"
        "\t// reads files: it or a dependency imports comptime/embed. See comptime.go.\n"
        "\tmayReadFiles bool\n",
    ),
    (
        "\t// Check if any dependencies have actually changed.\n",
        """\
	ph.mayReadFiles = n.mp.PkgPath == "comptime/embed"
	for _, succ := range n.succs {
		ph.mayReadFiles = ph.mayReadFiles || succ.ph.mayReadFiles
	}

	// Check if any dependencies have actually changed.
""",
    ),
    # forEachPackage
    (
        "\t\t\t\timports: pkg.Types().Imports(),\n",
        "\t\t\t\timports: pkg.Types().Imports(),\n\t\t\t\timportInputs: pkg.pkg.importInputs,\n",
    ),
    (
        "\timports []*types.Package // pkg.Types().Imports()\n",
        "\timports []*types.Package // pkg.Types().Imports()\n\timportInputs []comptimeInput // forgo: of imports\n",
    ),
    (
        "\tgopackagesdriver bool                                    // for bug reporting: were packages loaded with a driver?\n",
        "\tgopackagesdriver bool                                    // for bug reporting: were packages loaded with a driver?\n"
        "\tcomptime *comptimeTracker // the snapshot's\n"
        "\timportInputs sync.Map // PackageID -> []comptimeInput, of importPackages\n",
    ),
    (
        "\t\ts.batch = newTypeCheckBatch(s.view.parseCache, s.view.typ == GoPackagesDriverView)\n",
        "\t\ts.batch = newTypeCheckBatch(s.view.parseCache, s.view.typ == GoPackagesDriverView)\n"
        "\t\ts.batch.comptime = s.comptime\n",
    ),
    (
        "\t\ttransitiveRefs: make(map[typerefs.IndexID]*partialRefs),\n",
        "\t\ttransitiveRefs: make(map[typerefs.IndexID]*partialRefs),\n"
        "\t\tallDeps:        make(map[typerefs.IndexID]*typerefs.PackageSet),\n",
    ),
    (
        "\ttransitiveRefs   map[typerefs.IndexID]*partialRefs // see getTransitiveRefs\n",
        "\ttransitiveRefs   map[typerefs.IndexID]*partialRefs // see getTransitiveRefs\n"
        "\tallDeps          map[typerefs.IndexID]*typerefs.PackageSet // see libraryDeps; guarded by transitiveRefsMu\n",
    ),
    (
        "\ttrefs := b.transitiveRefs[sym.Package]\n",
        """\
	if n := b.nodes[sym.Package]; n != nil {
		if deps := b.libraryDepsLocked(n); deps != nil {
			return deps
		}
	}

	trefs := b.transitiveRefs[sym.Package]
""",
    ),
    ("\t\tph.localInputs = inputs\n", "\t\tph.localInputs = inputs\n\t\tph.hasForgoFuncs = hasForgoFuncs(inputs.compiledGoFiles...)\n"),
    ("\t\t\treachable.Add(succ.idxID)\n", "\t\t\treachable.Add(succ.idxID)\n\t\t\treachable.Union(b.libraryDeps(succ))\n"),
    # typeErrorsToDiagnostics
    (
        "\t\t\tif !start.IsValid() {\n",
        """\
			if pkg.macros != nil {
				start, end, _ = pkg.macros.Range(e.Pos, start, end)
			}
			if !start.IsValid() {
""",
    ),
)

# Results depend on what comptime code read. See comptime.go.
patch(
    "internal/cache/snapshot.go",
    ('\t"golang.org/x/tools/gopls/internal/filecache"\n', ""),
    ("filecache.GetOrFatal(diagnosticsKind, ph.key, ", "cachedResult(s.comptime, diagnosticsKind, ph, "),
    ("filecache.GetOrFatal(xrefsKind, ph.key, ", "cachedResult(s.comptime, xrefsKind, ph, "),
    ("filecache.GetOrFatal(methodSetsKind, ph.key, ", "cachedResult(s.comptime, methodSetsKind, ph, "),
    ("filecache.GetOrFatal(testsKind, ph.key, ", "cachedResult(s.comptime, testsKind, ph, "),
    (
        "\tpackages *persistent.Map[PackageID, *packageHandle]\n",
        "\tpackages *persistent.Map[PackageID, *packageHandle]\n\n\tcomptime *comptimeTracker // forgo: see comptime.go\n",
    ),
    ("\t\ts.addKnownSubdirs(patterns, dirs)\n\t}\n", "\t\ts.addKnownSubdirs(patterns, dirs)\n\t}\n\ts.watchInputs(patterns)\n"),
    (
        "\t\tpackages:          s.packages.Clone(),\n",
        "\t\tpackages:          s.packages.Clone(),\n\t\tcomptime:          s.comptime.next(),\n",
    ),
    (
        "\t// Invalidate reverse dependencies too.\n",
        """\
	// What comptime code read may have changed. The keys of these packages stay
	// the same, but not those of their results.
	for _, id := range s.affectedByInputs(changedFiles) {
		directIDs[id] = directIDs[id] || false // may insert 'false'
		needsDiagnosis = true
	}

	// Invalidate reverse dependencies too.
""",
    ),
    (
        "\t\t\t\tph = ph.clone()\n",
        """\
				ph = ph.clone()
				if !result.comptime.isCurrent(ph.pkgData.inputs()) {
					ph.pkgData = nil
				}
""",
    ),
)
patch(
    "internal/cache/session.go",
    (
        "\t\tpackages:          new(persistent.Map[PackageID, *packageHandle]),\n",
        "\t\tpackages:          new(persistent.Map[PackageID, *packageHandle]),\n\t\tcomptime:          newComptimeTracker(),\n",
    ),
    # A directory stands for the files in it that were read, but those that
    # comptime code read are not among them.
    (
        "\t\tif len(expanded) == 0 {\n",
        "\t\tif len(expanded) == 0 || slices.ContainsFunc(snapshots, func(s *Snapshot) bool { return s.comptime.readsIn(c.URI) }) {\n",
    ),
    ("\t\t\tresult = append(result, c)\n\t\t} else {\n", "\t\t\tresult = append(result, c)\n\t\t}\n\t\tif len(expanded) > 0 {\n"),
)
# What to watch is only known once packages have been type checked.
patch(
    "internal/server/diagnostics.go",
    (
        "\ts.updateDiagnostics(ctx, snapshot, diagnostics, true)\n}\n",
        """\
	s.updateDiagnostics(ctx, snapshot, diagnostics, true)

	if ctx.Err() == nil && snapshot.ReadsFiles() {
		if err := s.updateWatchedDirectories(context.WithoutCancel(ctx)); err != nil {
			event.Error(ctx, "warning: while watching the files that comptime code reads", err)
		}
	}
}
""",
    ),
)

# The package's files have the expressions in the holes of string literals that
# macros take apart (ast.BasicLit.Holes), so most features work there like
# anywhere else.
patch(
    "internal/cache/parsego/file.go",
    (
        "\tcursor     inspector.Cursor",
        "\tends map[*ast.Ident]token.Pos // forgo: see WithHoles\n\n\tcursor     inspector.Cursor",
    ),
    (
        "func (pgf *File) String() string",
        """\
// WithHoles returns pgf with syntax tree f, which only differs from pgf's in
// having the expressions in holes of string literals. ends has the ends of
// identifiers in them that are longer than their names. pgf must be resolved.
func (pgf *File) WithHoles(f *ast.File, ends map[*ast.Ident]token.Pos) *File {
	if f == pgf.File {
		return pgf
	}
	return &File{
		URI:      pgf.URI,
		Mode:     pgf.Mode,
		File:     f,
		Tok:      pgf.Tok,
		Src:      pgf.Src,
		ends:     ends,
		fixedSrc: pgf.fixedSrc,
		fixedAST: pgf.fixedAST,
		Mapper:   pgf.Mapper,
		ParseErr: pgf.ParseErr,
	}
}

// NodeEnd returns the end of node in the source.
func (pgf *File) NodeEnd(node ast.Node) token.Pos {
	if id, ok := node.(*ast.Ident); ok {
		if end, ok := pgf.ends[id]; ok {
			return end
		}
	}
	return node.End()
}

// EnclosingLiteral returns the outermost string literal that has the range from
// start to end in a hole, or nil.
func (pgf *File) EnclosingLiteral(start, end token.Pos) *ast.BasicLit {
	var found *ast.BasicLit
	ast.Inspect(pgf.File, func(n ast.Node) bool {
		if n == nil || found != nil || end < n.Pos() || n.End() < start {
			return false
		}
		if lit, ok := n.(*ast.BasicLit); ok {
			for _, h := range lit.Holes {
				if h.Pos() <= start && end <= h.End() {
					found = lit
				}
			}
			return false
		}
		return true
	})
	return found
}

func (pgf *File) String() string""",
    ),
    ("pgf.Mapper.NodeRange(pgf.Tok, node)", "pgf.Mapper.PosRange(pgf.Tok, node.Pos(), pgf.NodeEnd(node))"),
    ("safetoken.Offsets(pgf.Tok, node.Pos(), node.End())", "safetoken.Offsets(pgf.Tok, node.Pos(), pgf.NodeEnd(node))"),
    ("pgf.Mapper.PosLocation(pgf.Tok, node.Pos(), node.End())", "pgf.Mapper.PosLocation(pgf.Tok, node.Pos(), pgf.NodeEnd(node))"),
    ("pgf.Mapper.NodeText(pgf.Tok, node)", "pgf.Mapper.PosText(pgf.Tok, node.Pos(), pgf.NodeEnd(node))"),
)
patch(
    "internal/golang/rename.go",
    ("posEdit(pgf.Tok, item.node.Pos(), item.node.End(), r.to)", "posEdit(pgf.Tok, item.node.Pos(), pgf.NodeEnd(item.node), r.to)"),
)
# Tokens must not overlap: the whole literal is one.
patch(
    "internal/golang/semtok.go",
    (
        "\t\t\ttv.token(n.Pos(), len(n.Value), semtok.TokNumber)\n\t\t}\n",
        "\t\t\ttv.token(n.Pos(), len(n.Value), semtok.TokNumber)\n\t\t}\n\t\treturn false\n",
    ),
)
# Refactorings write code that need not fit in a literal. Offer those for the
# literal itself.
patch(
    "internal/golang/codeaction.go",
    (
        "\t\tstart, end, err = pgf.RangePos(loc.Range)\n\t\tif err != nil {\n\t\t\treturn nil, err\n\t\t}\n",
        "\t\tstart, end, err = pgf.RangePos(loc.Range)\n\t\tif err != nil {\n\t\t\treturn nil, err\n\t\t}\n"
        "\t\tif lit := pgf.EnclosingLiteral(start, end); lit != nil {\n\t\t\tstart, end = lit.Pos(), lit.Pos()\n\t\t}\n",
    ),
)
patch(
    "internal/golang/completion/completion.go",
    (
        "\t\t// Skip completion inside literals except for ImportSpec\n",
        """\
		// An empty hole, or the end of one that is incomplete.
		if slices.ContainsFunc(n.Holes, func(h ast.Expr) bool { return h.Pos() <= pos && pos <= h.End() }) {
			break
		}
		// Skip completion inside literals except for ImportSpec
""",
    ),
    (
        "\tsortItems(c.items)\n\treturn",
        """\
	// Leave out what would need escapes in the literal around a hole.
	for _, n := range path {
		if lit, ok := n.(*ast.BasicLit); ok && len(lit.Holes) > 0 {
			special := "\\"\\\\\\n"
			if lit.Value[0] == '`' {
				special = "`"
			}
			c.items = slices.DeleteFunc(c.items, func(item CompletionItem) bool {
				return strings.ContainsAny(item.InsertText, special) || strings.ContainsAny(item.Snippet(), special)
			})
		}
	}

	sortItems(c.items)
	return""",
    ),
    (
        "\t\tswitch node := node.(type) {\n\t\tcase *ast.BinaryExpr:\n\t\t\t// Determine if query",
        "\t\tswitch node := node.(type) {\n\t\tcase *ast.BasicLit:\n\t\t\treturn inf // in a hole, which can have any type\n"
        "\t\tcase *ast.BinaryExpr:\n\t\t\t// Determine if query",
    ),
)

# What a package's declarations refer to, for cache keys: another switch over
# every kind of expression.
case = "\tcase *ast.InterfaceType:\n\t\tvisitFieldList(n.Methods, f)\n"
patch(
    "internal/cache/typerefs/refs.go",
    (
        case,
        case
        + """
	case *ast.EnumType:
		for _, v := range n.Variants {
			if v.Params != nil {
				visitFieldList(v.Params, f)
			}
		}

	case *ast.TryExpr:
		visitExpr(n.X, f)
""",
    ),
)

# Dependencies can have .fgo files too.
patch("internal/cache/parse.go", ('ext != ".go" && ext != ""', 'ext != ".go" && ext != ".fgo" && ext != ""'))

# Analyzers see the expanded files, and their results depend on what comptime
# code read too.
lookup = "\t// The fact decoder needs a means to look up a Package by path.\n"
patch(
    "internal/cache/analysis.go",
    (
        lookup,
        """\
	if ppkg.pkg.macros != nil {
		files = ppkg.pkg.macros.Files
	}

"""
        + lookup,
    ),
    (
        "\tpass := &analysis.Pass{\n",
        """\
	info, macros := apkg.pkg.TypesInfo(), apkg.pkg.pkg.macros
	if macros != nil {
		info = macros.Info
	}
	pass := &analysis.Pass{
""",
    ),
    ("\t\tTypesInfo:    apkg.pkg.TypesInfo(),\n", "\t\tTypesInfo:    info,\n"),
    (
        "\tsummaryHashOnce sync.Once\n",
        "\tinputs []comptimeInput // forgo: of the package that typeCheck returned\n\n\tsummaryHashOnce sync.Once\n",
    ),
    ("\tcompiles := len(an.ph.mp.Errors) == 0 &&", "\tan.inputs = ppkg.pkg.inputs\n\n\tcompiles := len(an.ph.mp.Errors) == 0 &&"),
    (
        "\tif summary, ok := filecache.GetOrFatal(cacheKind, key, analyzeSummaryCodec.Decode); ok {\n\t\treturn summary, nil // cache hit\n\t}\n",
        """\
	base := key
	inputs, known := an.batch.comptime.lookup(an.ph, inputsKind)
	if known {
		key = withInputs(base, inputs)
		if summary, ok := filecache.GetOrFatal(cacheKind, key, analyzeSummaryCodec.Decode); ok {
			return summary, nil // cache hit
		}
	}
""",
    ),
    (
        "\treturn inFlightAnalyses.get(ctx, key, func(ctx context.Context) (*analyzeSummary, error) {\n",
        "\trun := func(ctx context.Context) (*analyzeSummary, error) {\n",
    ),
    ("filecache.Set(cacheKind, key, data)", "filecache.Set(cacheKind, withInputs(base, an.inputs), data)"),
    (
        "\t\t}()\n\t\treturn summary, nil\n\t})\n",
        """\
		}()
		return summary, nil
	}
	if !known {
		// Another snapshot's analysis may be for other inputs.
		return run(ctx)
	}
	return inFlightAnalyses.get(ctx, key, run)
""",
    ),
    (
        "\t\tReport: func(d analysis.Diagnostic) {\n",
        """\
		Report: func(d analysis.Diagnostic) {
			if macros != nil && !adjustMacroDiagnostic(macros, analyzer, &d) {
				return
			}
""",
    ),
)

# The change signature refactorings type check rewritten files again. For calls
# in the holes of string literals and the imports that holes use, see holes.go.
skip = "parser.ParseComments|parser.SkipObjectResolution"
patch(
    "internal/golang/change_signature.go",
    add_import,
    (
        "src, err := rewriteSignature(fset, idx, src, newDecl)\n\t\tif err != nil {\n\t\t\treturn nil, err\n\t\t}\n\t\tnewContent[pgf.URI] = src\n",
        """\
src, err := rewriteSignature(fset, idx, src, newDecl, hasHoles(pgf.File))
		if err != nil {
			return nil, err
		}
		newContent[pgf.URI] = src
		if err := checkHoles(pkg, pgf, newContent); err != nil {
			return nil, err
		}
""",
    ),
    ("src0 []byte, newDecl *ast.FuncDecl)", "src0 []byte, newDecl *ast.FuncDecl, keepImports bool)"),
    ("\tif len(file0.Imports) > 0 {\n", "\tif len(file0.Imports) > 0 && !keepImports {\n"),
    ("rw.pgf.URI.Path(), modifiedSrc, " + skip, "rw.pgf.URI.Path(), modifiedSrc, parser.ParseComments"),
    (
        "// If expectErrors is true, reTypeCheck allows errors in the new package.\n",
        "// It replaces the files in fileMask by those that have the expressions in holes\n"
        "// of string literals, and calls onError with the errors it allows.\n//\n"
        "// If expectErrors is true, reTypeCheck allows errors in the new package.\n",
    ),
    ("expectErrors bool) (", "expectErrors bool, onError ...func(error)) ("),
    (
        '\t\t\t\tlogf("re-type checking: expected error: %v", err)\n',
        '\t\t\t\tlogf("re-type checking: expected error: %v", err)\n'
        "\t\t\t\tfor _, f := range onError {\n\t\t\t\t\tf(err)\n\t\t\t\t}\n",
    ),
    (
        "\t\tchecker := types.NewChecker(cfg, orig.FileSet(), pkg, info)\n",
        """\
		checkInfo := info
		if macros.HasMacros(files, cfg.Importer) {
			for _, pgf := range orig.CompiledGoFiles() {
				pgf.Resolve()
			}
		}
		expanded := macros.Expand(cfg, pkg.Path(), orig.FileSet(), files)
		if expanded != nil {
			files, checkInfo = expanded.Files, expanded.Info
			for i, pgf := range orig.CompiledGoFiles() {
				if _, ok := fileMask[pgf.URI]; ok {
					fileMask[pgf.URI] = expanded.Source[i]
				}
			}
		}
		checker := types.NewChecker(cfg, orig.FileSet(), pkg, checkInfo)
""",
    ),
    (
        'fmt.Errorf("type checking rewritten package: %v", err)\n\t\t}\n',
        """\
fmt.Errorf("type checking rewritten package: %v", err)
		}
		if expanded != nil {
			errs := expanded.Finish(cfg, pkg, info, nil)
			if len(errs) > 0 && len(orig.TypeErrors()) == 0 {
				return nil, nil, fmt.Errorf("expanding macros in rewritten package: %v", errs[0])
			}
		}
""",
    ),
)
patch(
    "internal/golang/inline_all.go",
    (
        "\t\tcurrentCall := 0\n",
        """\
		holes := hasHoles(file)
		if holes && len(callInfo.pkg.TypeErrors()) > 0 {
			return nil, fmt.Errorf("%s: can't rewrite calls in a file with ${expr} in strings while its package has errors: %v", uri, callInfo.pkg.TypeErrors()[0])
		}

		currentCall := 0
""",
    ),
    (
        "\t\t\t\tdedits := make([]diff.Edit, len(edits))\n",
        """\
				edits, err := escapeEdits(fset, file, content, edits)
				if err != nil {
					return nil, err
				}
				dedits := make([]diff.Edit, len(edits))
""",
    ),
    (
        "\t\t\t\tgot, err = driverutil.FormatSourceRemoveImports(tpkg, got)\n",
        "\t\t\t\tif holes {\n\t\t\t\t\treturn format.Source(got) // see removeUnusedImports below\n\t\t\t\t}\n"
        "\t\t\t\tgot, err = driverutil.FormatSourceRemoveImports(tpkg, got)\n",
    ),
    (
        "\t\t\t\tcontent = post(content)\n\t\t\t}\n",
        """\
				content = post(content)
			}
			if holes {
				content, err = removeUnusedImports(callInfo.pkg, map[protocol.DocumentURI][]byte{uri: content}, uri)
				if err != nil {
					return nil, err
				}
			}
""",
    ),
    ("uri.Path(), content, " + skip, "uri.Path(), content, parser.ParseComments"),
    (
        "reTypeCheck(logf, callInfo.pkg, map[protocol.DocumentURI]*ast.File{uri: file}, true)\n",
        "reTypeCheck(logf, callInfo.pkg, mask, true)\n",
    ),
    ("\t\t\ttpkg, tinfo, err = reTypeCheck(", "\t\t\tmask := map[protocol.DocumentURI]*ast.File{uri: file}\n\t\t\ttpkg, tinfo, err = reTypeCheck("),
    (
        'bug.Errorf("type checking after inlining failed: %v", err)\n\t\t\t}\n',
        'fmt.Errorf("type checking after inlining failed: %v", err)\n\t\t\t}\n\t\t\tfile = mask[uri]\n',
    ),
    ('\t"go/ast"\n', '\t"go/ast"\n\t"go/format"\n'),
)
PYEOF
echo "patched gopls to expand //fgo:macro calls and pass macros to importing packages"

"$FORGO" mod edit -replace "golang.org/x/tools/gopls@${GOPLS_VERSION}=${PATCHED_GOPLS}"

mkdir -p "$(dirname "$OUT")"
GOBIN="$WORK/bin" "$FORGO" install -overlay "$WORK/overlay.json" golang.org/x/tools/gopls
mv "$WORK/bin/gopls" "$OUT"
echo "built $OUT"
