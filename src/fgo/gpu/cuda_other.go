// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !(linux && cgo) && !windows

package gpu

import (
	"errors"
	"runtime"
)

// CUDA returns a CUDA device. CUDA is supported on Linux, where it needs
// cgo, and on Windows.
func CUDA() (*Device, error) {
	if runtime.GOOS == "linux" {
		return nil, errors.New("gpu: CUDA on Linux needs cgo")
	}
	return nil, errors.New("gpu: CUDA is only supported on Linux and Windows")
}
