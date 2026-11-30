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
	// CodecPrivate stores the bare configuration record without a box
	// header, which is exactly go-mp4's payload layout.
	var boxType mp4.BoxType
	if format == "avcC" {
		boxType = mp4.BoxTypeAvcC()
	} else {
		boxType = mp4.BoxTypeHvcC()
	}
	parsed, n, err := mp4.UnmarshalAny(bytes.NewReader(data), boxType, uint64(len(data)), mp4.Context{})
	if err != nil {
		return format, codecAnomaly(format, data, err.Error())
	}
	// The record may legitimately end with trailing reserved bytes that
	// go-mp4 does not model; only an over-read is an error.
	if n > uint64(len(data)) {
		return format, codecAnomaly(format, data, fmt.Sprintf("read %d bytes from %d", n, len(data)))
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
