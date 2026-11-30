package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"relayctl/internal/fault"
	"relayctl/internal/pipeline"
	"relayctl/internal/plan"
	"relayctl/internal/samplemedia"
	"relayctl/internal/scan"
)

// runDemo generates the four required sample scenarios and prints one
// machine-readable result block per scenario.
func runDemo(args []string) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	root := fs.String("root", "", "working directory")
	seed := fs.Uint64("seed", 17, "deterministic seed")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *root == "" {
		return fault.New(fault.CodeIO, "--root is required")
	}
	if err := os.MkdirAll(*root, 0o755); err != nil {
		return fault.As(err)
	}
	d := &demo{root: *root, seed: *seed}
	d.buildSamples()
	// Pre-create every scenario directory: corrupt inputs fail before the
	// pipeline gets a chance to write state, but the directory still exists.
	for _, name := range []string{"normal", "truncated", "badlen", "resume"} {
		if err := os.MkdirAll(filepath.Join(*root, name), 0o755); err != nil {
			return fault.As(err)
		}
	}

	var failures []string
	// Scenario order matches the acceptance contract.
	failures = append(failures, d.normalScenario())
	failures = append(failures, d.unchangedRerunScenario())
	failures = append(failures, d.truncatedScenario())
	failures = append(failures, d.badLengthScenario())
	failures = append(failures, d.resumeScenario())

	fmt.Println("demo summary")
	for _, f := range failures {
		if f != "" {
			fmt.Println("FAIL " + f)
		}
	}
	for _, f := range failures {
		if f != "" {
			return fault.New(fault.CodeChecksum, "demo verification failed: %s", f)
		}
	}
	fmt.Println("PASS all scenarios verified")
	return nil
}

// demo holds the generated sample bytes shared by all scenarios.
type demo struct {
	root      string
	seed      uint64
	valid     []byte
	truncated []byte
	truncOff  int64
	badLength []byte
	badOff    int64
	streams   []*samplemedia.TrackStream
	normalSHA string
}

func (d *demo) buildSamples() {
	art := samplemedia.BuildMP4(samplemedia.MP4Spec{Seed: d.seed, PayloadBytes: 256})
	d.valid = art.Bytes
	cut, tc := samplemedia.TruncateInsideBox(art, "mdat", 48)
	d.truncated, d.truncOff = cut, tc.Offset
	bad, bc := samplemedia.CorruptBoxLength(art, "stco")
	d.badLength, d.badOff = bad, bc.Offset
	d.streams = samplemedia.BuildRTP(samplemedia.DefaultRTP(d.seed))
}

func (d *demo) constraints() plan.Constraints {
	return plan.Constraints{MinQuality: 4, Budget: 100, MaxSize: 1 << 20}
}

func (d *demo) input(name string, data []byte) pipeline.Input {
	return pipeline.Input{
		Path:   name,
		Bytes:  data,
		Params: map[string]string{"seed": fmt.Sprintf("%d", d.seed)},
	}
}

func dirFor(root, name string) string { return filepath.Join(root, name) }

var defaultScanLimits = scan.Limits{}
