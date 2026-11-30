package manifest

import (
	"bufio"
	"fmt"
	"strings"

	"continuity/internal/fault"
)

// ParseHLS parses an HLS media playlist. Only media playlists (EXTM3U with
// segment URI lines) are accepted; master playlist references are reported
// as manifest errors because they carry no segments directly.
func ParseHLS(root, name string) (*Playlist, error) {
	manifestPath, r, err := Open(root, name)
	if err != nil {
		return nil, err
	}
	p := &Playlist{Kind: "hls", Root: root, Manifest: manifestPath}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	header := false
	line := 0
	for sc.Scan() {
		line++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" || strings.HasPrefix(raw, "#EXT") {
			if line == 1 && raw == "#EXTM3U" {
				header = true
			}
			continue
		}
		if strings.HasPrefix(raw, "#") {
			continue // unknown comment
		}
		if !header {
			return nil, fault.New(fault.KindManifest, manifestPath, -1, "hls",
				fmt.Errorf("line %d: playlist must start with #EXTM3U", line))
		}
		if err := appendRef(p, raw, line, len(p.Segments)); err != nil {
			return nil, err
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fault.New(fault.KindManifest, manifestPath, -1, "hls", err)
	}
	if !header {
		return nil, fault.New(fault.KindManifest, manifestPath, -1, "hls",
			fmt.Errorf("missing #EXTM3U header"))
	}
	if len(p.Segments) == 0 {
		return nil, fault.New(fault.KindManifest, manifestPath, -1, "hls",
			fmt.Errorf("media playlist contains no segments"))
	}
	return p, nil
}
