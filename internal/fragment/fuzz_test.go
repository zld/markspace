package fragment

import (
	"testing"

	"avcheck/internal/fault"
	"avcheck/internal/fixture"
)

// TestParseNeverPanics mutates fixture bytes and requires Parse to return
// either a fault or a valid segment, never panic or read past the buffer.
func TestParseNeverPanics(t *testing.T) {
	base, _, err := fixture.Build(fixture.Spec{
		Name: "fuzz", FragmentCount: 3,
		Tracks: []fixture.Track{
			{ID: 1, Timescale: 90000, Handler: "vide", Width: 320, Height: 180,
				Color:          &fixture.Color{Primaries: 1, Transfer: 1, Matrix: 1},
				SampleDuration: 3000, SampleSize: 80, SyncEvery: 1, SamplesPerFragment: 2},
			{ID: 2, Timescale: 48000, Handler: "soun", ChannelCount: 2, SampleRate: 48000,
				SampleDuration: 1024, SampleSize: 30, SamplesPerFragment: 2},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(base); i += 7 {
		mutated := append([]byte(nil), base...)
		mutated[i] ^= 0xff
		if _, err := Parse(mutated); err != nil {
			// A fatal error must carry an offset within the input.
			if _, ok := fault.OffsetOf(err); !ok {
				t.Fatalf("byte %d: fatal error without offset: %v", i, err)
			}
		}
	}
	for _, cut := range []int{0, 1, 7, 8, len(base) / 2, len(base) - 1} {
		if cut < 0 || cut > len(base) {
			continue
		}
		if _, err := Parse(base[:cut]); err != nil {
			if _, ok := fault.OffsetOf(err); !ok {
				t.Fatalf("cut %d: fatal error without offset: %v", cut, err)
			}
		}
	}
}
