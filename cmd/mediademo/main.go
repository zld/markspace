// Package main implements the mediademo acceptance CLI.
//
// Exit codes are part of the contract:
//
//	0 success; 1 bad arguments/usage; 2 malformed input data.
package main

import (
	"fmt"
	"os"

	"mediakernel/internal/fault"
)

const (
	exitOK      = 0
	exitUsage   = 1
	exitData    = 2
	goodName    = "good.mp4"
	truncatedNm = "truncated.mp4"
	traceName   = "reordered.rtp"
	resumeDirNm = "interrupted"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(exitUsage)
	}
	var err error
	switch os.Args[1] {
	case "generate":
		err = cmdGenerate(os.Args[2:])
	case "verify":
		err = cmdVerify(os.Args[2:])
	case "resume":
		err = cmdResume(os.Args[2:])
	case "-h", "--help", "help":
		usage()
		os.Exit(exitOK)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", os.Args[1])
		usage()
		os.Exit(exitUsage)
	}
	if err != nil {
		terminate(err)
	}
}

func terminate(err error) {
	root := fault.Root(err)
	if root == nil {
		return
	}
	switch root.Code {
	case fault.CodeBadArgument, fault.CodeUnknown:
		// CodeUnknown here is a plain OS error (missing/unreadable path),
		// which is a caller-side usage problem, not malformed input data.
		fmt.Fprintln(os.Stderr, err)
		os.Exit(exitUsage)
	case fault.CodeEmptyInput, fault.CodeTruncatedPacket, fault.CodeInvalidRTP,
		fault.CodeBadEnvelope, fault.CodeMissingSegment, fault.CodeCorruptBox,
		fault.CodeTruncatedContainer, fault.CodeDuplicateTrack,
		fault.CodeUnrepresentable, fault.CodeNoSuchTrack, fault.CodeEmptyRange,
		fault.CodeChecksumMismatch, fault.CodeJournalCorrupt:
		fmt.Fprintf(os.Stderr, "%s\n", err)
		if root.Offset >= 0 {
			fmt.Fprintf(os.Stderr, "first error offset: %d\n", root.Offset)
		}
		os.Exit(exitData)
	default:
		fmt.Fprintln(os.Stderr, err)
		os.Exit(exitData)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `mediademo - local segmented media processing kernel

usage:
  mediademo generate --dir DIR
  mediademo verify --input FILE [--trace FILE] [--range a/b:c/d]
  mediademo resume --dir DIR [--input FILE] [--interrupt-after N]
`)
}
