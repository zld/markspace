package psi

import (
	"testing"

	"tsregress/internal/fault"
)

// section assembles a syntactically valid PSI section with a correct CRC.
func section(tableID byte, version uint8, current bool, body []byte) []byte {
	return sectionExt(tableID, 1, version, current, body)
}

func sectionExt(tableID byte, ext uint16, version uint8, current bool, body []byte) []byte {
	// Layout: table_id, section_length(2), table_id_extension(2),
	// version/current(1), section_number, last_section, body, CRC(4).
	// section_length counts everything after the first three bytes.
	n := len(body) + 9
	sec := make([]byte, 3+n)
	sec[0] = tableID
	sec[1] = 0xB0 | byte((n>>8)&0x0F)
	sec[2] = byte(n)
	sec[3] = byte(ext >> 8) // table_id_extension high
	sec[4] = byte(ext)      // table_id_extension low
	sec[5] = 0xC0 | (version&0x1F)<<1
	if current {
		sec[5] |= 1
	}
	sec[6] = 0
	sec[7] = 0
	copy(sec[8:], body)
	crc := CRC32(sec[:len(sec)-4])
	sec[len(sec)-4] = byte(crc >> 24)
	sec[len(sec)-3] = byte(crc >> 16)
	sec[len(sec)-2] = byte(crc >> 8)
	sec[len(sec)-1] = byte(crc)
	return sec
}

func patBody(prog uint16, pid int) []byte {
	return []byte{byte(prog >> 8), byte(prog), byte(pid>>8) & 0x1F, byte(pid)}
}

// pmtBody builds a PMT body after the extended header: PCR_PID,
// program_info_length and the elementary stream loop.
func pmtBody(pcrPID int, streams ...[2]int) []byte {
	body := []byte{byte(pcrPID>>8) & 0x1F, byte(pcrPID), 0xF0, 0x00}
	for _, s := range streams {
		body = append(body, byte(s[0]), byte(s[1]>>8)&0x1F, byte(s[1]), 0xF0, 0x00)
	}
	return body
}

// wrap adds the pointer field and pads to a whole packet.
func payload(sec []byte, pusi bool) []byte {
	if !pusi {
		return append([]byte(nil), sec...)
	}
	out := []byte{0x00}
	out = append(out, sec...)
	return out
}

func feed(a *Assembler, pid int, sec []byte, ordinal uint64) {
	a.Feed(pid, payload(sec, true), true, false, ordinal, int64(ordinal)*188)
}

func TestCRCValidation(t *testing.T) {
	sec := section(0x00, 0, true, patBody(1, 0x1000))
	if CRC32(sec) != 0 {
		t.Fatalf("valid section residue = %#x", CRC32(sec))
	}
	sec[8] ^= 0xFF
	if CRC32(sec) == 0 {
		t.Fatal("corrupted section still validates")
	}
}

func TestPATAndPMTActivate(t *testing.T) {
	a := NewAssembler(Options{})
	feed(a, 0, section(0x00, 0, true, patBody(1, 0x1000)), 0)
	pat := a.Active("PAT", 0, 0)
	if pat == nil || len(pat.Programs) != 1 || pat.Programs[0].PID != 0x1000 {
		t.Fatalf("PAT = %+v", pat)
	}
	feed(a, 0x1000, sectionExt(0x02, 1, 0, true, pmtBody(0x0100, [2]int{0x1B, 0x0100}, [2]int{0x0F, 0x0101})), 5)
	pmt := a.Active("PMT", 0x1000, 1)
	if pmt == nil || pmt.PCRPID != 0x0100 || len(pmt.Streams) != 2 {
		t.Fatalf("PMT = %+v", pmt)
	}
	if pmt.Streams[0].Type != 0x1B || pmt.Streams[1].PID != 0x0101 {
		t.Fatalf("streams = %+v", pmt.Streams)
	}
}

func TestCRCFailureIsolatedAndTableUntouched(t *testing.T) {
	a := NewAssembler(Options{})
	feed(a, 0, section(0x00, 0, true, patBody(1, 0x1000)), 0)
	bad := section(0x00, 1, true, patBody(1, 0x2000))
	bad[8] ^= 0xFF
	feed(a, 0, bad, 3)
	pat := a.Active("PAT", 0, 0)
	if pat == nil || pat.Version != 0 || pat.Programs[0].PID != 0x1000 {
		t.Fatalf("active PAT changed after CRC failure: %+v", pat)
	}
	var crcEvents int
	for _, e := range a.Events() {
		if e.Code == fault.CodePSICRC {
			crcEvents++
			if !e.PIDKnown || e.PID != 0 {
				t.Fatalf("crc event pid = %+v", e)
			}
			if e.Span.Empty() || e.Severity != fault.SevError {
				t.Fatalf("crc event = %+v", e)
			}
		}
	}
	if crcEvents != 1 {
		t.Fatalf("crc events = %d, want 1", crcEvents)
	}
}

func TestVersionUpdateClosesInterval(t *testing.T) {
	a := NewAssembler(Options{})
	feed(a, 0, section(0x00, 0, true, patBody(1, 0x1000)), 0)
	feed(a, 0, section(0x00, 1, true, patBody(1, 0x2000)), 10)
	feed(a, 0, section(0x00, 1, true, patBody(1, 0x2000)), 12) // repeat: idempotent
	tables := a.Tables()
	if len(tables) != 1 {
		t.Fatalf("tables = %d, want 1", len(tables))
	}
	// The map holds the newest version only; the event records both.
	var changes int
	var ev fault.Event
	for _, e := range a.Events() {
		if e.Code == fault.CodePSIVersion {
			changes++
			ev = e
		}
	}
	if changes != 1 {
		t.Fatalf("version events = %d, want 1", changes)
	}
	if ev.Span.Start != 0 || ev.Span.End != 10 {
		t.Fatalf("version interval = %+v, want [0,10)", ev.Span)
	}
	if a.Active("PAT", 0, 0).Version != 1 {
		t.Fatal("new version not active")
	}
}

func TestSectionSplitAcrossPackets(t *testing.T) {
	a := NewAssembler(Options{})
	sec := section(0x00, 0, true, patBody(1, 0x1000))
	a.Feed(0, append([]byte{0x00}, sec[:5]...), true, false, 0, 0)
	a.Feed(0, sec[5:], false, false, 1, 188)
	if a.Active("PAT", 0, 0) == nil {
		t.Fatal("split section not assembled")
	}
}

func TestContinuityBreakDropsPartial(t *testing.T) {
	a := NewAssembler(Options{})
	sec := section(0x00, 0, true, patBody(1, 0x1000))
	a.Feed(0, append([]byte{0x00}, sec[:5]...), true, false, 0, 0)
	if a.pending[0] == nil || len(a.pending[0].buf) == 0 {
		t.Fatal("no partial section assembled")
	}
	a.DropPID(0, 1, 188)
	if p, ok := a.pending[0]; ok && len(p.buf) != 0 {
		t.Fatal("partial bytes not discarded")
	}
	found := false
	for _, e := range a.Events() {
		if e.Code == fault.CodePSISectionLost {
			found = true
		}
	}
	if !found {
		t.Fatal("no section-lost event")
	}
}

func TestUnknownPIDIgnored(t *testing.T) {
	a := NewAssembler(Options{})
	a.Feed(0x1FFF, []byte{0x00, 0x00}, true, false, 0, 0)
	if len(a.Events()) != 0 || len(a.Tables()) != 0 {
		t.Fatal("null PID produced state")
	}
}
