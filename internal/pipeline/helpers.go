package pipeline

import (
	"io"
	"os"

	"mediarc/internal/demux"
	"mediarc/internal/media"
	"mediarc/internal/remux"
	"mediarc/internal/timeline"
)

// errEOF is the sentinel compared in RTP read loops.
var errEOF = io.EOF

// remuxWrite is a thin wrapper so verify-run stays decoupled from remux types.
func remuxWrite(path string, c *demux.Container, m *timeline.Mapping) (*remux.Result, error) {
	return remux.Write(path, c, m)
}

// readOutput reads a file the pipeline itself just wrote; a failure is a
// verify-stage I/O error rather than a panic.
func readOutput(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, media.NewError(media.StageVerify, media.CodeCorruptHeader,
			"cannot read remuxed output: "+err.Error())
	}
	return b, nil
}
