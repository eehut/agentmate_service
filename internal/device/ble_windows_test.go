package device

import (
	"testing"
	"unsafe"

	adv "github.com/saltosystems/winrt-go/windows/devices/bluetooth/advertisement"
	"github.com/saltosystems/winrt-go/windows/storage/streams"
)

// Exercise the actual WinRT vector, IBuffer and manufacturer-data projections
// without requiring a Bluetooth adapter, starting a scan or contacting a device.
func TestWindowsBLEAdvertisement(t *testing.T) {
	if err := enterWinRT(); err != nil {
		t.Fatal(err)
	}
	defer leaveWinRT()
	packet, err := adv.NewBluetoothLEAdvertisement()
	if err != nil {
		t.Fatal(err)
	}
	defer packet.Release()
	if winHasService(packet) || winManufacturer(packet).DeviceIDHint != "" {
		t.Fatal("empty advertisement matched")
	}
	writer, err := streams.NewDataWriter()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Release()
	defer writer.Close()
	data := []byte{'A', 'M', 2, 3, 1, 2, 3, 4, 5, 6}
	if err := writer.WriteBytes(uint32(len(data)), data); err != nil {
		t.Fatal(err)
	}
	buf, err := writer.DetachBuffer()
	if err != nil {
		t.Fatal(err)
	}
	defer buf.Release()
	m, err := adv.BluetoothLEManufacturerDataCreate(0xffff, buf)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Release()
	list, err := packet.GetManufacturerData()
	if err != nil {
		t.Fatal(err)
	}
	defer list.Release()
	if err := list.Append(unsafe.Pointer(m)); err != nil {
		t.Fatal(err)
	}
	ad := winManufacturer(packet)
	if ad.DeviceIDHint != "010203040506" || !ad.PairedFlag || !ad.PairingWindowOpen || ad.FactoryMode {
		t.Fatalf("manufacturer data: %+v", ad)
	}
}
