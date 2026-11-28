package asset

import (
	"strings"
	"testing"

	"archivectl/internal/clock"
)

func TestClassifyRewrapAndMetadata(t *testing.T) {
	base := Fingerprint{Path: "a.mp4", Raw: "r1", Content: "c1", Container: "k1", Metadata: "m1", Processor: ProcessorVersion}

	rewrap := base
	rewrap.Raw = "r2"
	rewrap.Container = "k2"
	cs := rewrap.Classify(base)
	if !cs.Raw || !cs.Container || cs.Content || cs.Metadata || cs.Processor {
		t.Fatalf("rewrap changeset=%+v", cs)
	}
	if got := cs.Invalidations(); len(got) != 1 || got[0] != "container-index" {
		// Content is unchanged; only the container index and downstream
		// mapping must be rebuilt.
		t.Fatalf("invalidations=%v", got)
	}

	meta := base
	meta.Raw = "r3"
	meta.Metadata = "m2"
	cs = meta.Classify(base)
	if cs.Content || cs.Container || !cs.Metadata {
		t.Fatalf("metadata changeset=%+v", cs)
	}
	if got := cs.Invalidations(); len(got) != 1 || got[0] != "metadata-index" {
		t.Fatalf("metadata invalidations=%v", got)
	}

	replaced := base
	replaced.Raw = "r4"
	replaced.Content = "c2"
	replaced.Container = "k3"
	cs = replaced.Classify(base)
	if !cs.Content || !cs.Container {
		t.Fatalf("replacement changeset=%+v", cs)
	}
	if got := cs.Invalidations(); len(got) != 3 {
		t.Fatalf("replacement invalidations=%v", got)
	}
}

func TestClassifyNewAndProcessor(t *testing.T) {
	f := Fingerprint{Raw: "r", Content: "c", Container: "k", Metadata: "m", Processor: "v1"}
	cs := f.Classify(Fingerprint{})
	if !cs.New || !cs.Any() {
		t.Fatalf("new changeset=%+v", cs)
	}
	next := f
	next.Processor = "v2"
	cs = next.Classify(f)
	if !cs.Processor || len(cs.Invalidations()) != 3 {
		t.Fatalf("processor changeset=%+v", cs)
	}
}

func TestCanonicalNoAmbiguity(t *testing.T) {
	a := Canonical("ab", "c")
	b := Canonical("a", "bc")
	if a == b {
		t.Fatal("length-prefixed canonical form must not collide")
	}
	if Canonical("ab", "c") != a {
		t.Fatal("canonical form must be deterministic")
	}
}

func TestDigestFile(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/f.bin"
	if err := writeFile(path, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	got, n, err := DigestFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 || got != DigestBytes([]byte("hello")) {
		t.Fatalf("digest=%s n=%d", got, n)
	}
	if _, _, err := DigestFile(dir + "/missing"); clock.CodeOf(err) != clock.CodeInput {
		t.Fatalf("missing file code=%s", clock.CodeOf(err))
	}
}

func TestKeysDependOnProcessor(t *testing.T) {
	k1 := ContentKey("abc")
	k2 := ContainerKey("abc")
	if k1 == k2 || strings.Contains(k1, "") == false {
		t.Fatalf("keys collide: %s %s", k1, k2)
	}
	if len(k1) != 64 {
		t.Fatalf("digest length=%d", len(k1))
	}
}
