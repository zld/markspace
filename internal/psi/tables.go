// Package psi assembles MPEG-2 PSI sections from transport-stream payloads,
// validates their CRC, and tracks PAT/PMT version lifetimes as half-open
// input-ordinal intervals. A CRC failure is reported on its own and never
// changes the active table: a corrupt section carries no trustworthy data.
package psi

import (
	"encoding/json"
	"fmt"

	"tsregress/internal/fault"
)

// PID constants.
const (
	PIDPAT  = 0
	PIDCAT  = 1
	PIDTSDT = 2
	PIDNull = 0x1FFF
)

// MaxSectionLength is the largest legal section payload including its CRC.
const MaxSectionLength = 1021

// CRC32 computes the MPEG-2 CRC-32 of data (polynomial 0x04C11DB7, initial
// value all ones, no final inversion).
func CRC32(data []byte) uint32 {
	crc := uint32(0xFFFFFFFF)
	for _, b := range data {
		crc = crc<<8 ^ crcTable[byte(crc>>24)^b]
	}
	return crc
}

var crcTable [256]uint32

func init() {
	for i := 0; i < 256; i++ {
		c := uint32(i) << 24
		for j := 0; j < 8; j++ {
			if c&0x80000000 != 0 {
				c = c<<1 ^ 0x04C11DB7
			} else {
				c <<= 1
			}
		}
		crcTable[i] = c
	}
}

// Section is one complete PSI section as transmitted.
type Section struct {
	PID        int
	TableID    uint8
	Version    uint8
	Current    bool
	Number     uint8
	LastNumber uint8
	Ext        uint16 // table_id_extension: transport_stream_id (PAT) or program_number (PMT)
	Body       []byte // payload after the 5-byte extended header, without CRC
	CRC        uint32
	Ordinal    uint64 // input ordinal of the packet that completed it
	Offset     int64
	// Started/Ended bracket the input ordinals the section's bytes came
	// from, so a CRC failure can point at the whole span.
	Started uint64
	Ended   uint64
}

// Program is a PAT entry.
type Program struct {
	Number uint16
	PID    int
}

// Stream is one PMT elementary stream entry.
type Stream struct {
	Type      uint8
	PID       int
	InfoBytes []byte
}

// Table is an active PAT or PMT version with the interval over which it was
// in force.
type Table struct {
	Kind        string // "PAT" or "PMT"
	PID         int
	Version     uint8
	Program     uint16 // PMT only
	PCRPID      int
	Programs    []Program
	Streams     []Stream
	FromOrdinal uint64
	// ToOrdinal is the ordinal at which a newer version took over; it stays
	// at its zero value while the table is still active.
	ToOrdinal uint64
	Active    bool
	// FromOffset is the input byte offset where this version first became
	// active; useful for traceability from the anomaly list.
	FromOffset int64
}

// Interval returns the half-open effective interval. For an active table the
// end is the current input ordinal passed by the caller.
func (t Table) Interval(current uint64) fault.Interval {
	end := t.ToOrdinal
	if t.Active {
		end = current
	}
	return fault.Interval{Start: t.FromOrdinal, End: end}
}

// Options configure a section assembler.
type Options struct {
	OnEvent func(fault.Event)
	// OnTable is called whenever a complete, valid table becomes active or
	// is superseded.
	OnTable func(prev, next *Table, changeOrdinal uint64)
}

// Assembler tracks per-PID partial sections and the active table versions.
type Assembler struct {
	opts    Options
	pending map[int]*partial
	tables  map[string]*Table // key kind:pid:program
	order   []string          // deterministic iteration order
	events  []fault.Event
	ordinal uint64
	// activations counts first-time and changed table versions, which is
	// what the terminal summary reports as PSI versions.
	activations int
}

type partial struct {
	buf     []byte
	need    int // total section size once known; 0 until header parsed
	started uint64
	offset  int64
	valid   bool
}

// NewAssembler returns an empty assembler.
func NewAssembler(opts Options) *Assembler {
	return &Assembler{
		opts:    opts,
		pending: make(map[int]*partial),
		tables:  make(map[string]*Table),
	}
}

// FeedSection routes a transport payload to the assembler only when its PID
// can carry a section this kernel interprets. The active PAT is consulted
// for PMT PIDs, so a table that appears after its PAT is still assembled.
func (a *Assembler) FeedSection(pid int, payload []byte, pusi, discont bool, ordinal uint64, offset int64) {
	if pid != PIDPAT && pid != PIDCAT && pid != PIDTSDT && !a.isPMTPID(pid) {
		return
	}
	a.Feed(pid, payload, pusi, discont, ordinal, offset)
}

// Pending returns the number of PIDs with a partially assembled section.
func (a *Assembler) Pending() int {
	n := 0
	for _, p := range a.pending {
		if len(p.buf) > 0 {
			n++
		}
	}
	return n
}

// VersionCount returns how many table versions have become active,
// including the first version of each table. Repeats are not counted.
func (a *Assembler) VersionCount() int { return a.activations }

// Events returns every PSI anomaly observed so far.
func (a *Assembler) Events() []fault.Event {
	out := make([]fault.Event, len(a.events))
	copy(out, a.events)
	return out
}

func (a *Assembler) emit(ev fault.Event) {
	a.events = append(a.events, ev)
	if a.opts.OnEvent != nil {
		a.opts.OnEvent(ev)
	}
}

// EmitNew appends every not-yet-emitted event to dst and clears the
// assembler's own list.
func (a *Assembler) EmitNew(dst []fault.Event) []fault.Event {
	dst = append(dst, a.events...)
	a.events = a.events[:0]
	return dst
}

// Tables returns all known table versions, oldest activation first, copied.
func (a *Assembler) Tables() []Table {
	out := make([]Table, 0, len(a.order))
	for _, k := range a.order {
		t := a.tables[k]
		cp := *t
		cp.Programs = append([]Program(nil), t.Programs...)
		cp.Streams = append([]Stream(nil), t.Streams...)
		out = append(out, cp)
	}
	return out
}

// Active returns the currently active table for kind and PID, if any.
func (a *Assembler) Active(kind string, pid int, program uint16) *Table {
	t, ok := a.tables[tableKey(kind, pid, program)]
	if !ok || !t.Active {
		return nil
	}
	cp := *t
	return &cp
}

// DropPID records that a continuity break means any partial section on pid
// cannot be completed. The partial bytes are discarded and an event notes
// the lost section.
func (a *Assembler) DropPID(pid int, ordinal uint64, offset int64) {
	p, ok := a.pending[pid]
	if !ok || len(p.buf) == 0 {
		return
	}
	a.emit(fault.Event{
		Code: fault.CodePSISectionLost, Source: fault.SourcePSI, Severity: fault.SevWarning,
		Recovery: fault.RecoveredResynced, PID: pid, PIDKnown: true,
		PacketOffset: offset, Ordinal: ordinal,
		Span:   fault.Interval{Start: p.started, End: ordinal + 1},
		Detail: fmt.Sprintf("discarded %d partial section bytes after continuity break", len(p.buf)),
		Extra:  map[string]string{"partial_bytes": fmt.Sprintf("%d", len(p.buf))},
	})
	delete(a.pending, pid)
}

// Feed appends transport-stream payload bytes for pid. pusi marks the start
// of a new section (a pointer_field leads the payload); ordinal and offset
// identify the packet that carried these bytes.
func (a *Assembler) Feed(pid int, payload []byte, pusi bool, discont bool, ordinal uint64, offset int64) {
	a.ordinal = ordinal
	if pid != PIDPAT && !a.isPMTPID(pid) && pid != PIDCAT && pid != PIDTSDT {
		// Sections may legally appear on other PIDs, but this kernel only
		// interprets PAT/PMT/CAT/TSDT; ignore the rest.
		return
	}
	if discont {
		a.DropPID(pid, ordinal, offset)
	}
	pos := 0
	if pusi {
		if len(payload) == 0 {
			return
		}
		ptr := int(payload[0])
		pos = 1
		if ptr > 0 && ptr <= len(payload)-pos {
			// Complete the section started in an earlier packet.
			a.append(pid, payload[pos:pos+ptr], ordinal, offset)
			pos += ptr
		} else if ptr > len(payload)-pos {
			a.DropPID(pid, ordinal, offset)
			return
		}
		if pos < len(payload) {
			// pointer_field marks a section boundary: discard any partial
			// that was not finished exactly at the pointer.
			if p := a.pending[pid]; p != nil && len(p.buf) > 0 {
				a.DropPID(pid, ordinal, offset)
			}
			a.start(pid, ordinal, offset)
		}
	}
	if pos < len(payload) {
		a.append(pid, payload[pos:], ordinal, offset)
	}
}

func (a *Assembler) start(pid int, ordinal uint64, offset int64) {
	a.pending[pid] = &partial{started: ordinal, offset: offset, valid: true}
}

func (a *Assembler) append(pid int, data []byte, ordinal uint64, offset int64) {
	if len(data) == 0 {
		return
	}
	p, ok := a.pending[pid]
	if !ok {
		// Continuation without a known start: cannot trust this data.
		return
	}
	p.buf = append(p.buf, data...)
	if p.need == 0 {
		if len(p.buf) < 3 {
			return
		}
		length := int(p.buf[1]&0x0F)<<8 | int(p.buf[2])
		if length > MaxSectionLength || length < 4 {
			// Unusable header: resynchronize at the next pointer_field.
			a.emit(fault.Event{
				Code: fault.CodePSIMissing, Source: fault.SourcePSI, Severity: fault.SevWarning,
				Recovery: fault.RecoveredResynced, PID: pid, PIDKnown: true,
				PacketOffset: offset, Ordinal: ordinal,
				Span:   fault.Interval{Start: p.started, End: ordinal + 1},
				Detail: fmt.Sprintf("illegal section_length %d", length),
			})
			delete(a.pending, pid)
			return
		}
		p.need = 3 + length
	}
	if len(p.buf) < p.need {
		return
	}
	sectionBytes := append([]byte(nil), p.buf[:p.need]...)
	delete(a.pending, pid)
	a.finish(pid, sectionBytes, p.started, ordinal, offset)
}

func (a *Assembler) finish(pid int, raw []byte, started, ordinal uint64, offset int64) {
	want := CRC32(raw)
	if want != 0 {
		// A nonzero residue over the whole section including its CRC means
		// the section is corrupt. It is reported, and the active table is
		// left untouched.
		a.emit(fault.Event{
			Code: fault.CodePSICRC, Source: fault.SourcePSI, Severity: fault.SevError,
			Recovery: fault.RecoveredContinued, PID: pid, PIDKnown: true,
			PacketOffset: offset, Ordinal: ordinal,
			Span:   fault.Interval{Start: started, End: ordinal + 1},
			Detail: fmt.Sprintf("section table_id=0x%02x crc mismatch", raw[0]),
			Extra: map[string]string{
				"table_id": fmt.Sprintf("0x%02x", raw[0]),
				"crc":      fmt.Sprintf("0x%08x", crcStored(raw)),
			},
		})
		return
	}
	if len(raw) < 8 {
		return
	}
	sec := Section{
		PID: pid, TableID: raw[0],
		Version:    (raw[5] >> 1) & 0x1F,
		Current:    raw[5]&1 != 0,
		Number:     raw[6],
		LastNumber: raw[7],
		Ext:        uint16(raw[3])<<8 | uint16(raw[4]),
		Body:       raw[8 : len(raw)-4],
		CRC:        crcStored(raw),
		Ordinal:    ordinal, Offset: offset,
		Started: started, Ended: ordinal,
	}
	if !sec.Current {
		return // next tables are not in force
	}
	switch sec.TableID {
	case 0x00:
		a.applyPAT(sec)
	case 0x02:
		a.applyPMT(sec)
	}
}

func crcStored(raw []byte) uint32 {
	if len(raw) < 4 {
		return 0
	}
	b := raw[len(raw)-4:]
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func (a *Assembler) applyPAT(sec Section) {
	body := sec.Body
	if len(body) < 4 {
		return
	}
	progs := make([]Program, 0, len(body)/4)
	for i := 0; i+4 <= len(body); i += 4 {
		num := uint16(body[i])<<8 | uint16(body[i+1])
		pid := int(body[i+2]&0x1F)<<8 | int(body[i+3])
		if num == 0 {
			continue // network PID
		}
		progs = append(progs, Program{Number: num, PID: pid})
	}
	t := &Table{Kind: "PAT", PID: sec.PID, Version: sec.Version, Programs: progs,
		FromOrdinal: sec.Ordinal, FromOffset: sec.Offset, Active: true}
	a.activate(t, sec.Ordinal)
}

func (a *Assembler) applyPMT(sec Section) {
	body := sec.Body
	// After the extended header the PMT body is PCR_PID(2),
	// program_info_length(2), program_info, then the stream loop.
	if len(body) < 4 {
		return
	}
	program := sec.Ext
	pcrPID := int(body[0]&0x1F)<<8 | int(body[1])
	infoLen := int(body[2]&0x0F)<<8 | int(body[3])
	pos := 4 + infoLen
	if pos > len(body) {
		return
	}
	streams := make([]Stream, 0, 4)
	for pos+5 <= len(body) {
		typ := body[pos]
		pid := int(body[pos+1]&0x1F)<<8 | int(body[pos+2])
		esLen := int(body[pos+3]&0x0F)<<8 | int(body[pos+4])
		next := pos + 5 + esLen
		if next > len(body) {
			break
		}
		streams = append(streams, Stream{Type: typ, PID: pid, InfoBytes: body[pos+5 : next]})
		pos = next
	}
	t := &Table{Kind: "PMT", PID: sec.PID, Version: sec.Version, Program: program,
		PCRPID: pcrPID, Streams: streams,
		FromOrdinal: sec.Ordinal, FromOffset: sec.Offset, Active: true}
	a.activate(t, sec.Ordinal)
}

func tableKey(kind string, pid int, program uint16) string {
	if kind == "PMT" {
		return fmt.Sprintf("PMT:%d:%d", pid, program)
	}
	return fmt.Sprintf("%s:%d", kind, pid)
}

// activate installs t as the current version of its table. If an older
// version was active, its interval is closed immediately before the new one
// takes effect and a version-change event records both intervals. Repeating
// the same version is idempotent and produces no event.
func (a *Assembler) activate(t *Table, ordinal uint64) {
	key := tableKey(t.Kind, t.PID, t.Program)
	if prev, ok := a.tables[key]; ok && prev.Active {
		if prev.Version == t.Version {
			return
		}
		a.activations++
		prev.Active = false
		prev.ToOrdinal = ordinal
		// Report the transition at the first packet of the new version so
		// the event sits inside the interval it introduces rather than
		// inside the one it closes.
		evOrdinal := ordinal
		if t.FromOrdinal > evOrdinal {
			evOrdinal = t.FromOrdinal
		}
		a.emit(fault.Event{
			Code: fault.CodePSIVersion, Source: fault.SourcePSI, Severity: fault.SevInfo,
			Recovery: fault.RecoveredContinued, PID: t.PID, PIDKnown: true,
			PacketOffset: t.FromOffset, Ordinal: ordinal,
			Span:   prev.Interval(ordinal),
			Detail: fmt.Sprintf("%s version %d -> %d", t.Kind, prev.Version, t.Version),
			Extra: map[string]string{
				"kind": t.Kind, "program": fmt.Sprintf("%d", t.Program),
				"old_version": fmt.Sprintf("%d", prev.Version),
				"new_version": fmt.Sprintf("%d", t.Version),
				"from":        fmt.Sprintf("%d", prev.FromOrdinal),
				"to":          fmt.Sprintf("%d", ordinal),
			},
		})
		cp := *prev
		if a.opts.OnTable != nil {
			a.opts.OnTable(&cp, t, ordinal)
		}
	} else {
		a.activations++
		if a.opts.OnTable != nil {
			a.opts.OnTable(nil, t, ordinal)
		}
	}
	a.tables[key] = t
	found := false
	for _, k := range a.order {
		if k == key {
			found = true
			break
		}
	}
	if !found {
		a.order = append(a.order, key)
	}
}

func (a *Assembler) isPMTPID(pid int) bool {
	for _, t := range a.tables {
		if t.Kind == "PAT" && t.Active {
			for _, p := range t.Programs {
				if p.PID == pid {
					return true
				}
			}
		}
	}
	return false
}

// tableDTO is the serialized form of a Table.
type tableDTO struct {
	Kind        string    `json:"kind"`
	PID         int       `json:"pid"`
	Version     uint8     `json:"version"`
	Program     uint16    `json:"program"`
	PCRPID      int       `json:"pcr_pid"`
	Programs    []Program `json:"programs,omitempty"`
	Streams     []Stream  `json:"streams,omitempty"`
	FromOrdinal uint64    `json:"from_ordinal"`
	ToOrdinal   uint64    `json:"to_ordinal"`
	Active      bool      `json:"active"`
	FromOffset  int64     `json:"from_offset"`
}

type assemblerState struct {
	Version     int        `json:"v"`
	Order       []string   `json:"order"`
	Tables      []tableDTO `json:"tables"`
	Actives     []string   `json:"actives"` // keys in order that are active
	Activations int        `json:"activations"`
}

// Snapshot serializes the active table versions and their intervals. Partial
// sections are intentionally not checkpointed: a checkpoint is taken at a
// boundary where no section is in flight, and a resumed parser re-reads the
// next section on its own.
func (a *Assembler) Snapshot() ([]byte, error) {
	st := assemblerState{Version: 1, Order: append([]string(nil), a.order...),
		Activations: a.activations}
	for _, k := range a.order {
		t := a.tables[k]
		if t == nil {
			continue
		}
		st.Tables = append(st.Tables, tableDTO{
			Kind: t.Kind, PID: t.PID, Version: t.Version, Program: t.Program,
			PCRPID: t.PCRPID, Programs: t.Programs, Streams: t.Streams,
			FromOrdinal: t.FromOrdinal, ToOrdinal: t.ToOrdinal,
			Active: t.Active, FromOffset: t.FromOffset,
		})
		if t.Active {
			st.Actives = append(st.Actives, k)
		}
	}
	return json.Marshal(st)
}

// Restore replaces the assembler state with a snapshot.
func (a *Assembler) Restore(b []byte) error {
	var st assemblerState
	if err := json.Unmarshal(b, &st); err != nil {
		return fmt.Errorf("psi: restore: %w", err)
	}
	if st.Version != 1 {
		return fmt.Errorf("psi: unsupported snapshot version %d", st.Version)
	}
	a.tables = make(map[string]*Table, len(st.Tables))
	a.order = append([]string(nil), st.Order...)
	a.activations = st.Activations
	for _, d := range st.Tables {
		t := &Table{
			Kind: d.Kind, PID: d.PID, Version: d.Version, Program: d.Program,
			PCRPID: d.PCRPID, Programs: d.Programs, Streams: d.Streams,
			FromOrdinal: d.FromOrdinal, ToOrdinal: d.ToOrdinal,
			Active: d.Active, FromOffset: d.FromOffset,
		}
		a.tables[tableKey(t.Kind, t.PID, t.Program)] = t
	}
	a.pending = make(map[int]*partial)
	return nil
}

// ActivePCRPID returns the PCR PID of the active PMT for a program, or -1.
func (a *Assembler) ActivePCRPID(program uint16) int {
	for _, t := range a.tables {
		if t.Kind == "PMT" && t.Active && t.Program == program {
			return t.PCRPID
		}
	}
	return -1
}

// ActiveVideoPID returns the PID of the first video elementary stream in the
// active PMT for a program, or -1.
func (a *Assembler) ActiveVideoPID(program uint16) int {
	for _, t := range a.tables {
		if t.Kind != "PMT" || !t.Active || t.Program != program {
			continue
		}
		for _, s := range t.Streams {
			if isVideoType(s.Type) {
				return s.PID
			}
		}
	}
	return -1
}

// isVideoType reports whether a PMT stream type carries video.
func isVideoType(t uint8) bool {
	switch t {
	case 0x01, 0x02, 0x10, 0x1B, 0x24, 0x33, 0x42, 0xD1, 0xEA:
		return true
	}
	return false
}

// ActiveAudioPID returns the PID of the first audio elementary stream in the
// active PMT for a program, or -1.
func (a *Assembler) ActiveAudioPID(program uint16) int {
	for _, t := range a.tables {
		if t.Kind != "PMT" || !t.Active || t.Program != program {
			continue
		}
		for _, s := range t.Streams {
			if isAudioType(s.Type) {
				return s.PID
			}
		}
	}
	return -1
}

// isAudioType reports whether a PMT stream type carries audio.
func isAudioType(t uint8) bool {
	switch t {
	case 0x03, 0x04, 0x0F, 0x11, 0x1C, 0x81, 0x87:
		return true
	}
	return false
}

// ActiveProgram returns the first program number in the active PAT, or 0.
func (a *Assembler) ActiveProgram() uint16 {
	for _, t := range a.tables {
		if t.Kind == "PAT" && t.Active && len(t.Programs) > 0 {
			return t.Programs[0].Number
		}
	}
	return 0
}
