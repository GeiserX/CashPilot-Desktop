package catalog

import "testing"

// THE RULE: a serial_devices entry may map only an exact /dev/ttyUSB<n> or
// /dev/ttyACM<n>, the same set the web worker allows; anything else is refused,
// and an entry without serial_devices maps nothing.
func TestOnlyAUSBSerialReceiverIsMapped(t *testing.T) {
	for path, want := range map[string]bool{
		"/dev/ttyUSB0": true, "/dev/ttyACM9": true,
		"/dev/ttyUSB10": false, "/dev/ttyS0": false, "/dev/sda": false, "": false,
		"/dev/ttyUSB0/../sda": false, " /dev/ttyUSB0": false, "dev/ttyACM0": false,
	} {
		if got := IsSerialDevice(path); got != want {
			t.Errorf("IsSerialDevice(%q) = %v, want %v", path, got, want)
		}
	}

	svc := Service{}
	svc.Docker.SerialDevices = true
	if dev, err := svc.SerialDevice(map[string]string{SerialDeviceKey: " /dev/ttyACM0 "}); err != nil || dev != "/dev/ttyACM0" {
		t.Fatalf("SerialDevice = %q, %v; want the trimmed receiver", dev, err)
	}
	if dev, err := svc.SerialDevice(map[string]string{}); err != nil || dev != "" {
		t.Fatalf("unset: SerialDevice = %q, %v; want nothing mapped and no error", dev, err)
	}
	if dev, err := svc.SerialDevice(map[string]string{SerialDeviceKey: "/dev/sda"}); err == nil || dev != "" {
		t.Fatalf("/dev/sda: SerialDevice = %q, %v; want a refusal", dev, err)
	}
	plain := Service{}
	if dev, err := plain.SerialDevice(map[string]string{SerialDeviceKey: "/dev/ttyUSB0"}); err != nil || dev != "" {
		t.Fatalf("CONTROL: no serial_devices: SerialDevice = %q, %v; want nothing", dev, err)
	}
}

// The shipped onocoy entry carries the three new fields and a default receiver
// the deploy and the compose export accept.
func TestTheShippedOnocoyEntryReadsItsReceiver(t *testing.T) {
	svc := mustGet(t, realCatalog(t), "onocoy")
	if !svc.Docker.SerialDevices {
		t.Fatal("onocoy lost serial_devices; its receiver would never be mapped")
	}
	if svc.Docker.Official == nil || *svc.Docker.Official {
		t.Fatalf("onocoy official = %v, want false (a community image)", svc.Docker.Official)
	}
	if svc.CampaignEnds == "" {
		t.Fatal("onocoy campaign_ends was not read")
	}
	def := ""
	for _, item := range svc.Docker.Env {
		if item.Key == SerialDeviceKey {
			def = item.Default
		}
	}
	if !IsSerialDevice(def) {
		t.Fatalf("onocoy SERIAL_DEVICE default %q is not a USB serial receiver", def)
	}
}
