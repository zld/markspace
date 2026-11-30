package ingest

import (
	mp4 "github.com/abema/go-mp4"
)

// Project-defined MP4 boxes carried inside sample entries:
//   crop: explicit crop rectangle (wins over the default full frame)
//   layt: audio channel layout tag
//   colx: secondary color description (used to model conflicting sources)

// CropBox holds a crop inset in pixels.
type CropBox struct {
	mp4.FullBox `mp4:"0,extend"`
	Top         uint32 `mp4:"1,size=32"`
	Left        uint32 `mp4:"2,size=32"`
	Bottom      uint32 `mp4:"3,size=32"`
	Right       uint32 `mp4:"4,size=32"`
}

// GetType returns the box type.
func (*CropBox) GetType() mp4.BoxType { return mp4.StrToBoxType("crop") }

// LaytBox holds a NUL-padded channel layout tag.
type LaytBox struct {
	mp4.FullBox `mp4:"0,extend"`
	Layout      [16]byte `mp4:"1,size=8"`
}

// GetType returns the box type.
func (*LaytBox) GetType() mp4.BoxType { return mp4.StrToBoxType("layt") }

// ColxBox holds a secondary NUL-padded color description.
type ColxBox struct {
	mp4.FullBox `mp4:"0,extend"`
	Color       [16]byte `mp4:"1,size=8"`
}

// GetType returns the box type.
func (*ColxBox) GetType() mp4.BoxType { return mp4.StrToBoxType("colx") }

func init() {
	mp4.AddBoxDef(&CropBox{})
	mp4.AddBoxDef(&LaytBox{})
	mp4.AddBoxDef(&ColxBox{})
}

// fixedString packs s into a NUL-padded fixed-size field.
func fixedString(s string) [16]byte {
	var b [16]byte
	copy(b[:], s)
	return b
}
