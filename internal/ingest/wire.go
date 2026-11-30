package ingest

import (
	"encoding/base64"
	"fmt"
	"hash/crc32"
	"io"
	"strings"

	merrors "rtrepair/internal/errors"
	"rtrepair/internal/model"
)

// crcTable is the deterministic CRC used on every log line.
var crcTable = crc32.MakeTable(crc32.Castagnoli)

// checksum computes the 8-hex-digit CRC appended to every record.
func checksum(body string) string {
	return fmt.Sprintf("%08x", crc32.Checksum([]byte(body), crcTable))
}

// verifyChecksum validates "body|crc" where the CRC covers body.
func verifyChecksum(line string) error {
	idx := strings.LastIndex(line, "|")
	if idx < 0 {
		return fmt.Errorf("no checksum field")
	}
	body, got := line[:idx], line[idx+1:]
	if want := checksum(body); want != got {
		return fmt.Errorf("crc mismatch: got %s want %s", got, want)
	}
	return nil
}

// EncodePacket renders one packet record in the wire format.
func EncodePacket(source string, clockRate uint32, codec model.Codec, rawRTP []byte) string {
	body := strings.Join([]string{
		string(model.KindRTP), source,
		fmt.Sprintf("%d", clockRate), string(codec),
		base64.StdEncoding.EncodeToString(rawRTP),
	}, "|")
	return body + "|" + checksum(body)
}

// EncodeBoundary renders a source-switch or clock-rewind boundary record.
func EncodeBoundary(kind model.EventKind, source string) string {
	body := string(kind) + "|" + source
	return body + "|" + checksum(body)
}

// ReadAll drains a Reader, collecting packet/boundary events and malformed
// record errors. Reading continues past corrupt lines; the returned errors
// are all *merrors.Error with original offsets. io.EOF is not returned.
func ReadAll(r *Reader) ([]*model.Event, []error) {
	var events []*model.Event
	var problems []error
	for {
		ev, err := r.Next()
		if err == io.EOF {
			return events, problems
		}
		if err != nil {
			problems = append(problems, err)
			if me, ok := err.(*merrors.Error); ok && me.Reason == merrors.ReasonIO {
				return events, problems
			}
			continue
		}
		events = append(events, ev)
	}
}
