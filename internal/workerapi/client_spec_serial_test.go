package workerapi

import (
	"reflect"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
)

func serialWorkerService() catalog.Service {
	svc := catalog.Service{Name: "onocoy", Slug: "onocoy"}
	svc.Docker.Image = "example/rtk:1@sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	svc.Docker.SerialDevices = true
	svc.Docker.Env = []catalog.EnvVar{
		{Key: catalog.SerialDeviceKey, Label: "GNSS Receiver Serial Device", Required: true, Default: "/dev/ttyACM0"},
		{Key: "ONOCOY_USERNAME", Label: "Mountpoint username", Required: true},
	}
	return svc
}

// THE RULE: a serial_devices deploy to a remote worker carries the exact USB
// receiver in spec.Devices as <dev>:<dev>:rw, never privileged, and refuses any
// non-serial path; a plain service maps nothing even if SERIAL_DEVICE is set.
func TestBuildDeploySpecMapsSerialReceiver(t *testing.T) {
	svc := serialWorkerService()
	spec, err := BuildDeploySpec(svc, SpecInput{
		Typed: map[string]string{
			catalog.SerialDeviceKey: " /dev/ttyUSB1 ",
			"ONOCOY_USERNAME":       "station",
		},
	})
	if err != nil {
		t.Fatalf("BuildDeploySpec: %v", err)
	}
	want := []string{"/dev/ttyUSB1:/dev/ttyUSB1:rw"}
	if !reflect.DeepEqual(spec.Devices, want) {
		t.Fatalf("devices = %q, want %q", spec.Devices, want)
	}
	if spec.Privileged {
		t.Fatal("a serial receiver deploy must never set Privileged")
	}

	// Default receiver is used when SERIAL_DEVICE is left blank.
	spec, err = BuildDeploySpec(svc, SpecInput{
		Typed: map[string]string{"ONOCOY_USERNAME": "station"},
	})
	if err != nil {
		t.Fatalf("BuildDeploySpec default: %v", err)
	}
	if want := []string{"/dev/ttyACM0:/dev/ttyACM0:rw"}; !reflect.DeepEqual(spec.Devices, want) {
		t.Fatalf("default devices = %q, want %q", spec.Devices, want)
	}

	// Any non-serial path is refused even if the entry forgot a pattern.
	for _, bad := range []string{"/dev/sda", "/dev/ttyUSB10", "/dev/ttyS0", "/dev/ttyUSB0/../sda"} {
		if _, err := BuildDeploySpec(svc, SpecInput{
			Typed: map[string]string{catalog.SerialDeviceKey: bad, "ONOCOY_USERNAME": "station"},
		}); err == nil {
			t.Errorf("SERIAL_DEVICE=%q was accepted; want refusal", bad)
		}
	}

	// CONTROL: a service without serial_devices maps nothing even if it has a SERIAL_DEVICE env var.
	plain := serialWorkerService()
	plain.Docker.SerialDevices = false
	spec, err = BuildDeploySpec(plain, SpecInput{
		Typed: map[string]string{catalog.SerialDeviceKey: "/dev/ttyUSB0", "ONOCOY_USERNAME": "station"},
	})
	if err != nil {
		t.Fatalf("CONTROL plain BuildDeploySpec: %v", err)
	}
	if len(spec.Devices) != 0 {
		t.Fatalf("CONTROL plain devices = %q, want none", spec.Devices)
	}
}
