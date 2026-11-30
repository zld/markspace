package mp4_test

import (
	"bytes"
	"math/rand"
	"testing"

	"medialab/internal/media"
	"medialab/internal/mp4"
)

func TestParseRobustToTruncation(t *testing.T) {
	spec := media.SampleSpec{Count: 5, Sizes: []int{16, 16, 16, 16, 16}, Deltas: []int{10, 10, 10, 10, 10}, Sync: map[int]bool{0: true}}
	m, err := media.BuildVideo(media.VideoTrack{ID: 1, Timescale: 1000, Width: 64, Height: 64}, spec)
	if err != nil {
		t.Fatal(err)
	}
	for cut := 0; cut < len(m.Bytes); cut += 7 {
		data := m.Bytes[:cut]
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("panic at cut %d: %v", cut, r)
				}
			}()
			_, _ = mp4.Parse(bytes.NewReader(data), int64(len(data)), mp4.DefaultLimits())
		}()
	}
}

func TestParseRobustToBitFlips(t *testing.T) {
	spec := media.SampleSpec{Count: 6, Sizes: []int{20, 20, 20, 20, 20, 20}, Deltas: []int{10, 10, 10, 10, 10, 10}, Sync: map[int]bool{0: true, 3: true}}
	m, err := media.BuildAudio(media.AudioTrack{ID: 1, Timescale: 48000, ChannelCount: 2, SampleRate: 48000}, spec)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 400; i++ {
		data := append([]byte(nil), m.Bytes...)
		pos := rng.Intn(len(data))
		data[pos] ^= 1 << uint(rng.Intn(8))
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("panic at flip pos=%d: %v", pos, r)
				}
			}()
			_, _ = mp4.Parse(bytes.NewReader(data), int64(len(data)), mp4.DefaultLimits())
		}()
	}
}
