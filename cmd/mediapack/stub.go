package main

// Config drives one pipeline run.
type Config struct {
	Dir            string
	Seed           uint64
	InterruptAfter int // layer-segments; 0 = no interruption
	Corrupt        string
}

// cmdDemo generates sample inputs and runs the pipeline. (Stub, filled in
// by pipeline.go and demo.go.)
func cmdDemo(cfg Config) int {
	return runPipeline(cfg)
}

// cmdResume continues an interrupted export. (Stub.)
func cmdResume(dir string) int {
	return resumePipeline(dir)
}

// cmdVerify cross-checks artifacts against the manifest. (Stub.)
func cmdVerify(dir string, repeat int) int {
	return verifyPipeline(dir, repeat)
}
