// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !(darwin && arm64)

package gpu

import "errors"

// Metal returns the system's default Metal device. Metal is only
// supported on darwin/arm64.
func Metal() (*Device, error) {
	return nil, errors.New("gpu: Metal is only supported on darwin/arm64")
}
