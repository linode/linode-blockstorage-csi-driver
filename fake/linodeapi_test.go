package fake

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/linode/linodego/v2"
	"github.com/stretchr/testify/require"
	"k8s.io/utils/ptr"
)

func testInstance() linodego.Instance {
	now := time.Unix(100, 0)
	return linodego.Instance{
		ID:             42,
		Created:        &now,
		Updated:        &now,
		Alerts:         &linodego.InstanceAlert{CPU: 1},
		Backups:        &linodego.InstanceBackup{LastSuccessful: &now},
		IPv4:           []net.IP{{1, 2, 3, 4}},
		Specs:          &linodego.InstanceSpec{Memory: 1},
		Tags:           []string{"tag"},
		PlacementGroup: &linodego.InstancePlacementGroup{MigratingTo: ptr.To(3)},
		Capabilities:   []string{"capability"},
		Locks:          []linodego.LockType{"lock"},
	}
}

func testVolume() linodego.Volume {
	now := time.Unix(100, 0)
	return linodego.Volume{
		ID:       42,
		LinodeID: ptr.To(3),
		Tags:     []string{"tag"},
		Created:  &now,
		Updated:  &now,
		Locks:    []linodego.LockType{"lock"},
	}
}

func TestMutate(t *testing.T) {
	t.Parallel()

	api := NewLinodeAPI()
	api.instances[42] = linodego.Instance{ID: 42, Status: linodego.InstanceBooting}
	api.volumes[42] = testVolume()
	api.instanceDisks[42] = InstanceDisk{
		ID:         42,
		Status:     linodego.DiskNotReady,
		InstanceID: 3,
	}

	require.NoError(t, api.Mutate(42, func(instance *linodego.Instance) {
		instance.Status = linodego.InstanceRunning
	}))
	require.NoError(t, api.Mutate(42, func(volume *linodego.Volume) {
		volume.Status = linodego.VolumeActive
		volume.Tags[0] = "changed"
	}))
	require.NoError(t, api.Mutate(42, func(disk *InstanceDisk) {
		disk.InstanceID = 5
		disk.Status = linodego.DiskReady
	}))

	instance, err := api.GetInstance(t.Context(), 42)
	require.NoError(t, err)
	require.Equal(t, linodego.InstanceRunning, instance.Status)
	volume, err := api.GetVolume(t.Context(), 42)
	require.NoError(t, err)
	require.Equal(t, linodego.VolumeActive, volume.Status)
	require.Equal(t, []string{"changed"}, volume.Tags)
	disks, err := api.ListInstanceDisks(t.Context(), 3, nil)
	require.NoError(t, err)
	require.Empty(t, disks)
	disks, err = api.ListInstanceDisks(t.Context(), 5, nil)
	require.NoError(t, err)
	require.Len(t, disks, 1)
	require.Equal(t, linodego.DiskReady, disks[0].Status)
}

func TestMutateMissingAndNilCallback(t *testing.T) {
	t.Parallel()

	api := NewLinodeAPI()
	called := false
	for _, err := range []error{
		api.Mutate(42, func(*linodego.Instance) { called = true }),
		api.Mutate(42, func(*linodego.Volume) { called = true }),
		api.Mutate(42, func(*InstanceDisk) { called = true }),
	} {
		var apiErr *linodego.Error
		require.ErrorAs(t, err, &apiErr)
		require.Equal(t, http.StatusNotFound, apiErr.Code)
	}
	require.False(t, called)
	require.Error(t, api.Mutate[linodego.Volume](42, nil))
}

func TestMutateVolumeCopiesCallbackData(t *testing.T) {
	t.Parallel()

	api := NewLinodeAPI()
	api.volumes[42] = testVolume()
	tags := []string{"updated"}
	require.NoError(t, api.Mutate(42, func(volume *linodego.Volume) {
		volume.Tags = tags
	}))
	tags[0] = "changed"
	got, err := api.GetVolume(context.Background(), 42)
	require.NoError(t, err)
	require.Equal(t, []string{"updated"}, got.Tags)
}

func TestConcurrentMutateVolume(t *testing.T) {
	t.Parallel()

	const workers = 10
	const iterations = 100
	api := NewLinodeAPI()
	created, err := api.CreateVolume(t.Context(), linodego.VolumeCreateOptions{})
	require.NoError(t, err)
	results := make(chan error, workers)
	for range workers {
		go func() {
			for range iterations {
				if err := api.Mutate(created.ID, func(volume *linodego.Volume) {
					volume.Size++
				}); err != nil {
					results <- err
					return
				}
			}
			results <- nil
		}()
	}
	for range workers {
		require.NoError(t, <-results)
	}
	volume, err := api.GetVolume(t.Context(), created.ID)
	require.NoError(t, err)
	require.Equal(t, workers*iterations, volume.Size)
}

func TestResourceReadOwnership(t *testing.T) {
	t.Parallel()

	t.Run("instance can mutate", func(t *testing.T) {
		t.Parallel()

		api := NewLinodeAPI()
		api.instances[42] = testInstance()
		mutate := func(instance *linodego.Instance) {
			*instance.Created = time.Time{}
			*instance.Updated = time.Time{}
			instance.Alerts.CPU++
			*instance.Backups.LastSuccessful = time.Time{}
			instance.IPv4[0][0]++
			instance.Specs.Memory++
			instance.Tags[0] = "changed"
			*instance.PlacementGroup.MigratingTo = 4
			instance.Capabilities[0] = "changed"
			instance.Locks[0] = "changed"
		}

		instance, err := api.GetInstance(t.Context(), 42)
		require.NoError(t, err)
		mutate(instance)
		require.NotEqual(t, testInstance(), api.instances[42])

		instances, err := api.ListInstances(t.Context(), nil)
		require.NoError(t, err)
		require.Len(t, instances, 1)
		mutate(&instances[0])
		require.NotEqual(t, testInstance(), api.instances[42])
	})

	t.Run("disk", func(t *testing.T) {
		t.Parallel()

		api := NewLinodeAPI()
		now := time.Unix(100, 0)
		api.instanceDisks[42] = InstanceDisk{
			InstanceID:   3,
			InstanceDisk: linodego.InstanceDisk{ID: 42, Created: &now, Updated: &now},
		}
		disks, err := api.ListInstanceDisks(t.Context(), 3, nil)
		require.NoError(t, err)
		require.Len(t, disks, 1)
		*disks[0].Created = time.Time{}
		*disks[0].Updated = time.Time{}
		require.NotEqual(t, time.Unix(100, 0), *api.instanceDisks[42].Created)
		require.NotEqual(t, time.Unix(100, 0), *api.instanceDisks[42].Updated)
	})

	t.Run("region", func(t *testing.T) {
		t.Parallel()

		api := NewLinodeAPI()
		api.regions["region"] = linodego.Region{
			Capabilities:         []string{"capability"},
			Monitors:             linodego.RegionMonitors{Alerts: []string{"alert"}, Metrics: []string{"metric"}},
			PlacementGroupLimits: &linodego.RegionPlacementGroupLimits{MaximumPGsPerCustomer: 1},
		}
		region, err := api.GetRegion(t.Context(), "region")
		require.NoError(t, err)
		region.Capabilities[0] = "changed"
		region.Monitors.Alerts[0] = "changed"
		region.Monitors.Metrics[0] = "changed"
		region.PlacementGroupLimits.MaximumPGsPerCustomer++
		require.NotEqual(t, linodego.Region{
			Capabilities:         []string{"capability"},
			Monitors:             linodego.RegionMonitors{Alerts: []string{"alert"}, Metrics: []string{"metric"}},
			PlacementGroupLimits: &linodego.RegionPlacementGroupLimits{MaximumPGsPerCustomer: 1},
		}, api.regions["region"])
	})

	t.Run("volume cannot mutate", func(t *testing.T) {
		t.Parallel()

		api := NewLinodeAPI()
		api.volumes[42] = testVolume()
		mutate := func(volume *linodego.Volume) {
			*volume.LinodeID = 4
			volume.Tags[0] = "changed"
			*volume.Created = time.Time{}
			*volume.Updated = time.Time{}
			volume.Locks[0] = "changed"
		}

		volume, err := api.GetVolume(t.Context(), 42)
		require.NoError(t, err)
		mutate(volume)
		require.Equal(t, testVolume(), api.volumes[42])

		volumes, err := api.ListVolumes(t.Context(), nil)
		require.NoError(t, err)
		require.Len(t, volumes, 1)
		mutate(&volumes[0])
		require.Equal(t, testVolume(), api.volumes[42])

		volumes, err = api.ListInstanceVolumes(t.Context(), 3, nil)
		require.NoError(t, err)
		require.Len(t, volumes, 1)
		mutate(&volumes[0])
		require.Equal(t, testVolume(), api.volumes[42])
	})
}

func TestVolumeWriteOwnership(t *testing.T) {
	t.Parallel()

	api := NewLinodeAPI()
	tags := []string{"created"}
	created, err := api.CreateVolume(t.Context(), linodego.VolumeCreateOptions{LinodeID: 3, Tags: tags})
	require.NoError(t, err)
	tags[0] = "input changed"
	created.Tags[0] = "response changed"
	*created.LinodeID = 4
	*created.Created = time.Time{}

	volume, err := api.GetVolume(t.Context(), created.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"created"}, volume.Tags)
	require.Equal(t, 3, *volume.LinodeID)
	require.False(t, volume.Created.IsZero())

	tags = []string{"updated"}
	updated, err := api.UpdateVolume(t.Context(), created.ID, linodego.VolumeUpdateOptions{Tags: tags})
	require.NoError(t, err)
	tags[0] = "input changed"
	updated.Tags[0] = "response changed"
	*updated.Updated = time.Time{}

	volume, err = api.GetVolume(t.Context(), created.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"updated"}, volume.Tags)
	require.False(t, volume.Updated.IsZero())

	cloned, err := api.CloneVolume(t.Context(), created.ID, linodego.VolumeCloneOptions{Label: "clone"})
	require.NoError(t, err)
	cloned.Tags[0] = "clone changed"
	volume, err = api.GetVolume(t.Context(), cloned.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"updated"}, volume.Tags)
	volume, err = api.GetVolume(t.Context(), created.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"updated"}, volume.Tags)

	opts := &linodego.VolumeAttachOptions{LinodeID: 5}
	attached, err := api.AttachVolume(t.Context(), created.ID, opts)
	require.NoError(t, err)
	opts.LinodeID = 6
	*attached.LinodeID = 7

	volume, err = api.GetVolume(t.Context(), created.ID)
	require.NoError(t, err)
	require.Equal(t, 5, *volume.LinodeID)
}

func TestReturnedVolumeDoesNotShareConcurrentState(t *testing.T) {
	t.Parallel()

	api := NewLinodeAPI()
	created, err := api.CreateVolume(t.Context(), linodego.VolumeCreateOptions{Tags: []string{"original"}})
	require.NoError(t, err)

	var wg sync.WaitGroup
	wg.Go(func() {
		for range 1000 {
			created.Tags[0] = "changed"
		}
	})
	for range 1000 {
		volume, err := api.GetVolume(t.Context(), created.ID)
		require.NoError(t, err)
		require.Equal(t, "original", volume.Tags[0])
	}
	wg.Wait()
}

func TestVolumeIDAllocation(t *testing.T) {
	t.Parallel()

	api := NewLinodeAPI()
	api.volumes[2] = linodego.Volume{ID: 2, Label: "existing"}

	first, err := api.CreateVolume(t.Context(), linodego.VolumeCreateOptions{Label: "first"})
	require.NoError(t, err)
	second, err := api.CreateVolume(t.Context(), linodego.VolumeCreateOptions{Label: "second"})
	require.NoError(t, err)
	require.NotEqual(t, first.ID, second.ID)
	require.NotEqual(t, 2, first.ID)
	require.NotEqual(t, 2, second.ID)
	require.NoError(t, api.DeleteVolume(t.Context(), first.ID))

	third, err := api.CreateVolume(t.Context(), linodego.VolumeCreateOptions{Label: "third"})
	require.NoError(t, err)
	require.Greater(t, third.ID, second.ID)
	existing, err := api.GetVolume(t.Context(), 2)
	require.NoError(t, err)
	require.Equal(t, "existing", existing.Label)
	preserved, err := api.GetVolume(t.Context(), second.ID)
	require.NoError(t, err)
	require.Equal(t, "second", preserved.Label)
}

func TestConcurrentVolumeCreates(t *testing.T) {
	const count = 100
	t.Parallel()
	api := NewLinodeAPI()
	type result struct {
		volume *linodego.Volume
		err    error
	}
	results := make(chan result, count)
	start := make(chan struct{})
	for i := range count {
		go func() {
			<-start
			volume, err := api.CreateVolume(t.Context(), linodego.VolumeCreateOptions{Label: fmt.Sprint(i)})
			results <- result{volume, err}
		}()
	}
	close(start)

	ids := make(map[int]bool, count)
	for range count {
		result := <-results
		require.NoError(t, result.err)
		require.False(t, ids[result.volume.ID], "duplicate ID %d", result.volume.ID)
		ids[result.volume.ID] = true
		stored, err := api.GetVolume(t.Context(), result.volume.ID)
		require.NoError(t, err)
		require.Equal(t, result.volume.Label, stored.Label)
	}
	volumes, err := api.ListVolumes(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, volumes, count)
}

func TestConcurrentVolumeUpdates(t *testing.T) {
	t.Parallel()

	api := NewLinodeAPI()
	for i := range 100 {
		volume, err := api.CreateVolume(t.Context(), linodego.VolumeCreateOptions{})
		require.NoError(t, err)
		start := make(chan struct{})
		results := make(chan error, 3)
		go func() {
			<-start
			_, err := api.UpdateVolume(t.Context(), volume.ID, linodego.VolumeUpdateOptions{Label: "updated"})
			results <- err
		}()
		go func() {
			<-start
			results <- api.ResizeVolume(t.Context(), volume.ID, linodego.VolumeResizeOptions{Size: i + 10})
		}()
		go func() {
			<-start
			_, err := api.AttachVolume(t.Context(), volume.ID, &linodego.VolumeAttachOptions{LinodeID: 42})
			results <- err
		}()
		close(start)
		for range 3 {
			require.NoError(t, <-results)
		}

		got, err := api.GetVolume(t.Context(), volume.ID)
		require.NoError(t, err)
		require.Equal(t, "updated", got.Label)
		require.Equal(t, i+10, got.Size)
		require.Equal(t, 42, ptr.Deref(got.LinodeID, NonInstanceID))
	}
}

func TestConcurrentVolumeUpdateAndDelete(t *testing.T) {
	t.Parallel()

	api := NewLinodeAPI()
	for range 100 {
		volume, err := api.CreateVolume(t.Context(), linodego.VolumeCreateOptions{})
		require.NoError(t, err)
		start := make(chan struct{})
		results := make(chan error, 3)
		go func() {
			<-start
			_, err := api.UpdateVolume(t.Context(), volume.ID, linodego.VolumeUpdateOptions{Label: "updated"})
			results <- err
		}()
		go func() {
			<-start
			results <- api.ResizeVolume(t.Context(), volume.ID, linodego.VolumeResizeOptions{Size: 20})
		}()
		go func() {
			<-start
			_, err := api.AttachVolume(t.Context(), volume.ID, &linodego.VolumeAttachOptions{LinodeID: 42})
			results <- err
		}()
		close(start)
		require.NoError(t, api.DeleteVolume(t.Context(), volume.ID))
		for range 3 {
			if err := <-results; err != nil {
				var apiErr *linodego.Error
				require.ErrorAs(t, err, &apiErr)
				require.Equal(t, http.StatusNotFound, apiErr.Code)
			}
		}

		_, err = api.GetVolume(t.Context(), volume.ID)
		var apiErr *linodego.Error
		require.ErrorAs(t, err, &apiErr)
		require.Equal(t, http.StatusNotFound, apiErr.Code)
	}
}

func TestMissingVolumeMutations(t *testing.T) {
	t.Parallel()
	api := NewLinodeAPI()
	_, updateErr := api.UpdateVolume(t.Context(), 42, linodego.VolumeUpdateOptions{Label: "updated"})
	_, attachErr := api.AttachVolume(t.Context(), 42, &linodego.VolumeAttachOptions{LinodeID: 1})
	for _, err := range []error{
		updateErr,
		attachErr,
		api.DetachVolume(t.Context(), 42),
		api.ResizeVolume(t.Context(), 42, linodego.VolumeResizeOptions{Size: 20}),
		api.DeleteVolume(t.Context(), 42),
	} {
		var apiErr *linodego.Error
		require.ErrorAs(t, err, &apiErr)
		require.Equal(t, http.StatusNotFound, apiErr.Code)
	}
}
