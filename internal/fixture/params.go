package fixture

// Media parameters of the generated corpus.
const (
	frameRate = 25
	audioRate = 48000
)

// ExpectedVideoDurationMS is the total source duration every rendition and
// every published fragment is expected to cover.
const ExpectedVideoDurationMS = renderSegments * (3200 / renderSegments)
