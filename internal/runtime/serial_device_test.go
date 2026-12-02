package runtime

import (
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
)

func serialService() catalog.Service {
	svc := catalog.Service{Name: "onocoy", Slug: "onocoy"}
	svc.Docker.SerialDevices = true
	svc.Docker.Env = []catalog.EnvVar{{Key: catalog.SerialDeviceKey, Default: "/dev/ttyACM0"}}
	return svc
}

// THE RULE: a serial_devices entry gets the one USB receiver SERIAL_DEVICE names,
// read and write at the same path, and nothing else; a second copy gets none.
func TestASerialEntryGetsItsReceiverOnce(t *testing.T) {
	svc := serialService()
	host := &container.HostConfig{}
	if err := applySerialDevice(host, svc, map[string]string{"SERIAL_DEVICE": " /dev/ttyUSB1 "}, 1); err != nil {
		t.Fatalf("applySerialDevice: %v", err)
	}
	got := host.Resources.Devices
	if len(got) != 1 || got[0].PathOnHost != "/dev/ttyUSB1" || got[0].PathInContainer != "/dev/ttyUSB1" || got[0].CgroupPermissions != "rw" {
		t.Fatalf("devices = %+v, want /dev/ttyUSB1 rw on both sides", got)
	}
	if host.Privileged {
		t.Fatal("a serial receiver must never make the container privileged")
	}
	if err := applySerialDevice(&container.HostConfig{}, svc, map[string]string{"SERIAL_DEVICE": "/dev/ttyACM0"}, 2); err == nil || !strings.Contains(err.Error(), "onocoy") {
		t.Fatalf("second copy: err = %v, want a refusal naming the service", err)
	}
	for _, bad := range []string{"/dev/sda", "/dev/ttyUSB10", "/dev/ttyS0", "/dev/ttyUSB0/../sda"} {
		host := &container.HostConfig{}
		if err := applySerialDevice(host, svc, map[string]string{"SERIAL_DEVICE": bad}, 1); err == nil || len(host.Resources.Devices) != 0 {
			t.Errorf("%s: err = %v, devices = %+v; want a refusal and no mapping", bad, err, host.Resources.Devices)
		}
	}
	// CONTROL: an entry without serial_devices maps nothing, whatever the setting says.
	plain := catalog.Service{Name: "plain"}
	host = &container.HostConfig{}
	if err := applySerialDevice(host, plain, map[string]string{"SERIAL_DEVICE": "/dev/ttyUSB0"}, 1); err != nil || len(host.Resources.Devices) != 0 {
		t.Fatalf("plain entry: err = %v, devices = %+v", err, host.Resources.Devices)
	}
}

// The receiver the deploy mapped is the catalog's, so it is not drift; any other
// extra device still is.
func TestTheMappedReceiverIsNotDrift(t *testing.T) {
	svc := serialService()
	shape := deployedShape(t, svc, nil)
	shape.Devices = append(shape.Devices, "/dev/ttyACM0")
	if found := ShapeDrift(svc, shape, ""); len(found) != 0 {
		t.Fatalf("the mapped receiver drifts: %q", found)
	}
	shape.Devices = append(shape.Devices, "/dev/kvm")
	if found := ShapeDrift(svc, shape, ""); len(found) == 0 {
		t.Fatal("CONTROL: an extra /dev/kvm is not reported")
	}
}

// Flipping serial_devices changes the shape fingerprint so an ignored drift
// entry re-surfaces when the catalog changes its receiver rule.
func TestShapeFingerprintTracksSerialDevices(t *testing.T) {
	withSerial := serialService()
	withoutSerial := serialService()
	withoutSerial.Docker.SerialDevices = false
	if ShapeFingerprint(withSerial) == ShapeFingerprint(withoutSerial) {
		t.Fatal("ShapeFingerprint ignored docker.serial_devices")
	}
}
