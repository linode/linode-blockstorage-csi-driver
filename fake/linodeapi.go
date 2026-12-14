package fake

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/linode/linodego/v2"
	"k8s.io/utils/ptr"

	linodeclient "github.com/linode/linode-blockstorage-csi-driver/pkg/linode-client"
)

// NonInstanceID is a sentinel value that does not correspond to an instance ID.
// The in-memory implementation never assigns an instance ID of 0.
const NonInstanceID = 0

// errNotFound is a sentinel error returned when a resource is not found.
var errNotFound = &linodego.Error{
	Code:    http.StatusNotFound,
	Message: http.StatusText(http.StatusNotFound),
}

// LinodeAPI is an in-memory implementation of the Linode API for tests.
type LinodeAPI struct {
	// share a single lock for access to all maps
	sync.RWMutex

	instances     map[int]linodego.Instance
	volumes       map[int]linodego.Volume
	nextVolumeID  int
	instanceDisks map[int]InstanceDisk
	regions       map[string]linodego.Region

	faultMu sync.Mutex
	faults  []FaultRule
}

// LinodeAPI implements the linodeclient.LinodeClient interface.
var _ linodeclient.LinodeClient = &LinodeAPI{}

type InstanceDisk struct {
	linodego.InstanceDisk
	InstanceID int
}

// MutableResource identifies the resources that can be changed through Mutate.
type MutableResource interface {
	linodego.Instance | linodego.Volume | InstanceDisk
}

func NewLinodeAPI() *LinodeAPI {
	return &LinodeAPI{
		instances:     make(map[int]linodego.Instance),
		volumes:       make(map[int]linodego.Volume),
		instanceDisks: make(map[int]InstanceDisk),
		regions:       make(map[string]linodego.Region),
	}
}

// Mutate atomically applies mut to an existing instance, volume, or instance disk.
// It returns a Linode API not-found error if the resource does not exist.
// The callback must not call methods on f or use the resource after it returns.
func (f *LinodeAPI) Mutate[T MutableResource](id int, mut func(*T)) error {
	if mut == nil {
		return fmt.Errorf("mutation callback must not be nil")
	}

	f.Lock()
	defer f.Unlock()

	switch mut := any(mut).(type) {
	case func(*linodego.Instance):
		return mutateResource(f.instances, id, mut, nil)
	case func(*linodego.Volume):
		return mutateResource(f.volumes, id, mut, cloneVolume)
	case func(*InstanceDisk):
		return mutateResource(f.instanceDisks, id, mut, nil)
	default:
		return fmt.Errorf("unsupported resource mutation type %T", mut)
	}
}

func mutateResource[T any](resources map[int]T, id int, mut func(*T), clone func(T) T) error {
	resource, ok := resources[id]
	if !ok {
		return errNotFound
	}
	if clone != nil {
		resource = clone(resource)
	}
	mut(&resource)
	if clone != nil {
		resource = clone(resource)
	}
	resources[id] = resource
	return nil
}

// ListInstances returns the stored instances; nested fields may share state with the fake.
// TODO: do we need this? unused
func (f *LinodeAPI) ListInstances(ctx context.Context, _ *linodego.ListOptions) ([]linodego.Instance, error) {
	return withFault(ctx, f, ListInstances, nil, nil, func() ([]linodego.Instance, error) {
		f.RLock()
		defer f.RUnlock()

		instances := make([]linodego.Instance, 0, len(f.instances))
		for _, instance := range f.instances {
			instances = append(instances, instance)
		}

		return instances, nil
	})
}

// ListVolumes returns deep clones of the stored volumes.
func (f *LinodeAPI) ListVolumes(ctx context.Context, _ *linodego.ListOptions) ([]linodego.Volume, error) {
	return withFault(ctx, f, ListVolumes, nil, nil, func() ([]linodego.Volume, error) {
		f.RLock()
		defer f.RUnlock()

		volumes := make([]linodego.Volume, 0, len(f.volumes))
		for _, volume := range f.volumes {
			volumes = append(volumes, cloneVolume(volume))
		}

		return volumes, nil
	})
}

func cloneVolume(volume linodego.Volume) linodego.Volume {
	volume.LinodeID = clonePointer(volume.LinodeID)
	volume.Tags = slices.Clone(volume.Tags)
	volume.Created = clonePointer(volume.Created)
	volume.Updated = clonePointer(volume.Updated)
	volume.Locks = slices.Clone(volume.Locks)
	return volume
}

func clonePointer[T any](value *T) *T {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

// ListInstanceVolumes returns deep clones of the volumes attached to the instance.
func (f *LinodeAPI) ListInstanceVolumes(ctx context.Context, id int, _ *linodego.ListOptions) ([]linodego.Volume, error) {
	return withFault(ctx, f, ListInstanceVolumes, &id, nil, func() ([]linodego.Volume, error) {
		f.RLock()
		defer f.RUnlock()

		volumes := make([]linodego.Volume, 0, len(f.volumes))
		for _, volume := range f.volumes {
			if ptr.Deref(volume.LinodeID, NonInstanceID) == id {
				volumes = append(volumes, cloneVolume(volume))
			}
		}

		return volumes, nil
	})
}

// ListInstanceDisks returns stored disks; nested fields may share state with the fake.
func (f *LinodeAPI) ListInstanceDisks(ctx context.Context, id int, _ *linodego.ListOptions) ([]linodego.InstanceDisk, error) {
	return withFault(ctx, f, ListInstanceDisks, &id, nil, func() ([]linodego.InstanceDisk, error) {
		f.RLock()
		defer f.RUnlock()

		disks := make([]linodego.InstanceDisk, 0, len(f.instanceDisks))
		for _, disk := range f.instanceDisks {
			if disk.InstanceID == id {
				disks = append(disks, disk.InstanceDisk)
			}
		}

		return disks, nil
	})
}

// GetRegion returns the stored region; nested fields may share state with the fake.
func (f *LinodeAPI) GetRegion(ctx context.Context, id string) (*linodego.Region, error) {
	return withFault(ctx, f, GetRegion, nil, &id, func() (*linodego.Region, error) {
		f.RLock()
		defer f.RUnlock()

		region, ok := f.regions[id]
		if !ok {
			return nil, errNotFound
		}

		return &region, nil
	})
}

// GetInstance returns a stored instance; nested fields may share state with the fake.
func (f *LinodeAPI) GetInstance(ctx context.Context, id int) (*linodego.Instance, error) {
	return withFault(ctx, f, GetInstance, &id, nil, func() (*linodego.Instance, error) {
		f.RLock()
		defer f.RUnlock()

		instance, ok := f.instances[id]
		if !ok {
			return nil, errNotFound
		}

		return &instance, nil
	})
}

// GetVolume returns a deep clone of the stored volume.
func (f *LinodeAPI) GetVolume(ctx context.Context, id int) (*linodego.Volume, error) {
	return withFault(ctx, f, GetVolume, &id, nil, func() (*linodego.Volume, error) {
		return f.getVolume(ctx, id)
	})
}

func (f *LinodeAPI) getVolume(_ context.Context, id int) (*linodego.Volume, error) {
	f.RLock()
	defer f.RUnlock()
	volume, ok := f.volumes[id]

	if !ok {
		return nil, errNotFound
	}

	volume = cloneVolume(volume)
	return &volume, nil
}

// CreateVolume creates a volume with the given options.
func (f *LinodeAPI) CreateVolume(ctx context.Context, opts linodego.VolumeCreateOptions) (*linodego.Volume, error) {
	return withFault(ctx, f, CreateVolume, nil, nil, func() (*linodego.Volume, error) {
		return f.createVolume(ctx, opts)
	})
}

func (f *LinodeAPI) createVolume(_ context.Context, opts linodego.VolumeCreateOptions) (*linodego.Volume, error) {
	// TODO: not all create options are handled; missing ConfigID and PersistAcrossBoots
	volume := linodego.Volume{
		Label:      opts.Label,
		Region:     opts.Region,
		Size:       opts.Size,
		Tags:       opts.Tags,
		Encryption: opts.Encryption,
	}

	if opts.LinodeID != NonInstanceID {
		volume.LinodeID = &opts.LinodeID
	}

	now := time.Now()
	volume.Created = &now

	f.Lock()
	for {
		f.nextVolumeID++
		if _, exists := f.volumes[f.nextVolumeID]; !exists {
			break
		}
	}
	volume.ID = f.nextVolumeID
	f.volumes[volume.ID] = cloneVolume(volume)
	f.Unlock()

	return &volume, nil
}

// CloneVolume creates a volume by cloning the specified volume.
func (f *LinodeAPI) CloneVolume(ctx context.Context, id int, opts linodego.VolumeCloneOptions) (*linodego.Volume, error) {
	return withFault(ctx, f, CloneVolume, &id, nil, func() (*linodego.Volume, error) {
		original, err := f.getVolume(ctx, id)
		if err != nil {
			return nil, err
		}

		return f.createVolume(ctx, linodego.VolumeCreateOptions{
			Label:      opts.Label,
			Region:     original.Region,
			LinodeID:   ptr.Deref(original.LinodeID, NonInstanceID),
			Size:       original.Size,
			Tags:       original.Tags,
			Encryption: original.Encryption,
		})
	})
}

// UpdateVolume updates the specified volume.
func (f *LinodeAPI) UpdateVolume(ctx context.Context, id int, opts linodego.VolumeUpdateOptions) (*linodego.Volume, error) {
	return withFault(ctx, f, UpdateVolume, &id, nil, func() (*linodego.Volume, error) {
		f.Lock()
		defer f.Unlock()

		volume, ok := f.volumes[id]
		if !ok {
			return nil, errNotFound
		}

		if opts.Label != "" {
			volume.Label = opts.Label
		}
		if opts.Tags != nil {
			volume.Tags = opts.Tags
		}

		now := time.Now()
		volume.Updated = &now

		f.volumes[id] = cloneVolume(volume)

		return &volume, nil
	})
}

// AttachVolume attaches the volume to an instance.
func (f *LinodeAPI) AttachVolume(ctx context.Context, id int, opts *linodego.VolumeAttachOptions) (*linodego.Volume, error) {
	return withFault(ctx, f, AttachVolume, &id, nil, func() (*linodego.Volume, error) {
		return f.assignVolume(id, &opts.LinodeID)
	})
}

// DetachVolume detaches the volume from its instance.
func (f *LinodeAPI) DetachVolume(ctx context.Context, id int) error {
	return withFaultError(ctx, f, DetachVolume, &id, func() error {
		_, err := f.assignVolume(id, nil)
		return err
	})
}

func (f *LinodeAPI) assignVolume(volumeID int, instanceID *int) (*linodego.Volume, error) {
	f.Lock()
	defer f.Unlock()

	volume, ok := f.volumes[volumeID]
	if !ok {
		return nil, errNotFound
	}

	volume.LinodeID = instanceID

	f.volumes[volumeID] = cloneVolume(volume)

	return &volume, nil
}

// WaitForVolumeLinodeID waits until the volume has the specified instance ID.
func (f *LinodeAPI) WaitForVolumeLinodeID(ctx context.Context, volumeID int, linodeID *int) (*linodego.Volume, error) {
	return withFault(ctx, f, WaitForVolumeLinodeID, &volumeID, nil, func() (*linodego.Volume, error) {
		return poll(
			ctx,
			func(ctx context.Context) (*linodego.Volume, bool, error) {
				volume, err := f.getVolume(ctx, volumeID)
				if err != nil {
					return nil, false, err
				}

				switch {
				case linodeID == nil && volume.LinodeID == nil:
					return volume, true, nil
				case linodeID == nil || volume.LinodeID == nil:
					// Continue polling.
				case *volume.LinodeID == *linodeID:
					return volume, true, nil
				}

				return volume, false, nil
			},
			func() error {
				return fmt.Errorf("error waiting for Volume %d to have Instance %v: %w", volumeID, linodeID, ctx.Err())
			},
		)
	})
}

// WaitForVolumeStatus waits until the volume reaches the specified status.
func (f *LinodeAPI) WaitForVolumeStatus(ctx context.Context, id int, status linodego.VolumeStatus) (*linodego.Volume, error) {
	return withFault(ctx, f, WaitForVolumeStatus, &id, nil, func() (*linodego.Volume, error) {
		return poll(
			ctx,
			func(ctx context.Context) (*linodego.Volume, bool, error) {
				volume, err := f.getVolume(ctx, id)
				if err != nil {
					return nil, false, err
				}

				return volume, volume.Status == status, nil
			},
			func() error {
				return fmt.Errorf("error waiting for Volume %d to have Status %s: %w", id, status, ctx.Err())
			},
		)
	})
}

// poll runs check on each tick until check reports done, returns an error, or ctx is canceled.
//
//nolint:ireturn // false positive: returning a generic concrete type, not an interface
func poll[T any](ctx context.Context, check func(context.Context) (T, bool, error), timeoutErr func() error) (T, error) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			result, done, err := check(ctx)
			if err != nil {
				return result, err
			}

			if done {
				return result, nil
			}
		case <-ctx.Done():
			var zero T
			return zero, timeoutErr()
		}
	}
}

// DeleteVolume deletes the stored volume.
func (f *LinodeAPI) DeleteVolume(ctx context.Context, id int) error {
	return withFaultError(ctx, f, DeleteVolume, &id, func() error {
		f.Lock()
		defer f.Unlock()

		if _, ok := f.volumes[id]; !ok {
			return errNotFound
		}

		delete(f.volumes, id)

		return nil
	})
}

// ResizeVolume resizes the stored volume.
func (f *LinodeAPI) ResizeVolume(ctx context.Context, id int, opts linodego.VolumeResizeOptions) error {
	return withFaultError(ctx, f, ResizeVolume, &id, func() error {
		f.Lock()
		defer f.Unlock()

		volume, ok := f.volumes[id]
		if !ok {
			return errNotFound
		}

		volume.Size = opts.Size

		now := time.Now()
		volume.Updated = &now

		f.volumes[id] = volume

		return nil
	})
}

// NewEventPoller returns an error because event pollers are not implemented.
func (f *LinodeAPI) NewEventPoller(ctx context.Context, _ any, _ linodego.EntityType, _ linodego.EventAction) (*linodego.EventPoller, error) {
	return withFault(ctx, f, NewEventPoller, nil, nil, func() (*linodego.EventPoller, error) {
		return nil, fmt.Errorf("event poller is not implemented by the fake Linode API")
	})
}
