package container

import "github.com/abema/go-mp4"

// go-mp4 registers avc1/hvc1/hev1 as visual sample entries but not av01, so
// the AV1 entry cannot be decoded out of the box. Registering it here keeps
// the kernel on the pinned library without vendoring it.
func init() {
	mp4.AddAnyTypeBoxDef(&mp4.VisualSampleEntry{}, mp4.BoxTypeAv01())
}
