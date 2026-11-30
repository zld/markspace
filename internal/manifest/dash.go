package manifest

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"continuity/internal/fault"
)

// ParseDASH parses the SegmentTemplate/SegmentTimeline subset of a DASH
// MPD. Segment numbering follows the template's startNumber and each
// SegmentTimeline <S> element's ordinal is used as the manifest position.
func ParseDASH(root, name string) (*Playlist, error) {
	manifestPath, r, err := Open(root, name)
	if err != nil {
		return nil, err
	}
	dec := xml.NewDecoder(r)
	p := &Playlist{Kind: "dash", Root: root, Manifest: manifestPath}

	var (
		mediaTmpl   string
		startNumber = uint64(1)
		timescale   = uint32(1)
		inTemplate  bool
		inTimeline  bool
		ordinal     int
		segNum      uint64
	)
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fault.New(fault.KindManifest, manifestPath, -1, "dash", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			if ee, ok := tok.(xml.EndElement); ok {
				switch localName(ee.Name.Local) {
				case "SegmentTemplate":
					inTemplate = false
				case "SegmentTimeline":
					inTimeline = false
				}
			}
			continue
		}
		switch localName(se.Name.Local) {
		case "SegmentTemplate":
			inTemplate = true
			mediaTmpl = attr(se, "media")
			if v := attr(se, "startNumber"); v != "" {
				if n, err := strconv.ParseUint(v, 10, 64); err == nil {
					startNumber = n
				}
			}
			if v := attr(se, "timescale"); v != "" {
				if n, err := strconv.ParseUint(v, 10, 32); err == nil {
					timescale = uint32(n)
				}
			}
		case "SegmentTimeline":
			inTimeline = true
		case "S":
			if !inTemplate || !inTimeline {
				continue
			}
			ordinal++
			repeat := uint64(1)
			if v := attr(se, "r"); v != "" {
				if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
					repeat = uint64(n) + 1
				}
			}
			for k := uint64(0); k < repeat; k++ {
				uri := expandTemplate(mediaTmpl, startNumber+segNum)
				if uri == "" {
					return nil, fault.New(fault.KindManifest, manifestPath, -1, "dash",
						fmt.Errorf("S element %d: SegmentTemplate media missing", ordinal))
				}
				if err := appendRef(p, uri, ordinal, len(p.Segments)); err != nil {
					return nil, err
				}
				p.Segments[len(p.Segments)-1].Timescale = timescale
				segNum++
			}
		}
	}
	if len(p.Segments) == 0 {
		return nil, fault.New(fault.KindManifest, manifestPath, -1, "dash",
			fmt.Errorf("MPD SegmentTimeline contains no segments"))
	}
	return p, nil
}

func localName(s string) string {
	if i := strings.IndexByte(s, ':'); i >= 0 {
		return s[i+1:]
	}
	return s
}

func attr(se xml.StartElement, name string) string {
	for _, a := range se.Attr {
		if localName(a.Name.Local) == name {
			return a.Value
		}
	}
	return ""
}

// expandTemplate substitutes the DASH $Number$ token. Other supported
// tokens ($RepresentationID$, $Bandwidth$) are replaced with stable
// placeholders; an unsubstituted $-token makes the URI invalid.
func expandTemplate(tmpl string, number uint64) string {
	if tmpl == "" {
		return ""
	}
	out := tmpl
	for {
		i := strings.IndexByte(out, '$')
		if i < 0 {
			break
		}
		j := strings.IndexByte(out[i+1:], '$')
		if j < 0 {
			return ""
		}
		token := out[i+1 : i+1+j]
		var repl string
		switch {
		case token == "Number":
			repl = strconv.FormatUint(number, 10)
		case strings.HasPrefix(token, "Number%"):
			if width, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(token, "Number%0"), "d")); err == nil {
				repl = fmt.Sprintf("%0*d", width, number)
			} else {
				repl = strconv.FormatUint(number, 10)
			}
		case token == "RepresentationID":
			repl = "r0"
		case token == "Bandwidth":
			repl = "0"
		default:
			return ""
		}
		out = out[:i] + repl + out[i+1+j+1:]
	}
	return filepath.ToSlash(out)
}
