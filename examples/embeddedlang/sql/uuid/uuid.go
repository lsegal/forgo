// Package uuid has the Go type of uuid columns.
package uuid

import "encoding/hex"

// A UUID is a universally unique identifier.
type UUID [16]byte

func (u UUID) String() string {
	s := hex.EncodeToString(u[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}
