// Package fixture generates the synthetic media corpus used by tests and by
// the `mediad demo` command. Everything is produced in memory and written to
// disk, so the project has no external asset dependencies.
package fixture

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
)

// TrackSpec describes one track to synthesise.
type TrackSpec struct {
	Handler    string // vide, soun, sbtl
	TrackID    uint32
	Timescale  uint32
	FrameDur   uint32
	Frames     int
	FragFrames int // frames per fragment
	// KeyEvery is the keyframe interval in fragments; 0 means every fragment
	// starts on a keyframe.
	KeyEvery int
	Title    string
	// FrameOffset delays every fragment base time by this many frames,
	// modelling a rendition that started late.
	FrameOffset int
}

// FragmentMeta describes one generated moof+mdat pair for test assertions.
type FragmentMeta struct {
	MoofOff int64
	Base    uint64
	Frames  int
	Sync    bool
	Payload []byte
}

// Built is the in-memory result of building one representation.
type Built struct {
	Data      []byte
	Fragments []FragmentMeta
	Timescale uint32
	FrameDur  uint32
	TrackID   uint32
	Spec      TrackSpec
}

// NextFragment returns the ru/spec fields for the given fragment ordinal.
func (b Built) FragmentCount() int { return len(b.Fragments) }

// BuildRepresentation writes an fMP4 with a single track and one moof+mdat per
// fragment. Layout: ftyp, moov, then (moof, mdat)*.
func BuildRepresentation(spec TrackSpec, rng *RNG) Built {
	var b bytes.Buffer
	b.Write(ftyp())
	b.Write(buildMoov(spec))

	fragFrames := spec.FragFrames
	if fragFrames <= 0 {
		fragFrames = 1
	}
	if fragFrames > spec.Frames {
		fragFrames = spec.Frames
	}
	built := Built{Timescale: spec.Timescale, FrameDur: spec.FrameDur, TrackID: spec.TrackID, Spec: spec}
	seq := uint32(1)
	frag := 0
	for start := 0; start < spec.Frames; start += fragFrames {
		n := fragFrames
		if start+n > spec.Frames {
			n = spec.Frames - start
		}
		keyEvery := spec.KeyEvery
		if keyEvery <= 0 {
			keyEvery = 1
		}
		sync := frag%keyEvery == 0
		frames := synthFrames(spec, start, n, sync, rng)
		payload := concat(frames...)
		base := uint64(start) * uint64(spec.FrameDur)
		if spec.FrameOffset > 0 {
			base += uint64(spec.FrameOffset) * uint64(spec.FrameDur)
		}
		moof := buildMoof(spec, seq, base, n, sync, frames)
		patchDataOffset(moof, int32(len(moof)+8)) // mdat follows with an 8-byte header
		built.Fragments = append(built.Fragments, FragmentMeta{
			MoofOff: int64(b.Len()), Base: base, Frames: n, Sync: sync, Payload: payload,
		})
		b.Write(moof)
		b.Write(boxOf("mdat", payload))
		seq++
		frag++
	}
	built.Data = b.Bytes()
	return built
}

// boxOf builds a box with a 32-bit size.
func boxOf(typ string, payload []byte) []byte {
	out := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(out, uint32(8+len(payload)))
	copy(out[4:8], typ)
	return append(out, payload...)
}

func fullBox(typ string, version uint8, flags uint32, payload []byte) []byte {
	body := []byte{version, byte(flags >> 16), byte(flags >> 8), byte(flags)}
	return boxOf(typ, append(body, payload...))
}

func u32(v uint32) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, v); return b }
func u64(v uint64) []byte { b := make([]byte, 8); binary.BigEndian.PutUint64(b, v); return b }

func concat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func ftyp() []byte {
	body := []byte{'i', 's', 'o', '5', 0, 0, 0, 0}
	for _, b := range []string{"iso5", "iso6", "dash", "mp41"} {
		body = append(body, b...)
	}
	return boxOf("ftyp", body)
}

func matrix() []byte {
	return concat(
		u32(0x00010000), u32(0), u32(0),
		u32(0), u32(0x00010000), u32(0),
		u32(0), u32(0), u32(0x40000000),
	)
}

// buildMoov writes a one-track movie header. The stbl carries an empty sample
// table (fragmented presentation) and a real stsd/avc1 entry for video.
func buildMoov(spec TrackSpec) []byte {
	dur := uint64(spec.Frames+spec.FrameOffset) * uint64(spec.FrameDur)
	mvhd := fullBox("mvhd", 0, 0, concat(
		u32(0), u32(0), u32(spec.Timescale), u32(uint32(dur)),
		u32(0x00010000), []byte{1, 0}, make([]byte, 10), matrix(),
		make([]byte, 24), u32(2),
	))
	tkhd := fullBox("tkhd", 0, 0x000003, concat(
		u32(0), u32(0), u32(spec.TrackID), u32(0), u32(uint32(dur)),
		make([]byte, 8), make([]byte, 8), []byte{1, 0, 0, 0}, matrix(),
		u32(640<<16), u32(360<<16),
	))
	mdhd := fullBox("mdhd", 0, 0, concat(
		u32(0), u32(0), u32(spec.Timescale), u32(uint32(dur)),
		[]byte{'u', 'n', 'd'}, make([]byte, 2),
	))
	hdlr := fullBox("hdlr", 0, 0, concat(
		u32(0), []byte(spec.Handler), make([]byte, 12), []byte(spec.Title+"\x00"),
	))
	stbl := boxOf("stbl", concat(
		buildStsd(spec.Handler),
		fullBox("stts", 0, 0, u32(0)),
		fullBox("stsc", 0, 0, u32(0)),
		fullBox("stsz", 0, 0, concat(u32(0), u32(0))),
		fullBox("stco", 0, 0, u32(0)),
	))
	mediaHeader := boxOf("vmhd", concat([]byte{0, 0, 0, 1}, make([]byte, 8)))
	if spec.Handler == "soun" {
		mediaHeader = fullBox("smhd", 0, 0, make([]byte, 4))
	}
	if spec.Handler == "sbtl" {
		mediaHeader = fullBox("nmhd", 0, 0, nil)
	}
	minf := boxOf("minf", concat(mediaHeader, stbl))
	mdia := boxOf("mdia", concat(mdhd, hdlr, minf))
	// trex defaults are explicit but trun overrides every field.
	trex := fullBox("trex", 0, 0, concat(u32(spec.TrackID), u32(1), u32(spec.FrameDur), u32(0), u32(0x01010000)))
	return boxOf("moov", concat(mvhd, boxOf("trak", concat(tkhd, mdia)), boxOf("mvex", trex)))
}

// buildStsd emits an stsd with one avc1 sample entry for video, wvtt-free
// stpp for subtitles, and mp4a for audio. The entry exists so the parser's
// length-size path is exercised; media bytes are not meaningful.
func buildStsd(handler string) []byte {
	var entry []byte
	switch handler {
	case "vide":
		avcC := boxOf("avcC", []byte{1, 0x64, 0, 0x1f, 0xff, 0xe1, 0, 0, 0})
		body := make([]byte, 78)
		// SampleEntry: reserved(6)+dri(2) already zero; set width/height.
		binary.BigEndian.PutUint16(body[24:], 640)
		binary.BigEndian.PutUint16(body[26:], 360)
		binary.BigEndian.PutUint32(body[28:], 0x00480000)
		binary.BigEndian.PutUint32(body[32:], 0x00480000)
		binary.BigEndian.PutUint16(body[40:], 1)
		binary.BigEndian.PutUint16(body[74:], 0x0018)
		entry = boxOf("avc1", concat(body, avcC))
	case "soun":
		body := make([]byte, 28)
		binary.BigEndian.PutUint16(body[6:], 2)  // channels
		binary.BigEndian.PutUint16(body[8:], 16) // sample size
		binary.BigEndian.PutUint32(body[16:], 48000)
		esds := fullBox("esds", 0, 0, make([]byte, 4))
		entry = boxOf("mp4a", concat(body, esds))
	default:
		body := make([]byte, 8)
		entry = boxOf("stpp", concat(body, []byte("text/plain")))
	}
	return fullBox("stsd", 0, 0, concat(u32(1), entry))
}

// synthFrames produces one sample per frame as 4-byte length-prefixed NAL
// units. Key fragments begin with an IDR slice preceded by a
// user-data-unregistered SEI carrying the fragment base time, so SEI
// extraction has real input. Per-frame slices are returned so trun sizes are
// exact rather than evenly split.
func synthFrames(spec TrackSpec, start, n int, sync bool, rng *RNG) [][]byte {
	frames := make([][]byte, 0, n)
	for i := 0; i < n; i++ {
		var out []byte
		if sync && i == 0 && spec.Handler == "vide" {
			sei := seiNAL(uint64(start) * uint64(spec.FrameDur))
			out = append(out, u32(uint32(len(sei)))...)
			out = append(out, sei...)
		}
		nalType := byte(0x41) // non-IDR
		if sync && i == 0 {
			nalType = 0x65 // IDR
		}
		if spec.Handler == "sbtl" {
			// Subtitle "sample" is its own little payload; still framed as a
			// NAL-like unit so parsing is uniform.
			out = append(out, u32(uint32(len(cueText(start+i))))...)
			out = append(out, cueText(start+i)...)
		} else {
			nal := []byte{nalType, 0xe0}
			body := make([]byte, 44)
			for j := range body {
				body[j] = byte(rng.Next())
			}
			nal = append(nal, body...)
			out = append(out, u32(uint32(len(nal)))...)
			out = append(out, nal...)
		}
		frames = append(frames, out)
	}
	return frames
}

func cueText(frame int) []byte {
	ns := uint64(frame) * 1000
	return []byte(fmt.Sprintf("cue-%d-%d", frame, ns))
}

// seiNAL builds an SEI NAL (type 6, single-byte AVC NAL header) whose payload
// is one user-data-unregistered message (type 5): a 4-byte magic, the base time in
// ticks, and a 4-byte reserved tail.
func seiNAL(ticks uint64) []byte {
	msg := u32(0x4D445345) // "MDSE"
	msg = append(msg, u64(ticks)...)
	msg = append(msg, []byte{0, 0, 0, 0}...)
	payload := []byte{5, byte(len(msg))}
	payload = append(payload, msg...)
	payload = append(payload, 0x80) // rbsp trailing bits
	// Emulation prevention: insert 0x03 after any 00 00.
	var esc []byte
	zeros := 0
	for _, c := range payload {
		if zeros >= 2 {
			esc = append(esc, 3)
			zeros = 0
		}
		esc = append(esc, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return append([]byte{0x06}, esc...)
}

// buildMoof writes moof{ mfhd, traf{ tfhd, tfdt, trun } } for one fragment.
// Every sample field is explicit so nothing depends on mvex defaults.
func buildMoof(spec TrackSpec, seq uint32, base uint64, n int, sync bool, frames [][]byte) []byte {
	tfhd := fullBox("tfhd", 0, 0x000020, concat(u32(spec.TrackID), u32(0x01010000)))
	tfdt := fullBox("tfdt", 1, 0, u64(base))
	trunBody := concat(u32(uint32(n)), u32(0)) // sample_count, data_offset placeholder
	for i := 0; i < n; i++ {
		flags := uint32(0x00010000) // sample_is_non_sync_sample
		if sync && i == 0 {
			flags = 0
		}
		trunBody = append(trunBody, u32(spec.FrameDur)...)
		trunBody = append(trunBody, u32(uint32(len(frames[i])))...)
		trunBody = append(trunBody, u32(flags)...)
	}
	trun := fullBox("trun", 0, 0x000701, trunBody)
	traf := boxOf("traf", concat(tfhd, tfdt, trun))
	mfhd := fullBox("mfhd", 0, 0, u32(seq))
	return boxOf("moof", concat(mfhd, traf))
}

// patchDataOffset rewrites the data_offset of the first trun. The trun flags
// used here always include 0x000001, so the field is the 4 bytes at ty+12.
func patchDataOffset(moof []byte, off int32) {
	i := bytes.Index(moof, []byte("trun"))
	if i < 0 || i+16 > len(moof) {
		return
	}
	binary.BigEndian.PutUint32(moof[i+12:], uint32(off))
}

// WriteFile writes data to dir/name and returns the path.
func WriteFile(dir, name string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		return "", fmt.Errorf("fixture: write %s: %w", p, err)
	}
	return p, nil
}

// RNG is a deterministic splitmix64 generator: fixtures stay stable across Go
// versions, unlike math/rand's sequence guarantees.
type RNG struct{ state uint64 }

// NewRNG seeds the generator.
func NewRNG(seed uint64) *RNG { return &RNG{state: seed} }

// Next returns the next 64-bit value.
func (r *RNG) Next() uint64 {
	r.state += 0x9E3779B97F4A7C15
	z := r.state
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}

// Float returns a value in [0,1).
func (r *RNG) Float() float64 { return float64(r.Next()>>11) / float64(1<<53) }

// Perm returns a deterministic permutation of [0,n).
func (r *RNG) Perm(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	for i := n - 1; i > 0; i-- {
		j := int(r.Next() % uint64(i+1))
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// IntN returns a value in [0,n), or 0 for n<=0.
func (r *RNG) IntN(n int) int {
	if n <= 0 {
		return 0
	}
	return int(r.Next() % uint64(n))
}

// EmsgEvent describes one DASH in-band event to append to a file.
type EmsgEvent struct {
	Timescale uint32
	Start     uint64
	Duration  uint32
	Scheme    string
	Value     string
	Message   []byte
}

// AppendEmsgs returns data with one emsg box per event appended after the last
// box. Events therefore never sit between a moof and its mdat, so fragment
// parsing is unaffected while metadata carriage is realistic.
func AppendEmsgs(data []byte, events []EmsgEvent) []byte {
	out := append([]byte(nil), data...)
	for _, e := range events {
		payload := []byte{1, 0, 0, 0} // version 1
		payload = append(payload, u32(e.Timescale)...)
		payload = append(payload, u64(e.Start)...)
		payload = append(payload, u32(e.Duration)...)
		payload = append(payload, u32(1)...) // id
		payload = append(payload, e.Scheme...)
		payload = append(payload, 0)
		payload = append(payload, e.Value...)
		payload = append(payload, 0)
		payload = append(payload, e.Message...)
		out = append(out, boxOf("emsg", payload)...)
	}
	return out
}
