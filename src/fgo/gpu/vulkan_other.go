// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !(linux && cgo) && !windows

package gpu

import (
	"errors"
	"runtime"
)

// Vulkan returns a Vulkan device. Vulkan is supported on Linux, where it
// needs cgo, and on Windows.
func Vulkan() (*Device, error) {
	if runtime.GOOS == "linux" {
		return nil, errors.New("gpu: Vulkan on Linux needs cgo")
	}
	return nil, errors.New("gpu: Vulkan is only supported on Linux and Windows")
}
