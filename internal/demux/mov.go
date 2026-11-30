package demux

// mov.go documents the MOV/MP4 relationship. Both formats share the ISO-BMFF
// box hierarchy and sample tables; QuickTime additionally permits brandless
// files and the "qt  " compatible brand, both of which parseContainer handles.
//
// ParseMOV is declared in mp4.go alongside ParseMP4; keeping them as separate
// entry points preserves an explicit, greppable format boundary even though the
// underlying sample-table parser is shared and therefore identical.
