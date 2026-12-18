// Copyright 2025 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// forgo: 'go list -export' gives the compiler's export data, which has
// unexported objects too (GOEXPERIMENT=golistexportnewformat is off), so
// math.sqrt is found but not exported, as before Go 1.28.

package p

import "math"

var (
	_ = math.Sqrt
	_ = math.SQrt /* ERROR "undefined: math.SQrt (but have Sqrt)" */
	_ = math.sqrt /* ERROR "name sqrt not exported by package math" */
	_ = math.Foo  /* ERROR "undefined: math.Foo" */
	_ = math.foo  /* ERROR "undefined: math.foo" */
)
