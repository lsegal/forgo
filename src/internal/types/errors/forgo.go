// Copyright 2026 The Forgo Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package errors

// MayFollowMacro reports whether a type error with this code can be the
// result of //fgo:macro calls that could not be expanded: the code that they
// would have expanded to could have declared, used or returned something.
func MayFollowMacro(code Code) bool {
	switch code {
	case UnusedVar, UnusedImport, UnusedLabel,
		UndeclaredName, UndeclaredLabel,
		MissingFieldOrMethod, InvalidIfaceAssign,
		MissingReturn:
		return true
	}
	return false
}
