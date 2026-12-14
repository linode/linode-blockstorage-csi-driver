package fake

import (
	"context"
	"fmt"
)

// Operation identifies a LinodeClient method for fault injection.
type Operation string

const (
	ListInstances         Operation = "ListInstances"
	ListVolumes           Operation = "ListVolumes"
	ListInstanceVolumes   Operation = "ListInstanceVolumes"
	ListInstanceDisks     Operation = "ListInstanceDisks"
	GetRegion             Operation = "GetRegion"
	GetInstance           Operation = "GetInstance"
	GetVolume             Operation = "GetVolume"
	CreateVolume          Operation = "CreateVolume"
	CloneVolume           Operation = "CloneVolume"
	UpdateVolume          Operation = "UpdateVolume"
	AttachVolume          Operation = "AttachVolume"
	DetachVolume          Operation = "DetachVolume"
	WaitForVolumeLinodeID Operation = "WaitForVolumeLinodeID"
	WaitForVolumeStatus   Operation = "WaitForVolumeStatus"
	DeleteVolume          Operation = "DeleteVolume"
	ResizeVolume          Operation = "ResizeVolume"
	NewEventPoller        Operation = "NewEventPoller"
)

// FaultPhase selects whether a failure happens before or after a successful mutation.
type FaultPhase uint8

const (
	FaultBefore FaultPhase = iota
	FaultAfter
)

// FaultRule configures a failure for the public LinodeClient method named by Operation.
// Times is the number of matching calls to affect; zero means indefinitely.
// ResourceID matches the integer ID argument, and RegionID matches GetRegion.
// Exactly one of Err and WaitForContext must be set. WaitForContext blocks until
// the request is canceled and returns its context error.
type FaultRule struct {
	Operation      Operation
	ResourceID     *int
	RegionID       *string
	Phase          FaultPhase
	Times          int
	Err            error
	WaitForContext bool
}

// InjectFault appends a rule. The first matching rule takes precedence.
// A rule is consumed when a call starts, even if the operation later fails.
// Post-commit faults apply only after successful mutations. Internal helper
// calls do not consume rules for other public methods.
func (f *LinodeAPI) InjectFault(rule FaultRule) error {
	var hasID, hasRegionID, mutating bool
	switch rule.Operation {
	case ListInstances, ListVolumes, NewEventPoller:
	case GetRegion:
		hasRegionID = true
	case ListInstanceVolumes, ListInstanceDisks, GetInstance, GetVolume,
		WaitForVolumeLinodeID, WaitForVolumeStatus:
		hasID = true
	case CreateVolume:
		mutating = true
	case CloneVolume, UpdateVolume, AttachVolume, DetachVolume, DeleteVolume, ResizeVolume:
		hasID, mutating = true, true
	default:
		return fmt.Errorf("unknown Linode API operation %q", rule.Operation)
	}
	if rule.ResourceID != nil && !hasID || rule.RegionID != nil && !hasRegionID {
		return fmt.Errorf("invalid resource selector for operation %q", rule.Operation)
	}
	if rule.Phase != FaultBefore && rule.Phase != FaultAfter {
		return fmt.Errorf("invalid fault phase %d", rule.Phase)
	}
	if rule.Phase == FaultAfter && !mutating {
		return fmt.Errorf("post-commit faults are not supported for %q", rule.Operation)
	}
	if rule.Times < 0 {
		return fmt.Errorf("fault count must not be negative")
	}
	if (rule.Err != nil) == rule.WaitForContext {
		return fmt.Errorf("set exactly one of Err and WaitForContext")
	}
	rule.ResourceID = clonePointer(rule.ResourceID)
	rule.RegionID = clonePointer(rule.RegionID)

	f.faultMu.Lock()
	defer f.faultMu.Unlock()
	f.faults = append(f.faults, rule)
	return nil
}

// ClearFaults removes queued rules; it does not cancel already selected faults.
func (f *LinodeAPI) ClearFaults() {
	f.faultMu.Lock()
	defer f.faultMu.Unlock()
	f.faults = nil
}

func (f *LinodeAPI) takeFault(operation Operation, id *int, region *string) (FaultRule, bool) {
	f.faultMu.Lock()
	defer f.faultMu.Unlock()
	for i, rule := range f.faults {
		if rule.Operation != operation ||
			(rule.ResourceID != nil && (id == nil || *rule.ResourceID != *id)) ||
			(rule.RegionID != nil && (region == nil || *rule.RegionID != *region)) {
			continue
		}
		if rule.Times > 0 {
			f.faults[i].Times--
			if f.faults[i].Times == 0 {
				f.faults = append(f.faults[:i], f.faults[i+1:]...)
			}
		}
		return rule, true
	}
	return FaultRule{}, false
}

func (rule FaultRule) fail(ctx context.Context) error {
	if rule.WaitForContext {
		<-ctx.Done()
		return ctx.Err()
	}
	return rule.Err
}

func withFault[T any](ctx context.Context, f *LinodeAPI, operation Operation, id *int, region *string, call func() (T, error)) (T, error) {
	rule, found := f.takeFault(operation, id, region)
	if found && rule.Phase == FaultBefore {
		var zero T
		return zero, rule.fail(ctx)
	}
	result, err := call()
	if err != nil {
		return result, err
	}
	if found && rule.Phase == FaultAfter {
		var zero T
		return zero, rule.fail(ctx)
	}
	return result, nil
}

func withFaultError(ctx context.Context, f *LinodeAPI, operation Operation, id *int, call func() error) error {
	_, err := withFault(ctx, f, operation, id, nil, func() (struct{}, error) {
		return struct{}{}, call()
	})
	return err
}
