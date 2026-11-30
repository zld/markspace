module mediatrace

go 1.23

require (
	github.com/abema/go-mp4 v1.4.0
	github.com/pion/rtp v1.10.6
)

require (
	github.com/google/uuid v1.1.2 // indirect
	github.com/pion/randutil v0.1.0 // indirect
	github.com/stretchr/testify v1.12.1 // indirect
)

// pion/rtp v1.10.6 declares go 1.24 in its module but uses no 1.24 language
// features. The pinned source is vendored verbatim under third_party with only
// the go directive relaxed so the project builds on the required Go 1.23.
replace github.com/pion/rtp => ./third_party/rtp
