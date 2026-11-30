// Package batch runs an offline fragment regression over a local set of
// fragments, checkpointing one result per fragment. On resume it re-derives
// each fragment's source hash and recomputes only missing or changed blocks;
// committed blocks that still match are left untouched.
package batch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"

	"regress/internal"
	"regress/internal/checkpoint"
)

// Fragment is one unit of batch work. Data is the fragment's raw bytes and
// Name is a stable label used in reports.
type Fragment struct {
	Index int
	Name  string
	Data  []byte
}

// SourceHash returns the hex SHA-256 of the fragment bytes.
func (f Fragment) SourceHash() string {
	sum := sha256.Sum256(f.Data)
	return hex.EncodeToString(sum[:])
}

// Compute derives a fragment's regression result. It must be deterministic
// for a given fragment so repeated runs produce identical hashes.
type Compute func(Fragment) ([]byte, error)

// payload is the checkpoint block's decoded content.
type payload struct {
	SourceHash string `json:"source_hash"`
	OutputHash string `json:"output_hash"`
	Output     []byte `json:"output"`
}

// Outcome records what happened to one fragment during a run.
type Outcome struct {
	Fragment   int
	Name       string
	SourceHash string
	OutputHash string
	Resumed    bool
	Recomputed bool
}

// Summary is the aggregate run result.
type Summary struct {
	Outcomes    []Outcome
	Resumed     int
	Recomputed  int
	Unchanged   int
	Interrupted bool
	Digest      string
	IndexPath   string
}

// ResultHashAt returns the stored output hash for a fragment, if committed.
func (s Summary) ResultHashAt(fragment int) (string, bool) {
	for _, o := range s.Outcomes {
		if o.Fragment == fragment {
			return o.OutputHash, true
		}
	}
	return "", false
}

// Options configures a batch run.
type Options struct {
	// InterruptAfter stops the run after this many newly committed
	// fragments. Zero runs to completion; a negative value is an error.
	InterruptAfter int
}

// Run processes fragments in ascending index order against index. When the
// index cannot be read because it is truncated or corrupt, it is quarantined
// and rebuilt from scratch, which is reported through Recomputed.
func Run(index *checkpoint.Index, fragments []Fragment, compute Compute, opts Options) (Summary, error) {
	if opts.InterruptAfter < 0 {
		return Summary{}, core.NewError(core.CodeParamInvalid, core.PhaseBatch,
			"interrupt-after %d is negative", opts.InterruptAfter)
	}
	if compute == nil {
		return Summary{}, core.NewError(core.CodeParamInvalid, core.PhaseBatch, "compute function is nil")
	}
	ordered := append([]Fragment(nil), fragments...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Index < ordered[j].Index })
	for i := 1; i < len(ordered); i++ {
		if ordered[i].Index == ordered[i-1].Index {
			return Summary{}, core.NewError(core.CodeParamInvalid, core.PhaseBatch,
				"fragment index %d is duplicated", ordered[i].Index)
		}
	}

	summary := Summary{IndexPath: index.Path()}
	committed := 0
	for _, frag := range ordered {
		srcHash := frag.SourceHash()
		if out, ok := resumeBlock(index, frag, srcHash); ok {
			summary.Resumed++
			summary.Unchanged++
			summary.Outcomes = append(summary.Outcomes, out)
			continue
		}
		output, err := compute(frag)
		if err != nil {
			return summary, err
		}
		outHash := sha256.Sum256(output)
		p := payload{SourceHash: srcHash, OutputHash: hex.EncodeToString(outHash[:]), Output: output}
		encoded, err := json.Marshal(p)
		if err != nil {
			return summary, core.Wrap(core.CodeBatch, core.PhaseBatch, err, "encode fragment %d result", frag.Index)
		}
		if index.Has(frag.Index) {
			// A stale or damaged block is replaced atomically.
			if err := index.Replace(frag.Index, encoded); err != nil {
				return summary, err
			}
		} else if err := index.Put(frag.Index, encoded); err != nil {
			return summary, err
		}
		summary.Recomputed++
		summary.Outcomes = append(summary.Outcomes, Outcome{
			Fragment: frag.Index, Name: frag.Name, SourceHash: srcHash,
			OutputHash: p.OutputHash, Recomputed: true,
		})
		committed++
		if opts.InterruptAfter > 0 && committed >= opts.InterruptAfter {
			summary.Interrupted = true
			break
		}
	}
	summary.Digest = index.Digest()
	return summary, nil
}

// resumeBlock reports whether a committed block is still valid for frag.
func resumeBlock(index *checkpoint.Index, frag Fragment, srcHash string) (Outcome, bool) {
	entry, ok := index.Entry(frag.Index)
	if !ok {
		return Outcome{}, false
	}
	var p payload
	if err := json.Unmarshal(entry.Result, &p); err != nil {
		return Outcome{}, false
	}
	if p.SourceHash != srcHash {
		return Outcome{}, false
	}
	// Re-verify the stored output against its recorded hash so a partially
	// damaged payload is recomputed rather than trusted.
	sum := sha256.Sum256(p.Output)
	if hex.EncodeToString(sum[:]) != p.OutputHash {
		return Outcome{}, false
	}
	return Outcome{
		Fragment: frag.Index, Name: frag.Name, SourceHash: srcHash,
		OutputHash: p.OutputHash, Resumed: true,
	}, true
}

// RecoverIndex opens an index, quarantining it if it is truncated or
// corrupt. The returned rebuilt flag reports whether a fresh index was made.
func RecoverIndex(path string) (idx *checkpoint.Index, rebuilt bool, quarantine string, err error) {
	idx, err = checkpoint.Open(path)
	if err == nil {
		return idx, false, "", nil
	}
	code := core.CodeOf(err)
	if code != core.CodeIndexTruncated && code != core.CodeIndexCorrupt {
		return nil, false, "", err
	}
	quarantine = path + ".corrupt"
	if rerr := os.Rename(path, quarantine); rerr != nil {
		return nil, false, "", core.Wrap(core.CodeIO, core.PhaseBatch, rerr,
			"quarantine corrupt index %q", path)
	}
	idx, err = checkpoint.Open(path)
	if err != nil {
		return nil, false, quarantine, err
	}
	return idx, true, quarantine, nil
}

// FormatSummary renders the terminal summary used by the CLI.
func (s Summary) FormatSummary() string {
	var b []byte
	b = append(b, fmt.Sprintf("resumed_fragments=%d\n", s.Resumed)...)
	b = append(b, fmt.Sprintf("recomputed_fragments=%d\n", s.Recomputed)...)
	b = append(b, fmt.Sprintf("final_digest=%s\n", s.Digest)...)
	if s.Interrupted {
		b = append(b, "interrupted=true\n"...)
	}
	return string(b)
}
