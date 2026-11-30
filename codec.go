package archive

import (
	"bytes"
	"encoding/hex"
	"fmt"

	mp4 "github.com/abema/go-mp4"
)

// SupportedCodecFormat returns the go-mp4 box type understood for a Matroska
// CodecID, or "" when the codec private data is opaque.
func SupportedCodecFormat(codecID string) string {
	switch codecID {
	case "V_MPEG4/ISO/AVC":
		return "avcC"
	case "V_MPEGH/ISO/HEVC":
		return "hvcC"
	}
	return ""
}

// ValidateCodecPrivate parses a Matroska CodecPrivate avcC or hvcC record with
// go-mp4. The record is a bare configuration box payload, without a box
// header, so a synthetic header is prepended. A nil/empty record returns "",
// nil: no configuration is not a corruption for containers that omit it.
func ValidateCodecPrivate(codecID string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", nil
	}
	format := SupportedCodecFormat(codecID)
	if format == "" {
		return "", nil
	}
	box, err := synthBox(format, data)
	if err != nil {
		return format, err
	}
	var boxType mp4.BoxType
	if format == "avcC" {
		boxType = mp4.BoxTypeAvcC()
	} else {
		boxType = mp4.BoxTypeHvcC()
	}
	r := bytes.NewReader(box)
	parsed, n, err := mp4.UnmarshalAny(r, boxType, uint64(len(box)), mp4.Context{})
	if err != nil {
		return format, codecAnomaly(format, data, err.Error())
	}
	want := uint64(len(box))
	if n != want {
		return format, codecAnomaly(format, data, fmt.Sprintf("parsed %d of %d bytes", n, want))
	}
	switch b := parsed.(type) {
	case *mp4.AVCDecoderConfiguration:
		if b.ConfigurationVersion != 1 {
			return format, codecAnomaly(format, data, fmt.Sprintf("avcC ConfigurationVersion=%d", b.ConfigurationVersion))
		}
		if b.LengthSizeMinusOne == 3 {
			return format, codecAnomaly(format, data, "avcC LengthSizeMinusOne=3 is forbidden")
		}
		if b.NumOfSequenceParameterSets == 0 {
			return format, codecAnomaly(format, data, "avcC has no SPS")
		}
	case *mp4.HvcC:
		if b.ConfigurationVersion != 1 {
			return format, codecAnomaly(format, data, fmt.Sprintf("hvcC ConfigurationVersion=%d", b.ConfigurationVersion))
		}
		if b.LengthSizeMinusOne == 3 {
			return format, codecAnomaly(format, data, "hvcC LengthSizeMinusOne=3 is forbidden")
		}
	}
	return format, nil
}

func codecAnomaly(format string, data []byte, detail string) *AnomalyError {
	a := newAnomaly(CodeBadCodecPrivate, StageValidate, "media", 0, "codec")
	a.Expected = format
	a.Actual = hex.EncodeToString(data)
	if len(a.Actual) > 64 {
		a.Actual = a.Actual[:64] + "…"
	}
	a.Message = detail
	a.Recoverable = true
	return &a
}

// synthBox builds a minimal ISO-BMFF box header plus payload.
func synthBox(format string, payload []byte) ([]byte, error) {
	if len(payload) > 0xFFFFFF {
		return nil, fmt.Errorf("%s payload too large: %d", format, len(payload))
	}
	size := uint32(8 + len(payload))
	out := make([]byte, 8, 8+len(payload))
	out[0] = byte(size >> 24)
	out[1] = byte(size >> 16)
	out[2] = byte(size >> 8)
	out[3] = byte(size)
	copy(out[4:8], format)
	return append(out, payload...), nil
}
