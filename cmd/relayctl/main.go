// Command relayctl is the acceptance entry point for the regional live
// distribution relay. It is a pure terminal tool: every behavior is driven
// by flags and printed to stdout/stderr, with no external services.
package main

import (
	"fmt"
	"os"

	"relayctl/internal/fault"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}
	switch os.Args[1] {
	case "demo":
		if err := runDemo(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "relayctl: %v\n", err)
			os.Exit(fault.ExitCode(err))
		}
	case "version":
		fmt.Println("relayctl 1.0.0 (go 1.23)")
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "relayctl: unknown subcommand %q\n", os.Args[1])
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage: relayctl <command> [flags]

commands:
  demo --root <dir> --seed <n>   generate samples and run the full relay
  version                        print the build version

demo flags:
  --root <dir>   working directory for generated samples and state (required)
  --seed <n>     deterministic numeric seed (default 17)
`)
}
