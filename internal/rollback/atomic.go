// Package rollback publishes release directories by atomically switching a
// single "active" pointer.
//
// A release is written and verified under its own version directory before
// the pointer moves. The pointer file is replaced by rename, which is atomic
// on a single filesystem, so a reader either sees the whole old release or
// the whole new one. Recovery after an interruption only ever chooses between
// the complete old release and the complete new release; a release directory
// that is missing its verification record is treated as incomplete and is
// never activated, which rules out a mixed state.
package rollback

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"media-check/internal/fault"
)

// PointerFile is the file whose content names the active release.
const PointerFile = "ACTIVE"

// VerificationFile records the post-write check of a release.
const VerificationFile = "VERIFICATION.json"

// MarkerFile marks a release as completely written.
const MarkerFile = "COMPLETE"

// Verification is the record written after a release passes its checks.
type Verification struct {
	Version string            `json:"version"`
	Files   map[string]string `json:"files"` // relative path -> sha256
}

// Release describes a release directory.
type Release struct {
	Version  string
	Dir      string
	Complete bool
	Verified bool
	Files    []string
}

// Summary renders a release for output.
func (r Release) Summary() string {
	return fmt.Sprintf("release=%s complete=%v verified=%v files=%d",
		r.Version, r.Complete, r.Verified, len(r.Files))
}

// Publish writes files into a new version directory, writes the verification
// record and a completion marker, then switches the active pointer.
//
// If the switch is interrupted the caller can still recover: the old release
// remains complete and the new one is complete on disk but inactive.
func Publish(root, version string, files map[string][]byte, interruptBeforeSwitch bool) error {
	if version == "" || strings.ContainsAny(version, "/\\") {
		return fault.New(fault.CodePublishState, fault.OffsetUnknown, "invalid version %q", version)
	}
	dir := filepath.Join(root, version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fault.Wrap(fault.CodePublishState, fault.OffsetUnknown, err, "create release %s", version)
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	sums := make(map[string]string, len(files))
	for _, name := range names {
		if strings.ContainsAny(name, "/\\") || name == "" {
			return fault.New(fault.CodePublishState, fault.OffsetUnknown, "invalid file name %q", name)
		}
		path := filepath.Join(dir, name)
		if err := writeFile(path, files[name]); err != nil {
			return err
		}
		sum := sha256.Sum256(files[name])
		sums[name] = hex.EncodeToString(sum[:])
	}
	ver := Verification{Version: version, Files: sums}
	vb, err := json.MarshalIndent(ver, "", "  ")
	if err != nil {
		return fault.Wrap(fault.CodePublishState, fault.OffsetUnknown, err, "encode verification")
	}
	if err := writeFile(filepath.Join(dir, VerificationFile), append(vb, '\n')); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(dir, MarkerFile), []byte(version+"\n")); err != nil {
		return err
	}
	if interruptBeforeSwitch {
		return fault.Interrupted("publish before pointer switch")
	}
	return Switch(root, version)
}

// Switch atomically points ACTIVE at version.
func Switch(root, version string) error {
	dir := filepath.Join(root, version)
	rel, err := Inspect(dir)
	if err != nil {
		return err
	}
	if !rel.Complete || !rel.Verified {
		return fault.New(fault.CodePublishState, fault.OffsetUnknown,
			"refusing to activate incomplete release %s", version)
	}
	tmp := filepath.Join(root, PointerFile+".tmp")
	if err := writeFile(tmp, []byte(version+"\n")); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(root, PointerFile)); err != nil {
		os.Remove(tmp)
		return fault.Wrap(fault.CodePublishState, fault.OffsetUnknown, err, "switch pointer")
	}
	return nil
}

// Active returns the version named by the pointer, or "" when there is none.
func Active(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, PointerFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fault.Wrap(fault.CodePublishState, fault.OffsetUnknown, err, "read pointer")
	}
	v := strings.TrimSpace(string(data))
	if v == "" {
		return "", fault.New(fault.CodePublishState, fault.OffsetUnknown, "pointer is empty")
	}
	if strings.ContainsAny(v, "/\\") {
		return "", fault.New(fault.CodePublishState, fault.OffsetUnknown, "pointer names invalid version %q", v)
	}
	return v, nil
}

// List enumerates release directories under root.
func List(root string) ([]Release, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fault.Wrap(fault.CodePublishState, fault.OffsetUnknown, err, "list releases")
	}
	var out []Release
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		rel, err := Inspect(filepath.Join(root, e.Name()))
		if err != nil {
			return nil, err
		}
		out = append(out, rel)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// Inspect reads one release directory. It re-hashes every recorded file so a
// release whose bytes changed after verification is reported as incomplete.
func Inspect(dir string) (Release, error) {
	version := filepath.Base(dir)
	rel := Release{Version: version, Dir: dir}
	if _, err := os.Stat(filepath.Join(dir, MarkerFile)); err == nil {
		rel.Complete = true
	}
	verPath := filepath.Join(dir, VerificationFile)
	data, err := os.ReadFile(verPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return rel, fault.Wrap(fault.CodePublishState, fault.OffsetUnknown, err, "read verification")
		}
		return rel, nil
	}
	var ver Verification
	if err := json.Unmarshal(data, &ver); err != nil {
		return rel, fault.New(fault.CodePublishState, fault.OffsetUnknown,
			"release %s verification is corrupt: %v", version, err)
	}
	if ver.Version != version {
		return rel, fault.New(fault.CodeRollbackMixed, fault.OffsetUnknown,
			"release directory %s holds verification for %s", version, ver.Version)
	}
	ok := true
	names := make([]string, 0, len(ver.Files))
	for name := range ver.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		want := ver.Files[name]
		got, err := hashFile(filepath.Join(dir, name))
		if err != nil {
			ok = false
			continue
		}
		if got != want {
			ok = false
		}
	}
	rel.Verified = ok
	rel.Files = names
	return rel, nil
}

// Recover decides what to do after an interruption and returns the version
// that is active at the end.
//
// It rejects a state where the pointer names an incomplete release, because
// that is exactly the mixed state the kernel forbids. Otherwise it keeps the
// current pointer when it is valid; when no pointer exists it activates the
// newest complete, verified release.
func Recover(root string) (string, error) {
	active, err := Active(root)
	if err != nil {
		return "", err
	}
	releases, err := List(root)
	if err != nil {
		return "", err
	}
	byVersion := map[string]Release{}
	for _, r := range releases {
		byVersion[r.Version] = r
	}
	if active != "" {
		rel, ok := byVersion[active]
		if !ok || !rel.Complete || !rel.Verified {
			return "", fault.New(fault.CodeRollbackMixed, fault.OffsetUnknown,
				"active pointer names incomplete release %q; refusing mixed state", active)
		}
		return active, nil
	}
	var best *Release
	for i := range releases {
		r := &releases[i]
		if r.Complete && r.Verified && (best == nil || r.Version > best.Version) {
			best = r
		}
	}
	if best == nil {
		return "", fault.New(fault.CodeRollbackState, fault.OffsetUnknown,
			"no complete verified release to activate")
	}
	if err := Switch(root, best.Version); err != nil {
		return "", err
	}
	return best.Version, nil
}

// Rollback re-activates a previous complete release. It never deletes the
// current one, so the switch remains reversible and never yields a mixed
// directory tree.
func Rollback(root, version string) error {
	return Switch(root, version)
}

func writeFile(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fault.Wrap(fault.CodePublishState, fault.OffsetUnknown, err, "write %s", tmp)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fault.Wrap(fault.CodePublishState, fault.OffsetUnknown, err, "rename %s", path)
	}
	return nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
