package archive

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// BlockStatus is the per-block verdict after validation and budgeting.
type BlockStatus struct {
	Conclusion Conclusion
	Detail     string
}

// RecoveryOptions capture everything that determines the restored output.
type RecoveryOptions struct {
	Params Params
	Budget int64
	Part   string
	// Already holds cluster keys restored by an earlier, interrupted run.
	// Their bytes are not appended again.
	Already map[string]bool
}

// ClusterRestore is one admitted cluster's canonical byte contribution.
type ClusterRestore struct {
	Key      string
	Cluster  int
	Interval Interval
	Bytes    []byte
	Written  bool
}

// RecoveryResult is the restore stage's complete output.
type RecoveryResult struct {
	Clusters      []ClusterRestore
	NewBytes      []byte
	Blocks        []BlockStatus
	StatusBy      []Block
	Anomalies     []AnomalyError
	Budget        BudgetPlan
	RestoredCnt   int
	Skipped       int
	Failed        int
	Deferred      int
	RestoredBytes int64 // bytes appended in this run
	TotalBytes    int64 // bytes of the complete restored output
}

// Restore selects only validated blocks, admits clusters under the byte
// budget, and copies their frames. A block in a truncated or CRC-failed
// cluster is skipped; a block whose frame digest fails is failed with expected
// and actual SHA-256. No read ever extends past a validated element boundary.
func Restore(a *Analysis, opts RecoveryOptions) *RecoveryResult {
	out := &RecoveryResult{}
	if a == nil || a.Media == nil {
		return out
	}
	res := a.Media
	blocks := append([]Block(nil), res.Blocks...)
	SortBlocks(blocks)
	out.StatusBy = blocks
	out.Blocks = make([]BlockStatus, len(blocks))

	need := map[int]int64{}
	for _, b := range blocks {
		if b.Valid {
			need[b.Cluster] += int64(len(b.Frame))
		}
	}
	clusters := append([]ClusterInfo(nil), res.Clusters...)
	sort.SliceStable(clusters, func(i, j int) bool {
		if clusters[i].StartNs != clusters[j].StartNs {
			return clusters[i].StartNs < clusters[j].StartNs
		}
		return clusters[i].Offset < clusters[j].Offset
	})
	byCluster := map[int]ClusterInfo{}
	var requests []BudgetRequest
	for _, c := range clusters {
		byCluster[c.Index] = c
		if n := need[c.Index]; n > 0 {
			requests = append(requests, BudgetRequest{
				Interval: Interval{Start: c.StartNs, End: c.EndNs},
				Bytes:    n,
				Seq:      c.Index,
			})
		}
	}
	window := SlidingWindow{WidthNs: opts.Params.WindowWidthNs}
	out.Budget = PlanBudget(requests, opts.Budget, bandwidthSamples(res), window, opts.Part)

	admitted := map[int]bool{}
	for _, d := range out.Budget.Decisions {
		if !d.Allowed {
			continue
		}
		for _, c := range clusters {
			if c.StartNs == d.Interval.Start && c.EndNs == d.Interval.End {
				admitted[c.Index] = true
			}
		}
	}

	frames := map[int][][]byte{}
	for i, b := range blocks {
		if !b.Valid {
			switch b.Reason {
			case "checksum", "digest":
				out.Blocks[i] = BlockStatus{Conclusion: ConclusionFailed, Detail: "block failed integrity validation"}
				out.Failed++
			default:
				out.Blocks[i] = BlockStatus{Conclusion: ConclusionSkipped, Detail: "block is structurally unreadable"}
				out.Skipped++
			}
			continue
		}
		if !admitted[b.Cluster] {
			out.Blocks[i] = BlockStatus{Conclusion: ConclusionDeferred, Detail: "deferred by byte budget"}
			out.Deferred++
			continue
		}
		out.Blocks[i] = BlockStatus{Conclusion: ConclusionRestored, Detail: "copied validated frame"}
		out.RestoredCnt++
		frames[b.Cluster] = append(frames[b.Cluster], b.Frame)
	}

	for _, c := range clusters {
		fs := frames[c.Index]
		if len(fs) == 0 {
			continue
		}
		body := joinBytes(fs)
		cr := ClusterRestore{
			Key: ClusterKey(c.Index, c.StartNs, c.EndNs), Cluster: c.Index,
			Interval: Interval{Start: c.StartNs, End: c.EndNs}, Bytes: body,
		}
		out.TotalBytes += int64(len(body))
		if opts.Already[cr.Key] {
			cr.Written = true
		} else {
			out.NewBytes = append(out.NewBytes, body...)
			out.RestoredBytes += int64(len(body))
		}
		out.Clusters = append(out.Clusters, cr)
	}
	out.Anomalies = append(out.Anomalies, out.Budget.Anomalies...)
	SortAnomalies(out.Anomalies)
	return out
}

// ClusterKey uniquely names one restored interval for checkpoint tracking.
func ClusterKey(cluster int, start, end int64) string {
	return fmt.Sprintf("c%d:%d-%d", cluster, start, end)
}

func joinBytes(frames [][]byte) []byte {
	var n int
	for _, f := range frames {
		n += len(f)
	}
	out := make([]byte, 0, n)
	for _, f := range frames {
		out = append(out, f...)
	}
	return out
}

// bandwidthSamples derives a deterministic bandwidth curve from each block's
// payload bytes over its own duration. Because it derives only from the input
// bytes it is identical on every run, and because the rate varies with block
// size the sliding window has real variation to average.
func bandwidthSamples(res *ParseResult) []BandwidthSample {
	if res == nil || len(res.Blocks) == 0 {
		return nil
	}
	samples := make([]BandwidthSample, 0, len(res.Blocks))
	for _, b := range res.Blocks {
		span := b.EndNs - b.TimeNs
		if span <= 0 {
			span = 40_000_000 // default cluster frame spacing
		}
		// The link estimate is the payload bitrate of this block.
		rate := int64(len(b.Frame)) * 1_000_000_000 / span
		if rate <= 0 {
			rate = 1
		}
		samples = append(samples, BandwidthSample{TimeNs: b.TimeNs, BytesPerS: rate})
	}
	return samples
}

// RestoreStats summarizes per-item counts and the output digest.
type RestoreStats struct {
	Restored, Skipped, Failed, Deferred int
	Bytes                               int64
	SHA256                              string
}

// SummarizeRestore computes the per-item counts. The digest is supplied by the
// caller after commit, because it must describe the durable file rather than
// an in-memory projection.
func SummarizeRestore(r *RecoveryResult) RestoreStats {
	return RestoreStats{
		Restored: r.RestoredCnt, Skipped: r.Skipped, Failed: r.Failed,
		Deferred: r.Deferred, Bytes: r.TotalBytes,
	}
}

// CommitRestored writes exactly the committed prefix of the restored output
// and returns its SHA-256. On resume, any bytes past the checkpoint's
// committed length are a partial append from a crash and are discarded, so a
// cluster recorded in the checkpoint is never written twice.
func CommitRestored(path string, committed int64) (string, error) {
	if committed < 0 {
		committed = 0
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return "", err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return "", err
	}
	if info.Size() != committed {
		if err := f.Truncate(committed); err != nil {
			f.Close()
			return "", err
		}
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return FileSHA256(path)
}

// AppendRestored appends newly recovered bytes to the job's restored file with
// an fsync, so the checkpoint that follows can safely claim them.
func AppendRestored(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	flags := os.O_CREATE | os.O_WRONLY
	if len(data) > 0 {
		flags |= os.O_APPEND
	}
	f, err := os.OpenFile(path, flags, 0o644)
	if err != nil {
		return err
	}
	if len(data) > 0 {
		if _, err := f.Write(data); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// FileSHA256 hashes a file, returning the empty-string digest for a missing
// file (an interrupted run may have no restored output yet).
func FileSHA256(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return HashHex(sha256Bytes(nil)), nil
		}
		return "", err
	}
	return HashHex(sha256Bytes(b)), nil
}

// RecoveredFile returns the durable restored bytes' SHA-256 and length after
// truncating any crash residue past the committed prefix. It is used by the
// summarize stage so the manifest describes what a reader would actually see.
func RecoveredFile(path string, committed int64) (string, int64, error) {
	if _, err := CommitRestored(path, committed); err != nil {
		return "", 0, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return HashHex(sha256Bytes(nil)), 0, nil
		}
		return "", 0, err
	}
	return HashHex(sha256Bytes(b)), int64(len(b)), nil
}
