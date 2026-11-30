package mp4

import (
	"os"
	"path/filepath"
	"testing"

	"rtpregress/internal/fault"
)

// writeTinyMP4 builds a minimal ftyp+mdat file; mdatSize overstates the
// declared mdat size when corrupting.
func writeTinyMP4(t *testing.T, declaredMdat uint32, truncate int) string {
	t.Helper()
	data := []byte{
		0, 0, 0, 16, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 0, 0,
	}
	mdat := []byte{byte(declaredMdat >> 24), byte(declaredMdat >> 16),
		byte(declaredMdat >> 8), byte(declaredMdat), 'm', 'd', 'a', 't'}
	payload := make([]byte, int(declaredMdat)-8)
	mdat = append(mdat, payload...)
	data = append(data, mdat...)
	if truncate > 0 {
		data = data[:len(data)-truncate]
	}
	path := filepath.Join(t.TempDir(), "tiny.mp4")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWalkBoxesOK(t *testing.T) {
	path := writeTinyMP4(t, 24, 0)
	boxes, err := WalkBoxes(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(boxes) != 2 || boxes[0].Type != "ftyp" || boxes[1].Type != "mdat" {
		t.Fatalf("unexpected boxes: %+v", boxes)
	}
	if boxes[1].Offset != 16 || boxes[1].Size != 24 {
		t.Fatalf("bad mdat extent: %+v", boxes[1])
	}
}

func TestTruncatedBoxLocatedAtEOF(t *testing.T) {
	path := writeTinyMP4(t, 24, 7) // mdat declares 24, file cut by 7
	st, _ := os.Stat(path)
	_, err := WalkBoxes(path)
	fe, ok := err.(*fault.Error)
	if !ok {
		t.Fatalf("expected fault, got %v", err)
	}
	if fe.Code != fault.CodeBoxBound || fe.Offset != st.Size() {
		t.Fatalf("truncated box must locate at EOF %d, got code=%s offset=%d",
			st.Size(), fe.Code, fe.Offset)
	}
	if fe.ExitCode() != 2 {
		t.Fatalf("exit code = %d, want 2", fe.ExitCode())
	}
}

func TestTruncatedHeaderLocatedAtEOF(t *testing.T) {
	path := writeTinyMP4(t, 24, 20) // cut inside the mdat header
	st, _ := os.Stat(path)
	_, err := WalkBoxes(path)
	fe, ok := err.(*fault.Error)
	if !ok || fe.Offset != st.Size() {
		t.Fatalf("expected EOF-located fault, got %v", err)
	}
}
