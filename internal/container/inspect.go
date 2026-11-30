package container

import (
	"bytes"
	"encoding/binary"
	"io"

	"github.com/abema/go-mp4"

	"mediad/internal/model"
)

// Inspect parses a built fragment, recomputes the mdat checksum and decodes
// the digest free box. It does not trust the stored digest for the returned
// Checksum (that is recomputed); VerifyFragment enforces equality.
func Inspect(r io.ReadSeeker) (*FragmentInfo, error) {
	info := &FragmentInfo{}
	var mdatData []byte
	var meta []byte

	handler := func(h *mp4.ReadHandle) (interface{}, error) {
		switch {
		case h.BoxInfo.Type == mp4.BoxTypeMdat():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			mdatData = append(mdatData, box.(*mp4.Mdat).Data...)
			return nil, nil
		case h.BoxInfo.Type == mp4.BoxTypeMoof():
			info.MoofCount++
			return h.Expand()
		case h.BoxInfo.Type == mp4.BoxTypeTrun():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			info.SampleCount = box.(*mp4.Trun).SampleCount
			return nil, nil
		case h.BoxInfo.Type == mp4.BoxTypeTfhd():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			info.TrackID = box.(*mp4.Tfhd).TrackID
			return nil, nil
		case h.BoxInfo.Type == mp4.BoxTypeTfdt():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			info.BaseMediaDecodeTime = box.(*mp4.Tfdt).GetBaseMediaDecodeTime()
			return nil, nil
		case h.BoxInfo.Type == mp4.BoxTypeFree():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			data := box.(*mp4.Free).Data
			if bytes.HasPrefix(data, metaMagic[:]) {
				meta = data
			}
			return nil, nil
		case h.BoxInfo.Type == mp4.BoxTypeMoov() ||
			h.BoxInfo.Type == mp4.BoxTypeTraf() ||
			h.BoxInfo.Type == mp4.BoxTypeMvex():
			return h.Expand()
		default:
			return nil, nil
		}
	}

	if _, err := mp4.ReadBoxStructure(r, handler); err != nil {
		return nil, model.NewError(model.StageContainer, "inspect parse failed: "+err.Error(), err)
	}

	sum := sha256Sum(mdatData)
	info.Checksum = sum
	info.DataLen = len(mdatData)

	if len(meta) == 0 {
		return nil, model.NewError(model.StageContainer, ErrNoDigest.Error(), ErrNoDigest)
	}
	idx, hasLoss, err := decodeMeta(meta)
	if err != nil {
		return nil, err
	}
	info.Index = idx
	info.HasLoss = hasLoss
	return info, nil
}

// VerifyFragment inspects the fragment and confirms the recomputed mdat
// checksum equals the digest recorded in the free box.
func VerifyFragment(r io.ReadSeeker) (*FragmentInfo, error) {
	info, err := Inspect(r)
	if err != nil {
		return nil, err
	}
	// Re-read the stored digest independently from the free box.
	stored, err := storedDigest(r)
	if err != nil {
		return nil, err
	}
	if info.Checksum != stored {
		return info, model.NewError(model.StageContainer,
			"stored "+stored+" != recomputed "+info.Checksum, ErrDigestMismatch)
	}
	return info, nil
}

func storedDigest(r io.ReadSeeker) (string, error) {
	var meta []byte
	handler := func(h *mp4.ReadHandle) (interface{}, error) {
		if h.BoxInfo.Type == mp4.BoxTypeFree() {
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			data := box.(*mp4.Free).Data
			if bytes.HasPrefix(data, metaMagic[:]) {
				meta = data
			}
		}
		if h.BoxInfo.Type == mp4.BoxTypeMoov() ||
			h.BoxInfo.Type == mp4.BoxTypeMoof() ||
			h.BoxInfo.Type == mp4.BoxTypeTraf() ||
			h.BoxInfo.Type == mp4.BoxTypeMvex() {
			return h.Expand()
		}
		return nil, nil
	}
	if _, err := mp4.ReadBoxStructure(r, handler); err != nil {
		return "", model.NewError(model.StageContainer, "digest parse failed: "+err.Error(), err)
	}
	if len(meta) == 0 {
		return "", model.NewError(model.StageContainer, ErrNoDigest.Error(), ErrNoDigest)
	}
	// Layout: 4 magic + 1 version + 1 loss + 4 index + 32 checksum.
	if len(meta) < 42 {
		return "", model.NewError(model.StageContainer, "digest box too short", nil)
	}
	return hexEncode(meta[10:42]), nil
}

func decodeMeta(meta []byte) (index int, hasLoss bool, err error) {
	if len(meta) < 42 {
		return 0, false, model.NewError(model.StageContainer, "digest box too short", nil)
	}
	if !bytes.HasPrefix(meta, metaMagic[:]) {
		return 0, false, model.NewError(model.StageContainer, "bad digest magic", nil)
	}
	hasLoss = meta[5] == 1
	index = int(binary.BigEndian.Uint32(meta[6:10]))
	return index, hasLoss, nil
}

func sha256Sum(data []byte) string {
	return hexEncode(sha256Raw(data))
}
