// Package mxf parses the fixture-format subset of MXF KLV triplets into the
// unified track model. Only the keys the fixture generator can emit are
// understood; anything else is reported with a stable error rather than
// silently skipped.
package mxf

import (
	"encoding/binary"
	"encoding/hex"
	"strings"

	"mediapipeline/internal/model"
)

// keyLen is the fixed 16-byte SMPTE UL length used by the fixture format.
const keyLen = 16

// Known KLV keys. The trailing two bytes distinguish the property; the shared
// prefix identifies the fixture's MXF namespace.
var (
	keyTrackID    = ul(0x06, 0x0e, 0x2b, 0x34, 0x01, 0x02, 0x01, 0x01, 0x0d, 0x01, 0x03, 0x01, 0x01, 0x00, 0x00, 0x01)
	keyKind       = ul(0x06, 0x0e, 0x2b, 0x34, 0x01, 0x02, 0x01, 0x01, 0x0d, 0x01, 0x03, 0x01, 0x01, 0x00, 0x00, 0x02)
	keyTimescale  = ul(0x06, 0x0e, 0x2b, 0x34, 0x01, 0x02, 0x01, 0x01, 0x0d, 0x01, 0x03, 0x01, 0x01, 0x00, 0x00, 0x03)
	keyDuration   = ul(0x06, 0x0e, 0x2b, 0x34, 0x01, 0x02, 0x01, 0x01, 0x0d, 0x01, 0x03, 0x01, 0x01, 0x00, 0x00, 0x04)
	keyRotation   = ul(0x06, 0x0e, 0x2b, 0x34, 0x01, 0x02, 0x01, 0x01, 0x0d, 0x01, 0x03, 0x01, 0x01, 0x00, 0x00, 0x05)
	keyCrop       = ul(0x06, 0x0e, 0x2b, 0x34, 0x01, 0x02, 0x01, 0x01, 0x0d, 0x01, 0x03, 0x01, 0x01, 0x00, 0x00, 0x06)
	keyColor      = ul(0x06, 0x0e, 0x2b, 0x34, 0x01, 0x02, 0x01, 0x01, 0x0d, 0x01, 0x03, 0x01, 0x01, 0x00, 0x00, 0x07)
	keyDimensions = ul(0x06, 0x0e, 0x2b, 0x34, 0x01, 0x02, 0x01, 0x01, 0x0d, 0x01, 0x03, 0x01, 0x01, 0x00, 0x00, 0x08)
)

// Item is one decoded KLV triplet. Value stays raw; typed extraction happens
// in the property switch.
type Item struct {
	Key    []byte
	Offset int64
	Value  []byte
}

func ul(b ...byte) []byte { return b }

// EncodeLength encodes a payload length as BER-OID (BER long form when
// needed), matching what DecodeLength accepts.
func EncodeLength(n int) []byte {
	if n < 0x80 {
		return []byte{byte(n)}
	}
	var raw [8]byte
	binary.BigEndian.PutUint64(raw[:], uint64(n))
	i := 0
	for i < 7 && raw[i] == 0 {
		i++
	}
	body := raw[i:]
	out := make([]byte, 0, 1+len(body))
	out = append(out, 0x80|byte(len(body)))
	return append(out, body...)
}

// DecodeLength reads a BER-OID length at pos. A first byte with the high bit
// clear is the short form; otherwise the low seven bits give the byte count
// of the long-form length.
func DecodeLength(buf []byte, pos int) (length int, next int, err *model.MediaError) {
	if pos >= len(buf) {
		return 0, pos, model.NewError(model.CodeMXFTruncatedKLV, "", int64(pos), "missing length byte")
	}
	first := buf[pos]
	if first&0x80 == 0 {
		return int(first), pos + 1, nil
	}
	count := int(first & 0x7f)
	if count == 0 || count > 8 {
		return 0, pos, model.NewError(model.CodeMXFBadKey, "", int64(pos), "unsupported BER length %d", count)
	}
	if pos+1+count > len(buf) {
		return 0, pos, model.NewError(model.CodeMXFTruncatedKLV, "", int64(pos), "truncated BER length")
	}
	n := 0
	for _, b := range buf[pos+1 : pos+1+count] {
		n = n<<8 | int(b)
	}
	return n, pos + 1 + count, nil
}

// Parse walks every KLV triplet in buf. Truncation is reported at the byte
// offset of the offending triplet; unknown keys produce CodeMXFBadKey.
func Parse(buf []byte) ([]Item, []*model.MediaError) {
	var items []Item
	var errs []*model.MediaError
	pos := 0
	for pos < len(buf) {
		start := pos
		if len(buf)-pos < keyLen {
			errs = append(errs, model.NewError(model.CodeMXFTruncatedKLV, "", int64(start), "key needs %d bytes, %d remain", keyLen, len(buf)-pos))
			return items, errs
		}
		key := buf[pos : pos+keyLen]
		pos += keyLen
		length, next, perr := DecodeLength(buf, pos)
		if perr != nil {
			errs = append(errs, perr)
			return items, errs
		}
		pos = next
		if pos+length > len(buf) {
			errs = append(errs, model.NewError(model.CodeMXFTruncatedKLV, "", int64(start),
				"declared payload %d bytes but only %d remain", length, len(buf)-pos))
			return items, errs
		}
		if !knownKey(key) {
			errs = append(errs, model.NewError(model.CodeMXFBadKey, "", int64(start), "unknown UL %s", hex.EncodeToString(key)))
		}
		items = append(items, Item{Key: append([]byte(nil), key...), Offset: int64(start), Value: buf[pos : pos+length]})
		pos += length
	}
	return items, errs
}

func knownKey(key []byte) bool {
	for _, k := range [][]byte{keyTrackID, keyKind, keyTimescale, keyDuration, keyRotation, keyCrop, keyColor, keyDimensions} {
		if string(key) == string(k) {
			return true
		}
	}
	return false
}

func keyName(key []byte) string {
	return "mxf:klv:" + strings.ToUpper(hex.EncodeToString(key[14:16]))
}
