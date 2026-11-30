package archive

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"github.com/abema/go-mp4"
)

// ReceiptUserType is the well-known ISO BMFF extended-type (uuid)
// identifier of a MediaVault archive receipt. Its 16 bytes spell
// "mediavaultreceip".
var ReceiptUserType = [16]byte{
	'm', 'e', 'd', 'i', 'a', 'v', 'a', 'u',
	'l', 't', 'r', 'e', 'c', 'e', 'i', 'p',
}

// Receipt is the verifiable summary embedded in the BMFF receipt file.
type Receipt struct {
	Version         int    `json:"version"`
	SampleID        string `json:"sample_id"`
	ManifestSHA256  string `json:"manifest_sha256"`
	TotalBlocks     int    `json:"total_blocks"`
	CommittedBlocks int    `json:"committed_blocks"`
	CorruptBlocks   int    `json:"corrupt_blocks"`
}

// ReceiptPath is the fixed location of the BMFF receipt.
func ReceiptPath(workDir string) string {
	return filepath.Join(workDir, ReceiptName)
}

// WriteReceipt builds an ISO BMFF file containing an ftyp box and a
// uuid extended-type box whose payload is the receipt JSON. The file
// is staged and atomically renamed like every other archive artifact.
func WriteReceipt(workDir string, m *Manifest) error {
	committed, corrupt := 0, 0
	for _, b := range m.Blocks {
		switch b.Status {
		case StatusCommitted:
			committed++
		case StatusCorrupt:
			corrupt++
		}
	}
	rc := Receipt{
		Version:         CurrentManifestVersion,
		SampleID:        m.SampleID,
		ManifestSHA256:  m.ManifestSHA256,
		TotalBlocks:     len(m.Blocks),
		CommittedBlocks: committed,
		CorruptBlocks:   corrupt,
	}
	payload, err := json.Marshal(rc)
	if err != nil {
		return &BlockError{Code: ErrManifest, Message: err.Error()}
	}

	// ftyp via go-mp4's BMFF writer; StartBox/EndBox emit and patch
	// the box header around the marshalled payload.
	seeker := &byteWriteSeeker{}
	mw := mp4.NewWriter(seeker)
	if _, err := mw.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("ftyp")}); err != nil {
		return &BlockError{Code: ErrManifest, Message: "ftyp start failed: " + err.Error()}
	}
	ftyp := &mp4.Ftyp{
		MajorBrand:   [4]byte{'m', 'v', 'l', 't'},
		MinorVersion: 1,
		CompatibleBrands: []mp4.CompatibleBrandElem{
			{CompatibleBrand: [4]byte{'m', 'v', 'l', 't'}},
			{CompatibleBrand: [4]byte{'i', 's', 'o', 'm'}},
		},
	}
	if _, err := mp4.Marshal(mw, ftyp, mp4.Context{}); err != nil {
		return &BlockError{Code: ErrManifest, Message: "ftyp marshal failed: " + err.Error()}
	}
	if _, err := mw.EndBox(); err != nil {
		return &BlockError{Code: ErrManifest, Message: "ftyp end failed: " + err.Error()}
	}
	// uuid extended-type box: size(4) + "uuid" + user_type(16) + payload.
	boxSize := uint32(8 + len(ReceiptUserType) + len(payload))
	hdr := make([]byte, 8)
	binary.BigEndian.PutUint32(hdr[0:4], boxSize)
	copy(hdr[4:8], "uuid")
	if _, err := seeker.Write(hdr); err != nil {
		return err
	}
	if _, err := seeker.Write(ReceiptUserType[:]); err != nil {
		return err
	}
	if _, err := seeker.Write(payload); err != nil {
		return err
	}
	return atomicWrite(ReceiptPath(workDir), seeker.bytes())
}

// ReadReceipt parses the BMFF receipt and returns its contents plus
// the absolute file offset of the uuid box for failure reporting.
// Top-level box headers are walked manually because go-mp4 v1.7.3 has
// no registered def for the uuid extended-type box.
func ReadReceipt(workDir string) (*Receipt, int64, error) {
	f, err := os.Open(ReceiptPath(workDir))
	if os.IsNotExist(err) {
		return nil, 0, &BlockError{Code: ErrReceiptMissing, Offset: 0, Message: "archive receipt absent"}
	}
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	fileSize := info.Size()
	var pos int64
	for pos+8 <= fileSize {
		hdr := make([]byte, 8)
		if _, err := io.ReadFull(f, hdr); err != nil {
			return nil, pos, &BlockError{Code: ErrReceiptMissing, Offset: pos, Message: "truncated box header"}
		}
		size := int64(binary.BigEndian.Uint32(hdr[0:4]))
		boxType := string(hdr[4:8])
		boxStart := pos
		if size == 1 {
			large := make([]byte, 8)
			if _, err := io.ReadFull(f, large); err != nil {
				return nil, pos, &BlockError{Code: ErrReceiptMissing, Offset: pos, Message: "truncated largesize"}
			}
			size = int64(binary.BigEndian.Uint64(large))
		} else if size == 0 {
			size = fileSize - pos
		}
		if size < 8 || boxStart+size > fileSize {
			return nil, boxStart, &BlockError{Code: ErrReceiptMissing, Offset: boxStart, Message: "declared box size exceeds receipt file"}
		}
		if boxType != "uuid" {
			pos = boxStart + size
			if _, err := f.Seek(pos, io.SeekStart); err != nil {
				return nil, pos, err
			}
			continue
		}
		// uuid box: 8-byte header followed by a 16-byte user type.
		userType := make([]byte, 16)
		if _, err := io.ReadFull(f, userType); err != nil {
			return nil, boxStart, &BlockError{Code: ErrReceiptMissing, Offset: boxStart, Message: "truncated uuid user type"}
		}
		if !bytes.Equal(userType, ReceiptUserType[:]) {
			return nil, boxStart, &BlockError{Code: ErrReceiptDigest, Offset: boxStart, Message: "unknown receipt user type"}
		}
		payloadLen := size - 8 - 16
		payload := make([]byte, payloadLen)
		if _, err := io.ReadFull(f, payload); err != nil {
			return nil, boxStart, &BlockError{Code: ErrReceiptDigest, Offset: boxStart, Message: "truncated receipt payload"}
		}
		rc := &Receipt{}
		if err := json.Unmarshal(payload, rc); err != nil {
			return nil, boxStart, &BlockError{Code: ErrReceiptDigest, Offset: boxStart, Message: "receipt payload invalid: " + err.Error()}
		}
		return rc, boxStart, nil
	}
	return nil, 0, &BlockError{Code: ErrReceiptMissing, Message: "no uuid box in receipt"}
}

// VerifyReceipt refuses to mark an archive complete unless the receipt
// exists and its embedded manifest digest matches the manifest's
// current self-hash. The returned offset locates the failing box.
func VerifyReceipt(workDir string, m *Manifest) error {
	rc, off, err := ReadReceipt(workDir)
	if err != nil {
		return err
	}
	want, err := manifestCanonicalHash(m)
	if err != nil {
		return err
	}
	if rc.ManifestSHA256 != want {
		return &BlockError{
			Code:    ErrReceiptDigest,
			Offset:  off,
			Message: "receipt manifest digest does not match manifest self-hash",
		}
	}
	return nil
}

func manifestCanonicalHash(m *Manifest) (string, error) {
	clone := *m
	clone.ManifestSHA256 = ""
	raw, err := json.Marshal(&clone)
	if err != nil {
		return "", &BlockError{Code: ErrManifest, Message: err.Error()}
	}
	return sha256Hex(raw), nil
}

// byteWriteSeeker is an in-memory io.WriteSeeker. Unlike a
// bytes.Buffer, writes at a seeked position overwrite earlier bytes,
// which is what an ISO BMFF marshaller needs when it back-fills the
// box size after the payload is written.
type byteWriteSeeker struct {
	data []byte
	pos  int64
}

func (w *byteWriteSeeker) Write(p []byte) (int, error) {
	end := w.pos + int64(len(p))
	if end > int64(len(w.data)) {
		grown := make([]byte, end)
		copy(grown, w.data)
		w.data = grown
	}
	copy(w.data[w.pos:end], p)
	w.pos = end
	return len(p), nil
}

func (w *byteWriteSeeker) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		w.pos = offset
	case io.SeekCurrent:
		w.pos += offset
	case io.SeekEnd:
		w.pos = int64(len(w.data)) + offset
	}
	return w.pos, nil
}

// bytes returns the marshalled content, discarding any unwritten tail.
func (w *byteWriteSeeker) bytes() []byte { return w.data }
