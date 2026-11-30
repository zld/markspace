package engine

import (
	"encoding/json"
	"fmt"

	"tsregress/internal/fault"
)

// snapshot is the complete state of a rendition pipeline at an input
// boundary. It is what a checkpoint block stores, so a resumed run can
// continue exactly where a full run would have been.
type snapshot struct {
	Version int `json:"v"`
	// Ordinal is the first input packet NOT yet processed.
	Ordinal uint64 `json:"ordinal"`
	// Events is the anomaly delta produced since the previous checkpoint,
	// not the whole list, so a block never grows with stream length.
	Events  []eventDTO `json:"events"`
	RTP     []byte     `json:"rtp"`
	Scanner []byte     `json:"scanner"`
	CC      []byte     `json:"cc"`
	PCR     []byte     `json:"pcr"`
	PSI     []byte     `json:"psi"`
	Parsed  uint64     `json:"parsed"`

	decodedEvents []fault.Event
}

func (d *detector) snapshot(ordinal uint64) (*snapshot, error) {
	rtpB, err := d.reord.Snapshot()
	if err != nil {
		return nil, err
	}
	scB, err := d.scan.Snapshot()
	if err != nil {
		return nil, err
	}
	ccB, err := d.cc.Snapshot()
	if err != nil {
		return nil, err
	}
	pcrB, err := d.pcr.Snapshot()
	if err != nil {
		return nil, err
	}
	psiB, err := d.psi.Snapshot()
	if err != nil {
		return nil, err
	}
	return &snapshot{
		Version: 1, Ordinal: ordinal,
		Events: encodeEvents(d.events[d.eventMark:]),
		RTP:    rtpB, Scanner: scB, CC: ccB, PCR: pcrB, PSI: psiB,
		Parsed: d.parsed,
	}, nil
}

func (s *snapshot) decode() error {
	if s.Version != 1 {
		return fmt.Errorf("engine: snapshot version %d", s.Version)
	}
	evs, err := decodeEvents(s.Events)
	if err != nil {
		return err
	}
	s.decodedEvents = evs
	return nil
}

// eventDTO is a JSON-stable form of fault.Event. It exists so the snapshot
// bytes are reproducible and do not depend on map iteration order.
type eventDTO struct {
	Code         string            `json:"code"`
	Source       string            `json:"source"`
	Severity     int               `json:"severity"`
	Recovery     int               `json:"recovery"`
	Track        string            `json:"track,omitempty"`
	PID          int               `json:"pid"`
	PIDKnown     bool              `json:"pid_known"`
	PacketOffset int64             `json:"packet_offset"`
	Ordinal      uint64            `json:"ordinal"`
	Start        uint64            `json:"start"`
	End          uint64            `json:"end"`
	TimeNS       int64             `json:"time_ns"`
	TimeKnown    bool              `json:"time_known"`
	Detail       string            `json:"detail"`
	Extra        map[string]string `json:"extra,omitempty"`
}

func encodeEvents(evs []fault.Event) []eventDTO {
	out := make([]eventDTO, len(evs))
	for i, e := range evs {
		out[i] = eventDTO{
			Code: string(e.Code), Source: string(e.Source), Severity: int(e.Severity),
			Recovery: int(e.Recovery), Track: string(e.Track), PID: e.PID,
			PIDKnown: e.PIDKnown, PacketOffset: e.PacketOffset, Ordinal: e.Ordinal,
			Start: e.Span.Start, End: e.Span.End, TimeNS: e.TimeNS,
			TimeKnown: e.TimeKnown, Detail: e.Detail, Extra: e.Extra,
		}
	}
	return out
}

func decodeEvents(dtos []eventDTO) ([]fault.Event, error) {
	out := make([]fault.Event, len(dtos))
	for i, d := range dtos {
		out[i] = fault.Event{
			Code: fault.Code(d.Code), Source: fault.Source(d.Source),
			Severity: fault.Severity(d.Severity), Recovery: fault.Recovery(d.Recovery),
			Track: fault.Track(d.Track), PID: d.PID, PIDKnown: d.PIDKnown,
			PacketOffset: d.PacketOffset, Ordinal: d.Ordinal,
			Span: fault.Interval{Start: d.Start, End: d.End}, TimeNS: d.TimeNS,
			TimeKnown: d.TimeKnown, Detail: d.Detail, Extra: d.Extra,
		}
	}
	return out, nil
}

// MarshalJSON keeps the snapshot encoding stable.
func (s *snapshot) MarshalJSON() ([]byte, error) {
	type alias snapshot
	return json.Marshal((*alias)(s))
}
