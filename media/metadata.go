package media

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/abema/go-mp4"

	"mediad/timeline"
)

// Emsg is one timed DASH event carried in an emsg box or a circular buffer
// rebuild. Start is in the emsg's own timescale.
type Emsg struct {
	Version    uint8  `json:"version"`
	Scheme     string `json:"scheme"`
	Value      string `json:"value"`
	Timescale  uint32 `json:"timescale"`
	Start      uint64 `json:"start_ticks"`
	Duration   uint32 `json:"duration"`
	ID         uint32 `json:"id"`
	Message    []byte `json:"-"`
	MessageLen int    `json:"message_len"`
	Version0   bool   `json:"version0,omitempty"`
	// PresentationTimeDelta is kept for version-0 events anchored to the
	// enclosing fragment; 0 means "absolute".
	PresentationTimeDelta uint32 `json:"pts_delta,omitempty"`
	Offset                int64  `json:"offset"`
}

// ID3Tag is an in-band ID3v2 tag. Timestamped tags carry their frame time in
// the ID3 PRIV/timestamp frame when present, otherwise the enclosing sample
// time is used.
type ID3Tag struct {
	Size      int     `json:"size"`
	Version   int     `json:"version"`
	TrackTime *uint64 `json:"track_time,omitempty"`
	Title     string  `json:"title,omitempty"`
	Owner     string  `json:"owner,omitempty"`
	Offset    int64   `json:"offset"`
}

// Chapter is a chapter marker compatible with QuickTime "chpl" metadata.
type Chapter struct {
	StartMS  uint64 `json:"start_ms"`
	Title    string `json:"title"`
	TrackID  uint32 `json:"track_id,omitempty"`
	Offset   int64  `json:"offset"`
	Declared int    `json:"declared_bytes"`
}

// parseEmsg decodes one emsg box. A payload that does not exactly consume the
// box becomes a fatal issue at the box offset; the event is not emitted.
func (p *Presentation) parseEmsg(b box, fragBase uint64, issues *timeline.Issues) {
	loc := timeline.SourceLoc{Path: p.Path, Offset: b.Off}
	p.Regions.Container = append(p.Regions.Container, Span{Off: b.Off, Len: b.Hdr})
	// The metadata payload is everything after the fixed header fields; keep
	// it out of the container digest so a message edit does not force a
	// reparse.
	var e mp4.Emsg
	consumed, err := mp4.Unmarshal(bytes.NewReader(b.Payload), uint64(len(b.Payload)), &e, mp4.Context{})
	if err != nil {
		issues.Add(timeline.NewIssue(timeline.CodeMetadataBad, timeline.SeverityFatal, loc,
			"emsg payload does not parse: %v", err))
		return
	}
	if e.Timescale == 0 {
		issues.Add(timeline.NewIssue(timeline.CodeMetadataBad, timeline.SeverityFatal, loc,
			"emsg declares timescale 0"))
		return
	}
	if len(e.SchemeIdUri) == 0 {
		issues.Add(timeline.NewIssue(timeline.CodeMetadataBad, timeline.SeverityFatal, loc,
			"emsg has an empty scheme_id_uri"))
		return
	}
	if e.GetVersion() > 1 {
		issues.Add(timeline.NewIssue(timeline.CodeUnsupportedBox, timeline.SeverityFatal, loc,
			"emsg version %d is unsupported", e.GetVersion()))
		return
	}
	start := e.PresentationTime
	if e.GetVersion() == 0 {
		// Version 0 carries a delta from the start of the enclosing fragment
		// (ISO/IEC 23009-1 §5.10.3.3), expressed in the emsg timescale. The
		// anchor is the fragment base decode time; without one the value
		// cannot be placed on the timeline, so it is reported rather than
		// assumed to be absolute.
		if !p.haveFragBase {
			issues.Add(timeline.NewIssue(timeline.CodeMetadataBad, timeline.SeverityFatal, loc,
				"emsg v0 delta cannot be anchored: no preceding fragment base time"))
			return
		}
		baseTick := e.PresentationTimeDelta
		// Convert the fragment base from the video timescale into the emsg
		// timescale, rounding half away from zero.
		if p.lastFragTS == 0 || e.Timescale == 0 {
			issues.Add(timeline.NewIssue(timeline.CodeMetadataBad, timeline.SeverityFatal, loc,
				"emsg v0 has an unusable timescale"))
			return
		}
		base, err := (timeline.Tick{Value: p.lastFragBase, TB: timeline.Timebase{Ticks: p.lastFragTS}}).
			Convert(timeline.Timebase{Ticks: e.Timescale})
		if err != nil {
			issues.Add(timeline.NewIssue(timeline.CodeBadTimestamp, timeline.SeverityFatal, loc,
				"emsg v0 anchor cannot be converted: %v", err))
			return
		}
		start = base.Value + uint64(baseTick)
	}
	metaStart := b.Hdr + int64(consumed) - int64(len(e.MessageData))
	if metaStart < b.Hdr {
		metaStart = b.Hdr
	}
	p.Regions.Metadata = append(p.Regions.Metadata, Span{
		Off: b.Off + metaStart,
		Len: int64(len(e.MessageData)),
	})
	p.Emsgs = append(p.Emsgs, Emsg{
		Version:               e.GetVersion(),
		Scheme:                e.SchemeIdUri,
		Value:                 e.Value,
		Timescale:             e.Timescale,
		Start:                 start,
		Duration:              e.EventDuration,
		ID:                    e.Id,
		Message:               append([]byte(nil), e.MessageData...),
		MessageLen:            len(e.MessageData),
		Version0:              e.GetVersion() == 0,
		PresentationTimeDelta: e.PresentationTimeDelta,
		Offset:                b.Off,
	})
}

// parseChpl reads the QuickTime chapter list: a full box with a reserved
// byte, a 32-bit count, then count entries of (start_100ns uint64, title_len
// uint8, title, optional track id).
func (p *Presentation) parseChpl(b box, issues *timeline.Issues) {
	loc := timeline.SourceLoc{Path: p.Path, Offset: b.Off}
	p.Regions.Container = append(p.Regions.Container, Span{Off: b.Off, Len: b.Hdr})
	if len(b.Payload) < 5 {
		issues.Add(timeline.NewIssue(timeline.CodeMetadataBad, timeline.SeverityFatal, loc,
			"chpl payload of %d bytes is too short", len(b.Payload)))
		return
	}
	count := binary.BigEndian.Uint32(b.Payload[1:5])
	pos := 5
	for i := uint32(0); i < count; i++ {
		entryOff := pos
		if pos+9 > len(b.Payload) {
			issues.Add(timeline.NewIssue(timeline.CodeTruncatedBox, timeline.SeverityFatal,
				timeline.SourceLoc{Path: p.Path, Offset: b.Off + b.Hdr + int64(pos)},
				"chapter %d header is truncated", i))
			return
		}
		start := binary.BigEndian.Uint64(b.Payload[pos:])
		tl := int(b.Payload[pos+8])
		pos += 9
		if pos+tl > len(b.Payload) {
			issues.Add(timeline.NewIssue(timeline.CodeTruncatedBox, timeline.SeverityFatal,
				timeline.SourceLoc{Path: p.Path, Offset: b.Off + b.Hdr + int64(entryOff)},
				"chapter %d title of %d bytes is truncated", i, tl))
			return
		}
		title := string(b.Payload[pos : pos+tl])
		pos += tl
		if strings.ContainsRune(title, 0) {
			issues.Add(timeline.NewIssue(timeline.CodeMetadataBad, timeline.SeverityFatal,
				timeline.SourceLoc{Path: p.Path, Offset: b.Off + b.Hdr + int64(entryOff)},
				"chapter %d title contains a NUL byte", i))
			return
		}
		p.Regions.Metadata = append(p.Regions.Metadata, Span{
			Off: b.Off + b.Hdr + int64(entryOff), Len: int64(pos - entryOff),
		})
		p.Chapters = append(p.Chapters, Chapter{
			StartMS:  start / 10000,
			Title:    title,
			Offset:   b.Off + b.Hdr + int64(entryOff),
			Declared: tl,
		})
	}
}

// parseTopID3 handles a top-level "id3 " box, which some broadcast muxers emit
// between fragments.
func (p *Presentation) parseTopID3(b box, issues *timeline.Issues) {
	p.Regions.Container = append(p.Regions.Container, Span{Off: b.Off, Len: b.Hdr})
	tag, ok := parseID3(p.Path, b.Payload, b.Off+b.Hdr, b.Off+b.Hdr, issues)
	if !ok {
		return
	}
	p.Regions.Metadata = append(p.Regions.Metadata, Span{Off: b.Off + b.Hdr, Len: b.Size - b.Hdr})
	tag.Offset = b.Off
	p.ID3 = append(p.ID3, tag)
}

// parseID3 decodes the ID3v2 container. A declared syncsafe size that does not
// fit within the payload is fatal; the tag is never partially trusted.
func parseID3(path string, payload []byte, fileOff int64, locOff int64, issues *timeline.Issues) (ID3Tag, bool) {
	loc := timeline.SourceLoc{Path: path, Offset: locOff}
	if len(payload) < 10 {
		issues.Add(timeline.NewIssue(timeline.CodeMetadataBad, timeline.SeverityFatal, loc,
			"id3 tag header of %d bytes is truncated", len(payload)))
		return ID3Tag{}, false
	}
	if string(payload[:3]) != "ID3" {
		issues.Add(timeline.NewIssue(timeline.CodeMetadataBad, timeline.SeverityFatal, loc,
			"id3 tag has magic %q", payload[:3]))
		return ID3Tag{}, false
	}
	ver := int(payload[3])
	if payload[3] == 0xFF || payload[4] == 0xFF {
		issues.Add(timeline.NewIssue(timeline.CodeMetadataBad, timeline.SeverityFatal, loc,
			"id3 version bytes are 0xff"))
		return ID3Tag{}, false
	}
	size := int(payload[6])<<21 | int(payload[7])<<14 | int(payload[8])<<7 | int(payload[9])
	if size < 0 || 10+size > len(payload) {
		issues.Add(timeline.NewIssue(timeline.CodeMetadataBad, timeline.SeverityFatal, loc,
			"id3 declares %d payload bytes but %d are available", size, len(payload)-10))
		return ID3Tag{}, false
	}
	tag := ID3Tag{Size: 10 + size, Version: ver, Offset: fileOff}
	body := payload[10 : 10+size]
	if ver == 4 || ver == 3 {
		parseID3Frames(path, body, ver, &tag, locOff+10, issues)
	}
	return tag, true
}

// parseID3Frames walks ID3v2.3/2.4 frames far enough to extract the title and
// the PRIV timestamp used for sync measurements. Frame sizes are not
// syncsafe in v2.3 and syncsafe in v2.4; a size that overruns the body is a
// fatal truncation.
func parseID3Frames(path string, body []byte, ver int, tag *ID3Tag, base int64, issues *timeline.Issues) {
	pos := 0
	for pos+10 <= len(body) {
		id := string(body[pos : pos+4])
		if id == "\x00\x00\x00\x00" {
			return
		}
		var fsize int
		if ver == 4 {
			fsize = int(body[pos+4])<<21 | int(body[pos+5])<<14 | int(body[pos+6])<<7 | int(body[pos+7])
		} else {
			fsize = int(binary.BigEndian.Uint32(body[pos+4 : pos+8]))
		}
		if fsize < 0 || pos+10+fsize > len(body) {
			issues.Add(timeline.NewIssue(timeline.CodeMetadataBad, timeline.SeverityFatal,
				timeline.SourceLoc{Path: path, Offset: base + int64(pos)},
				"id3 frame %q declares %d bytes, %d available", id, fsize, len(body)-pos-10))
			return
		}
		data := body[pos+10 : pos+10+fsize]
		switch id {
		case "TIT2":
			if len(data) > 1 {
				tag.Title = strings.TrimRight(strings.TrimPrefix(string(data[1:]), "\x00"), "\x00")
			}
		case "PRIV":
			owner, rest, ok := cutZ(data)
			if ok {
				tag.Owner = owner
				if owner == "timestamp" && len(rest) >= 8 {
					v := binary.BigEndian.Uint64(rest[:8])
					tag.TrackTime = &v
				}
			}
		}
		pos += 10 + fsize
	}
}

func cutZ(b []byte) (string, []byte, bool) {
	for i := 0; i < len(b); i++ {
		if b[i] == 0 {
			return string(b[:i]), b[i+1:], true
		}
	}
	return "", nil, false
}

// ParseSEI extracts user-data-unregistered (type 5) and user-data-registered
// (type 4) SEI payloads from an Annex-B or length-prefixed access unit. Each
// returned payload is positioned for diagnostics.
type SEIPayload struct {
	Type   int    `json:"type"`
	Size   int    `json:"size"`
	Data   []byte `json:"-"`
	Offset int64  `json:"offset"`
}

// ParseSEI scans length-prefixed NAL units (4-byte lengths, as in an fMP4 AVC
// sample) and returns user-data SEI messages. Truncated NAL units are reported
// with their offset instead of being skipped silently.
func ParseSEI(sample []byte, base int64, path string, track string, issues *timeline.Issues) []SEIPayload {
	var out []SEIPayload
	pos := 0
	for pos+4 <= len(sample) {
		n := int(binary.BigEndian.Uint32(sample[pos:]))
		pos += 4
		if n <= 0 || pos+n > len(sample) {
			issues.Add(timeline.NewIssue(timeline.CodeTruncatedBox, timeline.SeverityFatal,
				timeline.SourceLoc{Path: path, Track: track, Offset: base + int64(pos-4)},
				"SEI NAL declares %d bytes, %d available", n, len(sample)-pos))
			return out
		}
		nal := sample[pos : pos+n]
		pos += n
		if len(nal) < 2 {
			continue
		}
		// NAL header: forbidden_zero(1) nal_ref_idc(2) nal_unit_type(5)
		typ := int(nal[0] & 0x1f)
		if typ != 6 { // SEI
			continue
		}
		body := trimEmulation(nal[1:])
		p := 0
		for p < len(body) {
			// rbsp_trailing_bits: a stop bit followed by zero padding. A
			// lone 0x80 (or 0x00 padding) is not an SEI message.
			if body[p] == 0x80 && allZero(body[p+1:]) {
				break
			}
			if body[p] == 0x00 && allZero(body[p:]) {
				break
			}
			pt, n1, ok := seiField(body[p:])
			if !ok {
				break
			}
			p += n1
			ps, n2, ok := seiField(body[p:])
			if !ok || p+n2+ps > len(body) {
				issues.Add(timeline.NewIssue(timeline.CodeMetadataBad, timeline.SeverityFatal,
					timeline.SourceLoc{Path: path, Track: track, Offset: base + int64(pos-n) + int64(p)},
					"SEI message declares %d payload bytes, %d available", ps, len(body)-p-n2))
				return out
			}
			p += n2
			if pt == 4 || pt == 5 {
				out = append(out, SEIPayload{Type: pt, Size: ps, Data: body[p : p+ps], Offset: base + int64(pos-n)})
			}
			p += ps
			if pt == 0x80 { // rbsp trailing
				break
			}
		}
	}
	return out
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// seiField decodes one payloadType/payloadSize header field (0xff chains).
func seiField(b []byte) (val int, used int, ok bool) {
	for used < len(b) {
		if b[used] != 0xff {
			val += int(b[used])
			return val, used + 1, true
		}
		val += 255
		used++
	}
	return 0, 0, false
}

// trimEmulation removes 0x000003 escape sequences from an RBSP.
func trimEmulation(b []byte) []byte {
	out := make([]byte, 0, len(b))
	zeros := 0
	for _, c := range b {
		if zeros >= 2 && c == 3 {
			zeros = 0
			continue
		}
		out = append(out, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

// SEIKey returns a stable identity for duplicate suppression.
func SEIKey(s SEIPayload) string {
	h := hex.EncodeToString(s.Data)
	if len(h) > 32 {
		h = h[:32]
	}
	return fmt.Sprintf("sei:%d:%s", s.Type, h)
}
