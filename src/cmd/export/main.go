// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The export command writes type information of Go programs.
// It should not be relied upon except by go list -export.
//
// It supports the following command-line protocol:
//
//	-V=full			print tool version
//	unit.cfg		description of unit to export
package main

import (
	"cmd/internal/objabi"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"go/types/exportdata"
	"internal/fgoeval"
	"internal/forgo"
	"internal/forgo/macrotypes"
	"log"
	"os"
	"strings"
)

const message = `export is a tool to write type information of Go programs.

Note that this tool is experimental and its interface is subject to change.
It should not be depended upon directly.

Usage of 'go tool export':
Export type information specified by a config file:
	go tool export unit.cfg
`

func usage() {
	fmt.Fprint(os.Stderr, message)
	fmt.Fprintln(os.Stderr, "\nFlags:")
	flag.PrintDefaults()
	os.Exit(2)
}

// config defines the JSON schema of the file passed by 'go list -export'.
type config struct {
	ImportPath  string            // package path
	GoVersion   string            // minimum required Go version, such as "go1.21.0"
	GoFiles     []string          // absolute paths to package source files
	ImportMap   map[string]string // maps import path to package path
	PackageFile map[string]string // maps package path to file of type information
	Output      string            // where to write file of type information
	TrimPath    string            // rewrites for source file paths, as in -trimpath

	// forgo: Dir is the package directory, which relative paths in
	// comptime evaluation are relative to. ComptimeInputs, if not empty,
	// names the file to write what comptime evaluation read to.
	Dir            string
	ComptimeInputs string
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("export: ")

	objabi.AddVersionFlag()
	objabi.Flagparse(usage)

	args := flag.Args()
	if len(args) != 1 || !strings.HasSuffix(args[0], ".cfg") {
		flag.Usage()
	}
	if err := export(args[0]); err != nil {
		log.Fatal(err)
	}
}

func export(configFile string) error {
	cfg, err := readConfig(configFile)
	if err != nil {
		return err
	}

	// TODO: Determine if it's useful for go list -export to return partial type
	// information, perhaps with the -e flag.
	// Load, parse, type check.
	fset := token.NewFileSet()
	var files []*ast.File
	var forgoSrcs []forgo.SourceFile // forgo: for the macros and comptime functions importers can run
	for _, name := range cfg.GoFiles {
		// cmd/compile rewrites paths with -trimpath and prefixes paths in std
		// with "$GOROOT"; do the same here.
		src, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		name = objabi.AbsFile("", name, cfg.TrimPath) // name is an absolute path
		// forgo: comments, for //fgo: directives, and objects, for macro
		// expansion.
		f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
		if err != nil {
			return err
		}
		files = append(files, f)
		forgoSrcs = append(forgoSrcs, forgo.SourceFile{File: f, Src: src})
	}

	// forgo: evaluate comptime code relative to the package directory, as
	// the compiler does (file names may have been rewritten above), and
	// report what it reads so that 'go list -export' reruns when that
	// changes.
	inputs := &fgoeval.Inputs{Dir: cfg.Dir}
	if cfg.ComptimeInputs != "" {
		inputs.Hash = func(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
	}
	forgo.PackageInputs = inputs

	importer := makeTypesImporter(cfg, fset)
	tc := &types.Config{
		Importer:  importer,
		Sizes:     types.SizesFor("gc", build.Default.GOARCH),
		GoVersion: cfg.GoVersion,
	}

	// forgo: the macros and comptime functions that importers of this
	// package can run, which the export data carries for them.
	libs := macrotypes.Libraries(fset, cfg.ImportPath, forgoSrcs, importer)

	// forgo: expand //fgo:macro calls before type checking, as the
	// compiler does. go/types folds //fgo:comptime constants itself.
	if err := forgo.ExpandTypedMacros(tc, cfg.ImportPath, fset, files, macrotypes.PackageImporter(importer)); err != nil {
		return err
	}
	pkg, err := tc.Check(cfg.ImportPath, fset, files, nil)
	if err != nil {
		return err
	}
	if cfg.ComptimeInputs != "" {
		if err := inputs.WriteList(cfg.ComptimeInputs); err != nil {
			return err
		}
	}

	// Write export data.
	data, err := exportdata.Encode(fset, pkg, exportdata.EncodeOptions{Libraries: libs})
	if err != nil {
		return err
	}
	return os.WriteFile(cfg.Output, data, 0666)
}

func readConfig(filename string) (*config, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	cfg := new(config)
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("can't decode input %s: %v", filename, err)
	}
	if len(cfg.GoFiles) == 0 {
		return nil, fmt.Errorf("no files in package %s", cfg.ImportPath)
	}
	return cfg, nil
}

func makeTypesImporter(cfg *config, fset *token.FileSet) types.Importer {
	imports := make(map[string]*types.Package)
	var importer importerFunc
	importer = importerFunc(func(importPath string) (*types.Package, error) {
		if importPath == "unsafe" {
			return types.Unsafe, nil
		}
		pkgPath, ok := cfg.ImportMap[importPath]
		if !ok {
			// forgo: a package that an imported package's macros
			// refer to (see cmd/go's export action).
			if _, ok = cfg.PackageFile[importPath]; ok {
				pkgPath = importPath
			}
		}
		if !ok {
			return nil, fmt.Errorf("can't resolve import %s", importPath)
		}
		// Check for cache hit.
		if pkg, ok := imports[pkgPath]; ok && pkg.Complete() {
			return pkg, nil
		}
		// Miss.
		cfgPath, ok := cfg.PackageFile[pkgPath]
		if !ok {
			return nil, fmt.Errorf("can't resolve export %s", pkgPath)
		}
		data, err := os.ReadFile(cfgPath)
		if err != nil {
			return nil, err
		}
		pkg, err := exportdata.Decode(fset, pkgPath, data, exportdata.PackagesFromMap(imports), exportdata.DecodeOptions{})
		if err == nil && forgo.PackageLibraries(pkg) != "" {
			// forgo: the packages its macros and comptime functions
			// may refer to must be complete, not just the parts of
			// them its export data describes.
			for _, dep := range pkg.Imports() {
				if !dep.Complete() {
					importer.Import(dep.Path()) // ignore error
				}
			}
		}
		return pkg, err
	})
	return importer
}

type importerFunc func(string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }
