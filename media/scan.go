package media

import (
	"fmt"

	"mediad/index"
)

// Scanner implements index.Scanner over local MP4/fMP4 files.
type Scanner struct{}

// Scan parses the file far enough to record fingerprint regions and the
// parse-index digest. Parse errors are returned so a corrupt input is never
// fingerprinted as if it were healthy.
func (Scanner) Scan(path string) (index.Regions, index.Digest, error) {
	p, issues, err := ParseFile(path)
	if err != nil {
		return index.Regions{}, "", err
	}
	if err := issues.Err(); err != nil {
		return index.Regions{}, "", err
	}
	reg := index.Regions{
		Container: toIndexSpans(p.Regions.Container),
		Metadata:  toIndexSpans(p.Regions.Metadata),
	}
	return reg, index.Digest(p.ParseDigest), nil
}

func toIndexSpans(in []Span) []index.Span {
	out := make([]index.Span, len(in))
	for i, s := range in {
		out[i] = index.Span{Off: s.Off, Len: s.Len}
	}
	return out
}

// ReadFragment returns the bytes of one fragment (moof through the end of its
// mdat), so a manifest can be verified against the bytes it names.
func ReadFragment(path string, moofOff, moofSize, mdatOff, mdatSize int64) ([]byte, error) {
	data, err := readWhole(path)
	if err != nil {
		return nil, err
	}
	start := moofOff
	end := mdatOff + mdatSize
	if start < 0 || end > int64(len(data)) || start > end {
		return nil, fmt.Errorf("media: fragment range [%d,%d) outside %s", start, end, path)
	}
	return data[start:end], nil
}
