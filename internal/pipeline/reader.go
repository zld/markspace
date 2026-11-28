package pipeline

import "bytes"

// newByteReader adapts a byte slice for json.Decoder without extra packages.
func newByteReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }
