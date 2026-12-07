// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package fgoeval

import (
	"strconv"
	"testing"
)

func TestLiteralOffset(t *testing.T) {
	for _, test := range []struct {
		text   string
		offset int64
		start  int // where the byte is in text
		end    int // where it is as the end of a range
	}{
		{`"abc"`, 0, 1, 1},
		{`"abc"`, 2, 3, 3},
		{`"abc"`, 3, 4, 4}, // the closing quote
		{`""`, 0, 1, 1},
		{`"\t\"x"`, 2, 5, 5},
		{`"\101\x42x"`, 2, 9, 9},
		{`"\u00e9x"`, 2, 7, 7},
		{`"\u00e9x"`, 1, 1, 7}, // inside an escape sequence
		{`"\U0001F600x"`, 4, 11, 11},
		{`"\xffx"`, 1, 5, 5},
		{`"éx"`, 2, 3, 3},
		{"`a\\n`", 2, 3, 3},
		{"`a\nb`", 2, 3, 3},
		{"`a\r\nb`", 1, 2, 2},
		{"`a\r\nb`", 2, 4, 4},
		{"`a\r\nb`", 3, 5, 5},
	} {
		if v, err := strconv.Unquote(test.text); err != nil || test.offset > int64(len(v)) {
			t.Errorf("bad test %q, %d", test.text, test.offset)
			continue
		}
		start, end := literalOffset(test.text, test.offset, false), literalOffset(test.text, test.offset, true)
		if start != test.start || end != test.end {
			t.Errorf("offset %d of %s is at %d and %d, want %d and %d", test.offset, test.text, start, end, test.start, test.end)
		}
	}
}
