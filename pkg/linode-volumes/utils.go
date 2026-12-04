package linodevolumes

import (
	"errors"
	"fmt"
	"hash/fnv"
	"regexp"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
)

type (
	withVolume interface {
		GetVolumeId() string
	}

	withNode interface {
		GetNodeId() string
	}
)

// TODO: Rename this variable
const LinodeVolumeLabelLength = 32

// maxLinodeTagLength is Linode's tag-length cap (the API declares minLength 3,
// maxLength 50). Distinct from the 32-char Volume LABEL cap, and the extra
// headroom is why <namespace>-<pvc> fits here where it did not always fit there.
const maxLinodeTagLength = 50

var (
	ErrInvalidLinodeVolume = errors.New("invalid linode volume key")
	invalidLinodeTagChars  = regexp.MustCompile(`[^A-Za-z0-9_-]`)
)

// WorkloadTags are the per-Volume tags carrying which workload owns this Volume.
//
// TAGS, NOT THE LABEL, AND THAT IS THE WHOLE POINT. The label is load-bearing —
// the CSI resolves the block device from the label baked into the PV's immutable
// volumeHandle, so writing it after creation permanently breaks the next mount.
// NOTHING reads tags to find a device, so they can be written, corrected and rewritten
// freely. This restores the readability the label used to give without any of the risk.
//
// Two tags rather than one joined string, because they answer different
// questions in the Cloud Manager: `ns-<namespace>` filters every Volume in a
// namespace (few distinct values, one per namespace), and `<namespace>-<pvc>`
// identifies the single workload. Unlike labels, tags need not be
// account-unique, so StatefulSet replicas do NOT collide here.
func WorkloadTags(pv corev1.PersistentVolume) []string {
	if pv.Spec.ClaimRef == nil || pv.Namespace == "" {
		return nil // no claim at all: nothing to name
	}
	return []string{
		fitLinodeTag("ns-" + pv.Namespace),
		fitLinodeTag(pv.Namespace + "-" + pv.Spec.ClaimRef.Name),
	}
}

// fitLinodeTag sanitizes to the charset Linode accepted for Volume labels
// ([A-Za-z0-9_-], the safe subset) and squeezes to maxLinodeTag by dropping from
// the MIDDLE, keeping the tail.
//
// Keeping the tail is not cosmetic. A StatefulSet's ordinal lives on the right,
// so truncating from the right collapses `data-platform-openbao-{0,1,2}` into one
// string — which is exactly how the old relabeler made three replicas ask for a
// single account-unique label and fail. Tags tolerate duplicates, so this is a
// readability bug here rather than a breakage, but it is the same mistake and it
// is just as easy to avoid.
func fitLinodeTag(s string) string {
	out := invalidLinodeTagChars.ReplaceAllString(s, "-")
	if len(out) > maxLinodeTagLength {
		const tailKeep = 8
		head := maxLinodeTagLength - tailKeep - 1 // -1 for the joining '-'
		tail := strings.TrimLeft(out[len(out)-tailKeep:], "-")
		out = strings.TrimRight(out[:head], "-") + "-" + tail
	}
	return strings.TrimRight(out, "-")
}

func hashStringToInt(b string) int {
	algorithm := fnv.New32a()
	_, _ = algorithm.Write([]byte(b))
	i := algorithm.Sum32()
	return int(i)
}

func VolumeIdAsInt(caller string, w withVolume) (int, error) {
	strVolID := w.GetVolumeId()
	if caller != "" {
		caller += " "
	}

	if strVolID == "" {
		return 0, status.Errorf(codes.InvalidArgument, "%sVolume ID must be provided", caller)
	}

	volID := 0
	if key, err := ParseLinodeVolumeKey(strVolID); err == nil {
		volID = key.GetVolumeID()
	} else {
		// hack to permit csi-test to use ill-formatted volumeids
		volID = hashStringToInt(strVolID)
	}

	return volID, nil
}

func NodeIdAsInt(caller string, w withNode) (int, error) {
	strNodeID := w.GetNodeId()
	if caller != "" {
		caller += " "
	}

	if strNodeID == "" {
		return 0, status.Errorf(codes.InvalidArgument, "%sNode ID must be provided", caller)
	}

	nodeID, err := strconv.Atoi(strNodeID)
	if err != nil {
		nodeID = hashStringToInt(strNodeID)
	}

	return nodeID, nil
}

type LinodeVolumeKey struct {
	VolumeID int
	Label    string
}

func CreateLinodeVolumeKey(id int, label string) LinodeVolumeKey {
	return LinodeVolumeKey{id, label}
}

func ParseLinodeVolumeKey(key string) (*LinodeVolumeKey, error) {
	keys := strings.SplitN(key, "-", 2)
	if len(keys) != 2 {
		return nil, ErrInvalidLinodeVolume
	}

	volumeID, err := strconv.Atoi(keys[0])
	if err != nil {
		return nil, fmt.Errorf("invalid linode volume id: %q", keys[0])
	}

	lvk := LinodeVolumeKey{volumeID, keys[1]}
	return &lvk, nil
}

func (key *LinodeVolumeKey) GetVolumeID() int {
	return key.VolumeID
}

func (key *LinodeVolumeKey) GetVolumeLabel() string {
	return key.Label
}

func (key *LinodeVolumeKey) GetNormalizedLabel() string {
	label := key.Label
	if len(label) > LinodeVolumeLabelLength {
		label = label[:LinodeVolumeLabelLength]
	}

	return label
}

func (key *LinodeVolumeKey) GetNormalizedLabelWithPrefix(prefix string) string {
	label := prefix + key.GetNormalizedLabel()
	if len(label) > LinodeVolumeLabelLength {
		label = label[:LinodeVolumeLabelLength]
	}
	return label
}

func (key *LinodeVolumeKey) GetVolumeKey() string {
	volumeName := key.GetNormalizedLabel()
	return fmt.Sprintf("%d-%s", key.VolumeID, volumeName)
}
