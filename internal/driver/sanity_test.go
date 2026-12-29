//go:build csisanity

package driver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/kubernetes-csi/csi-test/v5/pkg/sanity"
	"github.com/linode/ci-common/testing/fakes/fakelinode"
	linodego "github.com/linode/linodego/v3"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"golang.org/x/sys/unix"
	"google.golang.org/grpc"
	"k8s.io/mount-utils"

	"github.com/linode/linode-blockstorage-csi-driver/mocks"
	devicemanager "github.com/linode/linode-blockstorage-csi-driver/pkg/device-manager"
	linodeclient "github.com/linode/linode-blockstorage-csi-driver/pkg/linode-client"
	mountmanager "github.com/linode/linode-blockstorage-csi-driver/pkg/mount-manager"
)

func TestCSISanity(t *testing.T) {
	api := fakelinode.NewAPI()
	region, err := api.Inject(linodego.Region{Status: "ok", Capabilities: []string{string(linodego.CapabilityLinodes), string(linodego.CapabilityBlockStorageEncryption)}})
	if err != nil {
		t.Fatal(err)
	}
	instance, err := api.Inject(linodego.Instance{Label: "sanity-node", Region: region.ID, Specs: &linodego.InstanceSpec{Memory: 4096}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = api.Inject(linodego.InstanceConfig{Label: "sanity"}, fakelinode.WithInstance(instance.ID)); err != nil {
		t.Fatal(err)
	}
	fake := httptest.NewServer(api.NewHandler())
	t.Cleanup(fake.Close)
	client, err := linodeclient.NewLinodeClient("fake", "csi-sanity", fake.URL+"/v4")
	if err != nil {
		t.Fatal(err)
	}
	client.SetPollDelay(10 * time.Millisecond)
	ctrl := gomock.NewController(t)
	crypt := mocks.NewMockCryptSetupClient(ctrl)
	crypt.EXPECT().InitByName(gomock.Any()).Return(nil, errors.New("device not active")).AnyTimes()
	devices := &sanityDevices{api: api, instanceID: instance.ID}
	fakeMounter := mount.NewFakeMounter(nil)

	// The node stats handler uses a package-level function. Tie stats to the
	// simulated mount table and restore the previous function after the suite.
	originalStatfs := unixStatfs
	unixStatfs = func(path string, stat *unix.Statfs_t) error {
		notMounted, err := fakeMounter.IsLikelyNotMountPoint(path)
		if err != nil || notMounted {
			return unix.ENOENT
		}
		stat.Bsize = 4096
		stat.Blocks = 1024
		stat.Bfree = 512
		stat.Bavail = 512
		stat.Files = 1024
		stat.Ffree = 512
		return nil
	}
	t.Cleanup(func() { unixStatfs = originalStatfs })

	fs := &sanityFilesystem{devices: devices, mounter: fakeMounter, sizes: make(map[string]int)}
	mounter := &mountmanager.SafeFormatAndMount{SafeFormatAndMount: &mount.SafeFormatAndMount{Interface: fakeMounter, Exec: mocks.NewMockExecutor(ctrl)}, Formater: fs}
	metadata := Metadata{ID: instance.ID, Label: instance.Label, Region: region.ID, Memory: 4 << 30}
	d := GetLinodeDriver(t.Context())

	// The fake API is isolated per run. Prefix filtering is unnecessary and the
	// fake does not currently implement the driver's label substring filter.
	if err := d.SetupLinodeDriver(t.Context(), client, mounter, devices, fs, metadata, Name, "sanity", "san-", false, Encryption{CryptSetup: crypt}, "false", "", "false", ""); err != nil {
		t.Fatal(err)
	}

	d.ready = true
	socket := filepath.Join(t.TempDir(), "csi.sock")
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	csi.RegisterIdentityServer(server, d.ids)
	csi.RegisterControllerServer(server, d.cs)
	csi.RegisterNodeServer(server, d.ns)
	go func() { _ = server.Serve(lis) }()
	t.Cleanup(server.Stop)
	config := sanity.NewTestConfig()
	config.Address = "unix://" + socket
	config.TargetPath = filepath.Join(t.TempDir(), "target")
	config.StagingPath = filepath.Join(t.TempDir(), "staging")
	config.IdempotentCount = 2
	sc := sanity.GinkgoTest(&config)
	gomega.RegisterFailHandler(ginkgo.Fail)
	suite, reporter := ginkgo.GinkgoConfiguration()

	// Keep these skips aligned with tests/csi-sanity/run-tests.sh; see that script for details.
	suite.SkipStrings = []string{"WithCapacity|should fail when the volume source volume is not found|should fail when the volume is already published but is incompatible"}
	ginkgo.RunSpecs(t, "CSI Driver Test Suite", suite, reporter)
	sc.Finalize()
}

func TestSanityFilesystem(t *testing.T) {
	api := fakelinode.NewAPI()
	instance, err := api.Inject(linodego.Instance{Label: "sanity-node"})
	if err != nil {
		t.Fatal(err)
	}
	path := "/dev/disk/by-id/scsi-0Linode_Volume_sanity-volume"
	volume, err := api.Inject(linodego.Volume{Label: "sanity-volume", FilesystemPath: path, Size: 10, LinodeID: &instance.ID})
	if err != nil {
		t.Fatal(err)
	}
	devices := &sanityDevices{api: api, instanceID: instance.ID}
	mounter := mount.NewFakeMounter(nil)
	fs := &sanityFilesystem{devices: devices, mounter: mounter, sizes: make(map[string]int)}
	target := t.TempDir()
	if err := fs.FormatAndMount(path, target, "ext4", nil); err != nil {
		t.Fatal(err)
	}
	if notMounted, err := mounter.IsLikelyNotMountPoint(target); err != nil || notMounted {
		t.Fatalf("fake mount missing: notMounted=%t err=%v", notMounted, err)
	}
	if need, err := fs.NeedResize(path, target); err != nil || need {
		t.Fatalf("new filesystem should match volume size: need=%t err=%v", need, err)
	}
	if _, err := api.Mutate(volume.ID, func(v *linodego.Volume) { v.Size = 20 }); err != nil {
		t.Fatal(err)
	}
	if need, err := fs.NeedResize(path, target); err != nil || !need {
		t.Fatalf("expanded volume should need resize: need=%t err=%v", need, err)
	}
	if resized, err := fs.Resize(path, target); err != nil || !resized {
		t.Fatalf("fake resize failed: resized=%t err=%v", resized, err)
	}
	if need, err := fs.NeedResize(path, target); err != nil || need {
		t.Fatalf("resized filesystem should match volume size: need=%t err=%v", need, err)
	}
	if _, err := api.Mutate(volume.ID, func(v *linodego.Volume) { v.LinodeID = nil }); err != nil {
		t.Fatal(err)
	}
	if found, err := devices.VerifyDevicePath([]string{path}); err != nil || found != "" {
		t.Fatalf("detached device should not be available: found=%q err=%v", found, err)
	}
}

// sanityDevices resolves only volumes attached to the fake node. The paths are
// identifiers for the test; no device nodes are created or opened.
type sanityDevices struct {
	api        *fakelinode.API
	instanceID int
}

// sanityDevices implements the devicemanager.DeviceUtils interface.
var _ devicemanager.DeviceUtils = &sanityDevices{}

func (d *sanityDevices) GetDiskByIdPaths(name, partition string) []string {
	path := "/dev/disk/by-id/scsi-0Linode_Volume_" + name
	if partition != "" {
		path += "-part" + partition
	}
	return []string{path}
}

var errVolumeNotMatched = errors.New("volume not matched")

func (d *sanityDevices) VerifyDevicePath(paths []string) (string, error) {
	for _, path := range paths {
		volume, err := d.volume(path)
		if err != nil && !errors.Is(err, errVolumeNotMatched) {
			return "", err
		}
		if volume != nil {
			return path, nil
		}
	}
	return "", nil
}

func (d *sanityDevices) volume(path string) (*linodego.Volume, error) {
	volumes, err := d.api.ListInstanceVolumes(context.Background(), d.instanceID, nil)
	if err != nil {
		return nil, err
	}
	for i := range volumes {
		if path == volumes[i].FilesystemPath || strings.HasPrefix(path, volumes[i].FilesystemPath+"-part") {
			return &volumes[i], nil
		}
	}
	return nil, errVolumeNotMatched
}

// sanityFilesystem tracks the simulated filesystem size alongside the fake
// mount table. It never formats or resizes a host device.
type sanityFilesystem struct {
	devices *sanityDevices
	mounter *mount.FakeMounter
	mu      sync.Mutex
	sizes   map[string]int
}

// sanityFilesystem implements the mountmanager.Formater and mountmanager.ResizeFSer interfaces.
var _ interface {
	mountmanager.Formater
	mountmanager.ResizeFSer
} = &sanityFilesystem{}

func (f *sanityFilesystem) FormatAndMount(source, target, fsType string, options []string) error {
	volume, err := f.devices.volume(source)
	if err != nil {
		return err
	}
	if volume == nil {
		return fmt.Errorf("fake device %q is not attached", source)
	}
	f.mu.Lock()
	if _, exists := f.sizes[source]; !exists {
		f.sizes[source] = volume.Size
	}
	f.mu.Unlock()
	return f.mounter.Mount(source, target, fsType, options)
}

func (f *sanityFilesystem) Resize(devicePath, _ string) (bool, error) {
	volume, err := f.devices.volume(devicePath)
	if err != nil {
		return false, err
	}
	if volume == nil {
		return false, fmt.Errorf("fake device %q is not attached", devicePath)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	changed := f.sizes[devicePath] < volume.Size
	f.sizes[devicePath] = volume.Size
	return changed, nil
}

func (f *sanityFilesystem) NeedResize(devicePath, _ string) (bool, error) {
	volume, err := f.devices.volume(devicePath)
	if err != nil {
		return false, err
	}
	if volume == nil {
		return false, fmt.Errorf("fake device %q is not attached", devicePath)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sizes[devicePath] < volume.Size, nil
}
