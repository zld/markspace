// Command mediad is the terminal adapter for the local media-processing
// kernel. It generates synthetic RTP/RTCP cases, runs the full ingest ->
// reorder -> clock/boundary -> ledger -> recovery -> container pipeline and
// prints traceable metrics. Exit code is 0 on success and non-zero on any
// input or verification error.
//
// Usage:
//
//	mediad demo  -case clean
//	mediad demo  -case corrupt [-resume] [-workdir DIR]
//	mediad verify -case corrupt [-workdir DIR]
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"mediad/internal/app"
	"mediad/internal/synth"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch cmd {
	case "demo":
		err = runDemo(args)
	case "verify":
		err = runVerify(args)
	case "migrate":
		err = runMigrate(args)
	case "-h", "--help", "help":
		usage()
		os.Exit(0)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", cmd)
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		os.Exit(1)
	}
}

func runDemo(args []string) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	caseName := fs.String("case", synth.CaseCorrupt, "synthetic case: clean|corrupt")
	resume := fs.Bool("resume", false, "resume from an existing checkpoint")
	workDir := fs.String("workdir", "", "working directory (default ./.mediad/<case>)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := validateCase(*caseName); err != nil {
		return err
	}
	dir := *workDir
	if dir == "" {
		dir = filepath.Join(".mediad", *caseName)
	}

	m, err := app.Run(*caseName, dir, *resume)
	if err != nil {
		return err
	}
	if err := app.PersistChecksum(dir, m.FullChecksum); err != nil {
		return err
	}
	printDemo(m, *resume)
	return nil
}

func runVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	caseName := fs.String("case", synth.CaseCorrupt, "synthetic case: clean|corrupt")
	workDir := fs.String("workdir", "", "working directory (default ./.mediad/<case>)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := validateCase(*caseName); err != nil {
		return err
	}
	dir := *workDir
	if dir == "" {
		dir = filepath.Join(".mediad", *caseName)
	}

	got, err := app.Verify(*caseName, dir)
	if err != nil {
		return err
	}
	fmt.Printf("verify case=%s\n", *caseName)
	fmt.Printf("recomputed SHA-256: %s\n", got.FullChecksum)
	fmt.Printf("status: OK (independent checksum matches recovery output)\n")
	return nil
}

func runMigrate(args []string) error {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	workDir := fs.String("workdir", "", "migration store directory (default ./.mediad/migrate)")
	fail := fs.Bool("fail", false, "seed a v1 manifest that fails an adapt stage")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir := *workDir
	if dir == "" {
		dir = filepath.Join(".mediad", "migrate")
	}
	return app.DemoMigration(dir, *fail)
}

func validateCase(c string) error {
	if c != synth.CaseClean && c != synth.CaseCorrupt {
		return fmt.Errorf("unknown case %q: must be %q or %q", c, synth.CaseClean, synth.CaseCorrupt)
	}
	return nil
}

func printDemo(m *app.Metrics, resume bool) {
	mode := "full"
	if resume {
		mode = "resume"
	}
	fmt.Printf("demo case=%s mode=%s\n", m.Case, mode)
	fmt.Printf("anomaly count: %d\n", m.AnomalyCount)
	if m.FirstRawOffset < 0 {
		fmt.Printf("first raw offset: none (clean stream)\n")
	} else {
		fmt.Printf("first raw offset: %d bytes\n", m.FirstRawOffset)
	}
	fmt.Printf("localization error: %d bytes\n", m.LocalizationErr)
	fmt.Printf("recovery time: %d ms\n", m.RecoverMillis)
	if len(m.RecoveredRanges) == 0 {
		fmt.Printf("recovered ranges: none\n")
	} else {
		fmt.Printf("recovered ranges:\n")
		for _, r := range m.RecoveredRanges {
			fmt.Printf("  [%d, %d)\n", r[0], r[1])
		}
	}
	fmt.Printf("loss fragments left unrecovered: %d\n", m.LossUnrecovered)
	fmt.Printf("manifest content hash: %s\n", m.ManifestHash)
	fmt.Printf("full result SHA-256: %s\n", m.FullChecksum)
	fmt.Printf("fragment checksums: %d\n", len(m.FragmentChecksum))
	fmt.Printf("output directory: %s\n", m.OutputDir)
}

func usage() {
	fmt.Fprint(os.Stderr, `mediad - local RTP/RTCP processing kernel

Usage:
  mediad demo     -case clean|corrupt [-resume] [-workdir DIR]
  mediad verify   -case clean|corrupt [-workdir DIR]
  mediad migrate  [-fail] [-workdir DIR]

Exit codes: 0 success, non-zero input or verification error.
`)
}
