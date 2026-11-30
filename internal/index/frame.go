package index

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"

	merrors "rtrepair/internal/errors"
)

// On-disk chunk frame layout (little-endian):
//
//	"CHNK"            4 bytes
//	chunk index       uint32
//	entry count       uint32
//	payload length    uint64
//	CRC32C(payload)   uint32
//	SHA256(payload)   32 bytes
//	payload           payload length bytes
const frameHeaderSize = 4 + 4 + 4 + 8 + 4 + 32

func encodeChunkFrame(idx, count uint32, payload []byte, crc uint32, sha string) []byte {
	var b bytes.Buffer
	b.Write(chunkMagic)
	putU32(&b, idx)
	putU32(&b, count)
	putU64(&b, uint64(len(payload)))
	putU32(&b, crc)
	b.Write(mustHex(sha))
	b.Write(payload)
	return b.Bytes()
}

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic("index: invalid stored sha: " + err.Error())
	}
	return b
}

// decodeAndHashFrame validates the frame marker/index and recomputes hashes
// over its payload, returning them for comparison with the checkpoint.
func decodeAndHashFrame(raw []byte, wantIndex uint32) (uint32, string, error) {
	if len(raw) < frameHeaderSize || !bytes.Equal(raw[:4], chunkMagic) {
		return 0, "", merrors.New(merrors.StageIndex, merrors.ReasonBadChecksum, "", -1, "bad chunk frame marker")
	}
	at := 4
	idx := binary.LittleEndian.Uint32(raw[at:])
	at += 4
	if idx != wantIndex {
		return 0, "", merrors.New(merrors.StageIndex, merrors.ReasonBadChecksum, "", -1, "chunk index mismatch")
	}
	at += 4 // entry count, validated by the caller's checkpoint
	payloadLen := binary.LittleEndian.Uint64(raw[at:])
	at += 8
	crc := binary.LittleEndian.Uint32(raw[at:])
	at += 4
	sha := raw[at : at+32]
	at += 32
	if uint64(len(raw)-at) != payloadLen {
		return 0, "", merrors.New(merrors.StageIndex, merrors.ReasonBadChecksum, "", -1, "chunk payload length mismatch")
	}
	payload := raw[at:]
	gotCRC, gotSHA := hashPayload(payload)
	if gotCRC != crc {
		return gotCRC, gotSHA, merrors.New(merrors.StageIndex, merrors.ReasonBadChecksum, "", -1, "chunk crc mismatch")
	}
	if hex.EncodeToString(sha) != gotSHA {
		return gotCRC, gotSHA, merrors.New(merrors.StageIndex, merrors.ReasonBadChecksum, "", -1, "chunk sha mismatch")
	}
	return gotCRC, gotSHA, nil
}

// decodeChunkPayload verifies one frame against checkpoint metadata and
// returns the raw entry payload.
func decodeChunkPayload(raw []byte, idx, wantCRC uint32, wantSHA string) ([]byte, error) {
	crc, sha, err := decodeAndHashFrame(raw, idx)
	if err != nil {
		return nil, err
	}
	if crc != wantCRC || sha != wantSHA {
		return nil, merrors.New(merrors.StageIndex, merrors.ReasonBadChecksum, "", -1, "checkpoint hash mismatch")
	}
	return raw[frameHeaderSize:], nil
}
