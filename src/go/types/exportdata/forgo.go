// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package exportdata

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"go/types"
	"internal/forgo"
	"slices"
	"strings"
)

// ForGo's section follows the indexed data when EncodeOptions.Libraries is
// set: the length of the libraries as a little-endian uint32, the libraries,
// and then a line with the path and name, separated by a tab, of each
// package the encoded package imports.
//
// It is how 'go list -export' carries a package's macros and comptime
// functions to the packages that import it, as the compiler's export data
// and vet's vetx files do.

func forgoEncode(buf *bytes.Buffer, pkg *types.Package, libs string) {
	if libs == "" {
		return
	}
	buf.Write(binary.LittleEndian.AppendUint32(nil, uint32(len(libs))))
	buf.WriteString(libs)
	for i, imp := range pkg.Imports() {
		if i > 0 {
			buf.WriteByte('\n')
		}
		fmt.Fprintf(buf, "%s\t%s", imp.Path(), imp.Name())
	}
}

func forgoDecode(pkg *types.Package, data []byte, getPackages func([]PackageRef) ([]*types.Package, error)) error {
	if len(data) < 4 {
		return fmt.Errorf("decoding %q: invalid forgo section", pkg.Path())
	}
	n := uint64(binary.LittleEndian.Uint32(data))
	if 4+n > uint64(len(data)) {
		return fmt.Errorf("decoding %q: invalid forgo libraries length %d", pkg.Path(), n)
	}
	libs, imports := string(data[4:4+n]), string(data[4+n:])
	if forgo.SetPackageLibraries != nil {
		forgo.SetPackageLibraries(pkg, libs)
	}
	if imports == "" {
		return nil
	}
	var refs []PackageRef
	for line := range strings.SplitSeq(imports, "\n") {
		path, name, ok := strings.Cut(line, "\t")
		if !ok {
			return fmt.Errorf("decoding %q: invalid forgo import %q", pkg.Path(), line)
		}
		refs = append(refs, PackageRef{Path: path, Name: name})
	}
	pkgs, err := getPackages(refs)
	if err != nil {
		return err
	}
	list := pkg.Imports()
	for _, p := range pkgs {
		if p != nil && !slices.Contains(list, p) {
			list = append(list, p)
		}
	}
	slices.SortFunc(list, func(a, b *types.Package) int { return strings.Compare(a.Path(), b.Path()) })
	pkg.SetImports(list)
	return nil
}
