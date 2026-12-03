// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gpu

import (
	"reflect"
	"strconv"
	"testing"
)

// Kernels themselves are tested in cmd/compile/internal/fgogpu, which
// builds and runs programs with GPU functions.

func TestParseProgram(t *testing.T) {
	var desc string
	for _, kv := range [][2]string{
		{"name", "saxpy"}, {"stage", "kernel"}, {"entry", "fgo_saxpy"}, {"workgroup", "256,1,1"},
		{"params", "16,3"}, {"args", "b0,4;u0/12/4;b1,4;b2,4"}, {"msl", "a\nb c\n"},
	} {
		desc += kv[0] + " " + strconv.Itoa(len(kv[1])) + " " + kv[1] + "\n"
	}
	p, err := parseProgram(desc)
	if err != nil {
		t.Fatal(err)
	}
	if p.name != "saxpy" || p.stage != "kernel" || p.entry != "fgo_saxpy" {
		t.Errorf("got %q %q %q", p.name, p.stage, p.entry)
	}
	if p.workgroup != [3]uint32{256, 1, 1} || p.params != 16 || p.paramsAt != 3 {
		t.Errorf("got workgroup %v, params %d at %d", p.workgroup, p.params, p.paramsAt)
	}
	want := []argLayout{
		{buffer: true, binding: 0, elemSize: 4},
		{segs: [][3]int{{0, 12, 4}}},
		{buffer: true, binding: 1, elemSize: 4},
		{buffer: true, binding: 2, elemSize: 4},
	}
	if !reflect.DeepEqual(p.args, want) {
		t.Errorf("args = %+v, want %+v", p.args, want)
	}
	if p.fields["msl"] != "a\nb c\n" {
		t.Errorf("msl = %q", p.fields["msl"])
	}
	for _, bad := range []string{"name", "name 5", "name 9 abc"} {
		if _, err := parseProgram(bad); err == nil {
			t.Errorf("parseProgram(%q) succeeded", bad)
		}
	}
}

func TestNotGPU(t *testing.T) {
	if _, err := Source(func() {}, MSL); err == nil {
		t.Errorf("Source of a plain function succeeded")
	}
	if err := Launch0(CPU(), Threads(1), func() {}); err == nil {
		t.Errorf("Launch0 of a plain function succeeded")
	}
}
