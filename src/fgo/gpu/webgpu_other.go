// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !(js && wasm)

package gpu

import "errors"

// WebGPU returns a WebGPU device. WebGPU is only supported on js/wasm.
func WebGPU() (*Device, error) {
	return nil, errors.New("gpu: WebGPU is only supported on js/wasm")
}
