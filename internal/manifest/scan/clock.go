package scan

import "time"

// utcNow is wrapped so tests can reason about deterministic index content.
func utcNow() string { return time.Now().UTC().Format(time.RFC3339Nano) }
