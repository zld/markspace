package main

import (
	"fmt"
	"os"

	"mediakernel/internal/fault"
	"mediakernel/internal/pipeline"
)

type verifyFlags struct {
	input  string
	trace  string
	range_ string
}

func parseVerify(args []string) (verifyFlags, error) {
	var f verifyFlags
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--input":
			if i+1 >= len(args) {
				return f, fault.New(fault.CodeBadArgument, "--input needs a value")
			}
			f.input = args[i+1]
			i++
		case "--trace":
			if i+1 >= len(args) {
				return f, fault.New(fault.CodeBadArgument, "--trace needs a value")
			}
			f.trace = args[i+1]
			i++
		case "--range":
			if i+1 >= len(args) {
				return f, fault.New(fault.CodeBadArgument, "--range needs a value")
			}
			f.range_ = args[i+1]
			i++
		default:
			return f, fault.New(fault.CodeBadArgument, "unexpected argument %q", args[i])
		}
	}
	if f.input == "" {
		return f, fault.New(fault.CodeBadArgument, "--input is required")
	}
	return f, nil
}

func cmdVerify(args []string) error {
	f, err := parseVerify(args)
	if err != nil {
		return err
	}
	object, err := os.ReadFile(f.input)
	if err != nil {
		return err
	}
	if len(object) == 0 {
		return fault.New(fault.CodeEmptyInput, "empty input file").AtOffset(0)
	}
	win := pipeline.Window{StartNum: 0, StartDen: 1, EndNum: 1, EndDen: 1}
	if f.range_ != "" {
		win, err = parseRange(f.range_)
		if err != nil {
			return err
		}
	}
	cfg := pipeline.Config{Object: object, Window: win, MaxPending: 1 << 16}
	if f.trace != "" {
		traceBytes, rerr := os.ReadFile(f.trace)
		if rerr != nil {
			return rerr
		}
		cfg.Trace = traceBytes
	}
	stateDir, err := os.MkdirTemp("", "mediademo-verify-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stateDir)
	rep, err := pipeline.Run(cfg, stateDir, 2)
	if err != nil {
		// An empty/unrepresentable window is a caller-side argument problem,
		// even though the pipeline reports it with a data-domain fault code.
		root := fault.Root(err)
		if root.Code == fault.CodeEmptyRange || root.Code == fault.CodeUnrepresentable {
			return fault.New(fault.CodeBadArgument, "%s", err.Error())
		}
		return err
	}
	fmt.Printf("tracks=%d index_entries=%d samples_read=%d sha256=%s\n",
		rep.TrackCount, rep.IndexEntries, rep.SamplesRead, rep.SHA256)
	return nil
}

// parseRange accepts "a/b:c/d" meaning half-open [a/b, c/d) seconds.
func parseRange(s string) (pipeline.Window, error) {
	colon := -1
	for i, c := range s {
		if c == ':' {
			colon = i
			break
		}
	}
	if colon <= 0 || colon == len(s)-1 {
		return pipeline.Window{}, fault.New(fault.CodeBadArgument,
			"range must look like a/b:c/d, got %q", s)
	}
	sn, sd, err := parseFraction(s[:colon])
	if err != nil {
		return pipeline.Window{}, err
	}
	en, ed, err := parseFraction(s[colon+1:])
	if err != nil {
		return pipeline.Window{}, err
	}
	return pipeline.Window{StartNum: sn, StartDen: sd, EndNum: en, EndDen: ed}, nil
}

func parseFraction(s string) (num, den int64, err error) {
	slash := -1
	for i, c := range s {
		if c == '/' {
			slash = i
			break
		}
	}
	if slash <= 0 || slash == len(s)-1 {
		return 0, 0, fault.New(fault.CodeBadArgument, "fraction must be n/d, got %q", s)
	}
	num, err1 := parseInt64(s[:slash])
	den, err2 := parseInt64(s[slash+1:])
	if err1 != nil || err2 != nil || den <= 0 || num < 0 {
		return 0, 0, fault.New(fault.CodeBadArgument, "invalid fraction %q", s)
	}
	return num, den, nil
}

func parseInt64(s string) (int64, error) {
	if s == "" {
		return 0, fmt.Errorf("empty integer")
	}
	var v int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("not a digit")
		}
		v = v*10 + int64(c-'0')
	}
	return v, nil
}
