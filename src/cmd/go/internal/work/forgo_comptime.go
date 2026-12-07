// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package work

import (
	"crypto/sha256"
	"fmt"
	"internal/fgoeval"
	"os"

	"cmd/go/internal/cache"
	"cmd/go/internal/cfg"
	"cmd/go/internal/load"
)

// Comptime inputs are what a package's comptime evaluation reads through
// comptime/embed: file contents, directory listings, and whether paths
// exist. They belong in the package's action ID, but what they are is only
// known by evaluating: paths can be computed, even from the contents of
// other inputs. So the compiler reports what it used, and the list is
// cached under the action ID computed from everything else (the "source
// ID"). The next build looks up that list, checks the current state of
// everything on it, and adds that to the source ID to get the action ID:
//
//	source ID = hash(source files, flags, dependencies, ...)
//	action ID = hash(source ID, the inputs last used and their state)
//
// Evaluation is deterministic, so if every input it used last time is
// unchanged it would use the same ones again and get the same results. If
// any has changed, the action ID is one that (most likely) has never been
// seen, and the package is compiled, which may report a different list. A
// package that uses no inputs has no list, and its action ID is its source
// ID.
//
// cmd/vet evaluates comptime code too, and its results are cached the same
// way.

// comptimeInputsFile is the file in the object directory the compiler
// writes the inputs it used to.
const comptimeInputsFile = "comptime_inputs"

// tracksComptimeInputs reports whether p may use comptime inputs. The
// standard library doesn't, and is built with the bootstrap toolchain.
func tracksComptimeInputs(p *load.Package) bool {
	return !p.Standard && cfg.BuildToolchainName == "gc"
}

// comptimeHash must match the hash used by the compiler and vet.
func comptimeHash(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// addComptimeInputs returns the action ID for p given its source ID and
// the current state of the inputs it used last time, if any, when the tool
// evaluating it runs in cwd.
func (b *Builder) addComptimeInputs(sourceID cache.ActionID, p *load.Package, cwd string) cache.ActionID {
	if !tracksComptimeInputs(p) {
		return sourceID
	}
	data, _, err := cache.GetBytes(cache.Default(), cache.Subkey(sourceID, comptimeInputsFile))
	if err != nil {
		return sourceID
	}
	inputs, err := fgoeval.ParseList(data)
	if err != nil {
		return sourceID
	}
	for i, in := range inputs {
		inputs[i] = in.Current(p.Dir, cwd, comptimeHash)
	}
	return comptimeActionID(sourceID, inputs)
}

// recordComptimeInputs caches the list of inputs a tool wrote to file, and
// returns the action ID for its results. It uses the states the tool saw,
// not the current ones, in case an input has changed since.
func (b *Builder) recordComptimeInputs(sourceID cache.ActionID, file string) cache.ActionID {
	if file == "" || cfg.BuildN {
		return sourceID
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return sourceID // no inputs
	}
	inputs, err := fgoeval.ParseList(data)
	if err != nil || len(inputs) == 0 {
		return sourceID
	}
	cache.PutBytes(cache.Default(), cache.Subkey(sourceID, comptimeInputsFile), data) // ignore error
	return comptimeActionID(sourceID, inputs)
}

func comptimeActionID(sourceID cache.ActionID, inputs []fgoeval.Input) cache.ActionID {
	if len(inputs) == 0 {
		return sourceID
	}
	h := cache.NewHash("comptime inputs")
	fmt.Fprintf(h, "source %x\n", sourceID)
	for _, in := range inputs {
		fmt.Fprintf(h, "%s %q %q\n", in.Op, in.Path, in.State)
	}
	return h.Sum()
}
