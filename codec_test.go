package archive

import (
	"errors"
	"testing"
)

func TestValidateCodecPrivateAVC(t *testing.T) {
	format, err := ValidateCodecPrivate("V_MPEG4/ISO/AVC", sampleAvcC())
	if err != nil || format != "avcC" {
		t.Fatalf("valid avcC rejected: %q %v", format, err)
	}
	// Truncated record must be rejected with expected/actual detail.
	_, err = ValidateCodecPrivate("V_MPEG4/ISO/AVC", sampleAvcC()[:6])
	var ae *AnomalyError
	if !errors.As(err, &ae) || ae.Code != CodeBadCodecPrivate {
		t.Fatalf("truncated avcC: %v", err)
	}
	if ae.Expected == "" || ae.Actual == "" {
		t.Fatalf("codec anomaly missing expected/actual: %+v", ae)
	}
}

func TestValidateCodecPrivateHEVC(t *testing.T) {
	// hvcC: version 1, profile space 0, tier 0, profile 1, zeroed
	// compatibility, level 93, min spatial 0, parallelism 0, chroma 1,
	// bit depths 0, no temporal layers, lengthSizeMinusOne 1, no arrays.
	hvcc := []byte{
		0x01, 0x01, 0x60, 0x00, 0x00, 0x00, 0x90, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	}
	format, err := ValidateCodecPrivate("V_MPEGH/ISO/HEVC", hvcc)
	if err != nil || format != "hvcC" {
		t.Fatalf("valid hvcC rejected: %q %v", format, err)
	}
}

func TestValidateCodecPrivateOpaque(t *testing.T) {
	format, err := ValidateCodecPrivate("V_VP9", []byte{1, 2, 3})
	if err != nil || format != "" {
		t.Fatalf("opaque codec: %q %v", format, err)
	}
	if format, err := ValidateCodecPrivate("V_MPEG4/ISO/AVC", nil); err != nil || format != "" {
		t.Fatalf("empty private: %q %v", format, err)
	}
}
