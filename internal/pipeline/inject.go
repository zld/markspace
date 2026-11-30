package pipeline

import (
	"mediarc/internal/fixture"
	"mediarc/internal/media"
)

// FaultName enumerates the acceptance fault injections. The four named faults
// together exercise every processing stage:
//
//	truncated-box -> parse (container)
//	bad-offset    -> verify (source provenance reconciliation)
//	duplicate     -> transform (RTP reorder)
//	burst-loss    -> transform (RTP recovery)
const (
	FaultTruncatedBox = "truncated-box"
	FaultBadOffset    = "bad-offset"
	FaultDuplicate    = "duplicate"
	FaultBurstLoss    = "burst-loss"
)

// InjectedInput is one generated input set plus the kind of fault it carries.
type InjectedInput struct {
	Name string
	// MP4Data holds the container bytes. For bad-offset these are well-formed;
	// the fault is applied to the mapping at verify time (see runMP4Fault).
	MP4Data []byte
	RTPData []byte
	// ExpectedOffset is the offset the resulting structured error must report.
	ExpectedOffset int64
	// TargetsRTP distinguishes RTP-stream faults from container faults.
	TargetsRTP bool
}

// BaseMP4Spec generates the same well-formed container used by the demo.
func baseMP4Spec(seed uint64) (fixture.MP4Spec, []byte, error) {
	spec := fixture.MP4Spec{
		Brand: "isom", MovieTime: 1000,
		Tracks: []fixture.TrackSpec{
			{Handler: "vide", Codec4CC: "msyn", Timescale: 1000, Samples: 24, SampleLen: 32, KeyEvery: 6, HasCTTS: true},
			{Handler: "soun", Codec4CC: "syna", Timescale: 2000, Samples: 16, SampleLen: 20},
		},
	}
	res, err := fixture.BuildMP4(spec, seed)
	if err != nil {
		return spec, nil, err
	}
	return spec, res.Data, nil
}

func baseRTP(seed uint64, mutate func(*fixture.RTPSpec)) ([]byte, error) {
	spec := fixture.RTPSpec{
		SSRC: 0x5151, PayloadType: 96, ClockRate: 90000, PacketCount: 40,
		TStep: 160, PayloadLen: 16,
	}
	if mutate != nil {
		mutate(&spec)
	}
	res, err := fixture.BuildRTPCapture(spec, seed)
	if err != nil {
		return nil, err
	}
	return res.Data, nil
}

// BadOffsetSentinel is the deliberately invalid source offset injected at
// verify time so the reported offset equals a known, assertable value.
const BadOffsetSentinel int64 = 0x7FFFFFFF

// InjectFault builds the input for one named fault.
func InjectFault(name string, seed uint64) (*InjectedInput, error) {
	switch name {
	case FaultTruncatedBox:
		_, data, err := baseMP4Spec(seed)
		if err != nil {
			return nil, err
		}
		// Truncate inside the final mdat so its declared box size exceeds EOF.
		cut := len(data) - 7
		return &InjectedInput{
			Name: name, MP4Data: append([]byte(nil), data[:cut]...),
			ExpectedOffset: int64(cut), TargetsRTP: false,
		}, nil

	case FaultBadOffset:
		// The container itself stays valid; the bad source offset is applied to
		// the mapping during verify, exercising the reconciliation stage.
		_, data, err := baseMP4Spec(seed)
		if err != nil {
			return nil, err
		}
		return &InjectedInput{
			Name: name, MP4Data: append([]byte(nil), data...),
			ExpectedOffset: BadOffsetSentinel, TargetsRTP: false,
		}, nil

	case FaultDuplicate:
		data, err := baseRTP(seed, func(s *fixture.RTPSpec) { s.Duplicates = 3 })
		if err != nil {
			return nil, err
		}
		return &InjectedInput{Name: name, RTPData: data, TargetsRTP: true}, nil

	case FaultBurstLoss:
		data, err := baseRTP(seed, func(s *fixture.RTPSpec) {
			s.BurstLoss = 5
			s.BurstAt = 18
		})
		if err != nil {
			return nil, err
		}
		return &InjectedInput{Name: name, RTPData: data, TargetsRTP: true}, nil

	default:
		return nil, media.NewError(media.StageVerify, media.CodeLimitExceeded,
			"unknown fault: "+name)
	}
}

// findSignature returns the first index of sig, or -1.
func findSignature(data, sig []byte) int {
	for i := 0; i+len(sig) <= len(data); i++ {
		if string(data[i:i+len(sig)]) == string(sig) {
			return i
		}
	}
	return -1
}
