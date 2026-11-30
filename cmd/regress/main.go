// Command regress is the terminal adapter for the publish regression kernel.
//
//	regress demo --case good|damaged|resume --out DIR [--interrupt-after N]
//	regress resume --index FILE
//
// Exit codes: 0 success, 1 business difference (a regression), 2 parameter or
// malformed-input error.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"regress/internal"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errOut, usage())
		return 2
	}
	var err error
	switch args[0] {
	case "demo":
		err = runDemo(args[1:], out, errOut)
	case "resume":
		err = runResume(args[1:], out, errOut)
	case "-h", "--help", "help":
		fmt.Fprintln(out, usage())
		return 0
	default:
		fmt.Fprintf(errOut, "%s: unknown command %q\n\n", core.CodeParamInvalid, args[0])
		fmt.Fprintln(errOut, usage())
		return 2
	}
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return core.ExitCode(err)
	}
	return 0
}

func usage() string {
	return `regress - local multi-bitrate publish regression

usage:
  regress demo --case good     --out DIR
  regress demo --case damaged  --out DIR
  regress demo --case resume   --out DIR [--interrupt-after N]
  regress resume --index FILE

exit codes: 0 ok, 1 business difference, 2 parameter or malformed input`
}

// parseFlags parses flags and rejects positionals, so a typo cannot be
// silently ignored.
func parseFlags(fs *flag.FlagSet, args []string) error {
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		return core.Wrap(core.CodeParamInvalid, core.PhaseCLI, err, "parse flags")
	}
	if fs.NArg() != 0 {
		return core.NewError(core.CodeParamInvalid, core.PhaseCLI,
			"unexpected positional argument %q", fs.Arg(0))
	}
	return nil
}
