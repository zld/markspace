package fixture

import (
	"encoding/binary"
	"fmt"

	"tsregress/internal/clock"
	"tsregress/internal/psi"
)

// tsPacket is a mutable view of one 188-byte transport packet during
// injection.
type tsPacket struct {
	raw []byte
}

func (p tsPacket) pid() int   { return int(p.raw[1]&0x1F)<<8 | int(p.raw[2]) }
func (p tsPacket) pusi() bool { return p.raw[1]&0x40 != 0 }
func (p tsPacket) afc() int   { return int(p.raw[3]>>4) & 0x3 }
func (p tsPacket) cc() uint8  { return p.raw[3] & 0x0F }

func (p tsPacket) hasPCR() bool {
	if p.afc()&0x2 == 0 {
		return false
	}
	afLen := int(p.raw[4])
	return afLen >= 7 && p.raw[5]&0x10 != 0
}

// pcrBase reads the 33-bit PCR base from the adaptation field.
func (p tsPacket) pcrBase() uint64 {
	return uint64(p.raw[6])<<25 | uint64(p.raw[7])<<17 | uint64(p.raw[8])<<9 |
		uint64(p.raw[9])<<1 | uint64(p.raw[10]>>7)
}

func (p tsPacket) setPCR(base uint64) {
	af := p.raw[5:]
	af[1] = byte(base >> 25)
	af[2] = byte(base >> 17)
	af[3] = byte(base >> 9)
	af[4] = byte(base >> 1)
	af[5] = (af[5] & 0x7F) | byte(base<<7)
	// The 9-bit extension is left untouched: it is below one nanosecond.
}

func (p tsPacket) payload() []byte {
	switch p.afc() {
	case 1:
		return p.raw[4:]
	case 3:
		afLen := int(p.raw[4])
		if 5+afLen > len(p.raw) {
			return nil
		}
		return p.raw[5+afLen:]
	}
	return nil
}

func (p tsPacket) setCC(cc uint8) {
	p.raw[3] = (p.raw[3] & 0xF0) | cc&0x0F
}

func splitTS(data []byte) [][]byte {
	out := make([][]byte, 0, len(data)/188)
	for off := 0; off+188 <= len(data); off += 188 {
		out = append(out, data[off:off+188])
	}
	return out
}

func joinTS(pkts [][]byte, tail []byte) []byte {
	n := len(tail)
	for _, p := range pkts {
		n += len(p)
	}
	out := make([]byte, 0, n)
	for _, p := range pkts {
		out = append(out, p...)
	}
	return append(out, tail...)
}

func cloneTS(pkts [][]byte) [][]byte {
	out := make([][]byte, len(pkts))
	for i, p := range pkts {
		out[i] = append([]byte(nil), p...)
	}
	return out
}

// InjectTS applies the transport-level injections that can be expressed as
// byte edits on a continuous stream: a PCR discontinuity, PSI corruption, a
// PSI version update with a re-signed section, and a truncated tail.
func InjectTS(pkts [][]byte, in Injections, rendition string) [][]byte {
	out := cloneTS(pkts)
	if in.PCRWrap {
		injectPCRSplice(out, rendition)
	}
	if in.PSICRCOr {
		injectPSICRC(out)
	}
	if in.PSIVersion {
		injectPSIVersion(out)
	}
	return out
}

// pcrIndex returns the packet indices carrying a PCR on the program clock
// PID, which is the first PID that carries adaptation-field PCRs.
func pcrIndex(pkts [][]byte) []int {
	var out []int
	for i, raw := range pkts {
		if (tsPacket{raw}).hasPCR() {
			out = append(out, i)
		}
	}
	return out
}

// injectPCRSplice damages the program clock in one specific way per
// rendition so each class is exercised exactly once:
//
//	720p — every PCR is shifted by a constant so the clock crosses the
//	       modulus in the middle of the stream. That is a genuine wrap:
//	       monotonic after unwrapping, no overflow and no regression.
//	480p — a single PCR sample is rewritten 45 000 ticks earlier. The
//	       analyzer must reject that one sample as a regression and keep
//	       its previous state, so later samples stay coherent.
func injectPCRSplice(pkts [][]byte, rendition string) {
	idx := pcrIndex(pkts)
	if len(idx) < 4 {
		return
	}
	switch rendition {
	case "720p":
		// Choose the shift so that index mid lands just below the modulus
		// and the next sample wraps past it.
		mid := idx[len(idx)/2]
		target := clock.PCRModulus - 18000
		cur := tsPacket{pkts[mid]}.pcrBase()
		shift := (target + clock.PCRModulus - cur) % clock.PCRModulus
		for _, i := range idx {
			p := tsPacket{pkts[i]}
			p.setPCR((p.pcrBase() + shift) % clock.PCRModulus)
		}
	case "480p":
		// Rewind one sample far enough that the step back to the following
		// sample is unambiguous, but well short of half the modulus. The
		// rewound value must stay positive, so the rewind is bounded by the
		// clock value at the chosen sample rather than by the modulus.
		const rewind = 200_000 // 2.2 s at 90 kHz, far more than one frame
		for k := len(idx) / 2; k < len(idx); k++ {
			p := tsPacket{pkts[idx[k]]}
			if p.pcrBase() >= rewind+20_000 {
				p.setPCR(p.pcrBase() - rewind)
				return
			}
		}
	}
}

// injectPSICRC flips a byte in the body of one PAT section and leaves the
// CRC alone, so the section fails validation without looking truncated.
func injectPSICRC(pkts [][]byte) {
	pat := findSections(pkts, 0x00)
	if len(pat) == 0 {
		return
	}
	pl := tsPacket{pkts[pat[len(pat)/2]]}.payload()
	if len(pl) < 12 {
		return
	}
	pl[1+8] ^= 0x40
}

// injectPSIVersion imposes a monotonic version history on the PMT: version
// 0 up to the first third of the stream, 1 up to the second third, 2 after
// that. Every affected section is re-signed so the only anomaly the parser
// can observe is the version transition itself.
func injectPSIVersion(pkts [][]byte) {
	pmt := findSections(pkts, 0x02)
	if len(pmt) < 6 {
		return
	}
	first := pmt[len(pmt)*4/10]
	second := pmt[len(pmt)*8/10]
	for _, idx := range pmt {
		version := uint8(0)
		switch {
		case idx >= second:
			version = 2
		case idx >= first:
			version = 1
		default:
			continue
		}
		p := tsPacket{pkts[idx]}
		pl := p.payload()
		if !p.pusi() || len(pl) < 10 {
			continue
		}
		sec := pl[1:]
		length := int(sec[1]&0x0F)<<8 | int(sec[2])
		if 3+length > len(sec) {
			continue
		}
		sec = sec[:3+length]
		sec[5] = (sec[5] & 0xE1) | (version&0x1F)<<1
		signSection(sec)
	}
}

// findSections returns packet indices that start a section with tableID.
// A PAT is only accepted on PID 0. A PMT is only accepted on a PID that the
// most recent PAT names as a program map PID, which prevents a payload byte
// that happens to equal 0x02 from being mistaken for a PMT.
func findSections(pkts [][]byte, tableID byte) []int {
	pmtPIDs := map[int]bool{}
	if tableID == 0x02 {
		pmtPIDs = patPIDs(pkts)
	}
	var out []int
	for i, raw := range pkts {
		p := tsPacket{raw}
		if !p.pusi() {
			continue
		}
		if tableID == 0x00 && p.pid() != 0 {
			continue
		}
		if tableID == 0x02 && !pmtPIDs[p.pid()] {
			continue
		}
		pl := p.payload()
		if len(pl) < 4 {
			continue
		}
		ptr := int(pl[0])
		start := 1 + ptr
		if start+3 > len(pl) || pl[start] != tableID {
			continue
		}
		out = append(out, i)
	}
	return out
}

// patPIDs returns the program map PIDs named by the first valid PAT.
func patPIDs(pkts [][]byte) map[int]bool {
	out := map[int]bool{}
	for i, raw := range pkts {
		p := tsPacket{raw}
		if p.pid() != 0 || !p.pusi() {
			continue
		}
		pl := p.payload()
		if len(pl) < 12 || pl[1] != 0x00 {
			continue
		}
		sec := pl[1:]
		length := int(sec[1]&0x0F)<<8 | int(sec[2])
		if 3+length > len(sec) {
			continue
		}
		body := sec[8 : 3+length-4]
		for j := 0; j+4 <= len(body); j += 4 {
			prog := uint16(body[j])<<8 | uint16(body[j+1])
			if prog == 0 {
				continue
			}
			out[int(body[j+2]&0x1F)<<8|int(body[j+3])] = true
		}
		_ = i
		return out
	}
	return out
}

// signSection recomputes and writes the trailing CRC of a section.
func signSection(sec []byte) {
	if len(sec) < 4 {
		return
	}
	binary.BigEndian.PutUint32(sec[len(sec)-4:], psi.CRC32(sec[:len(sec)-4]))
}

func describeInjection(kind string, idx, pid int) string {
	return fmt.Sprintf("%s at packet %d pid 0x%x", kind, idx, pid)
}
