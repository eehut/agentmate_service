package device

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/saltosystems/winrt-go"
	bt "github.com/saltosystems/winrt-go/windows/devices/bluetooth"
	adv "github.com/saltosystems/winrt-go/windows/devices/bluetooth/advertisement"
	gatt "github.com/saltosystems/winrt-go/windows/devices/bluetooth/genericattributeprofile"
	"github.com/saltosystems/winrt-go/windows/foundation"
	"github.com/saltosystems/winrt-go/windows/foundation/collections"
	"github.com/saltosystems/winrt-go/windows/storage/streams"
	"golang.org/x/sys/windows"
)

type windowsRadio struct{}

func NewSystemBLECentral(logger *slog.Logger) BLECentral {
	// The generated GATT bindings require Windows 10 interfaces.
	if windows.RtlGetVersion().BuildNumber < 16299 {
		return unsupportedBLECentral{}
	}
	return newNativeBLECentral(windowsRadio{}, logger)
}

var roUninitialize = windows.NewLazySystemDLL("combase.dll").NewProc("RoUninitialize")

func enterWinRT() error {
	runtime.LockOSThread()
	err := ole.RoInitialize(1) // RO_INIT_MULTITHREADED
	var hr *ole.OleError
	if err != nil && !(errors.As(err, &hr) && hr.Code() == 1) { // S_FALSE is also success
		runtime.UnlockOSThread()
		return err
	}
	return nil
}

func leaveWinRT() {
	roUninitialize.Call()
	runtime.UnlockOSThread()
}

// IAsyncOperation<T> returns both COM pointers and inline enum values. Give
// GetResults a correctly typed destination and cancel pending work on shutdown.
func winResult[T any](ctx context.Context, op *foundation.IAsyncOperation) (value T, err error) {
	defer op.Release()
	var info *foundation.IAsyncInfo
	if err = op.PutQueryInterface(ole.NewGUID(foundation.GUIDIAsyncInfo), &info); err != nil {
		return
	}
	defer info.Release()
	for {
		status, e := info.GetStatus()
		if e != nil {
			return value, e
		}
		if status != foundation.AsyncStatusStarted {
			break
		}
		select {
		case <-ctx.Done():
			_ = info.Cancel()
			return value, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	hr, _, _ := syscall.SyscallN(op.VTable().GetResults, uintptr(unsafe.Pointer(op)), uintptr(unsafe.Pointer(&value)))
	if hr != 0 {
		return value, ole.NewError(hr)
	}
	return value, nil
}

// winrt-go doesn't project Windows.Devices.Radios. Use the read-only
// IRadioStatics.GetRadiosAsync, IRadio.State and IRadio.Kind ABI.
type radioStaticsVtbl struct {
	ole.IInspectableVtbl
	getRadiosAsync uintptr
}
type radioVtbl struct {
	ole.IInspectableVtbl
	setStateAsync, addChanged, removeChanged, state, name, kind uintptr
}

func (windowsRadio) state(ctx context.Context) string {
	if err := enterWinRT(); err != nil {
		return "unsupported"
	}
	defer leaveWinRT()
	factory, err := ole.RoGetActivationFactory("Windows.Devices.Radios.Radio", ole.NewGUID("5fb6a12e-67cb-46ae-aae9-65919f86eff4"))
	if err != nil {
		return "unsupported"
	}
	defer factory.Release()
	var op *foundation.IAsyncOperation
	vt := (*radioStaticsVtbl)(unsafe.Pointer(factory.RawVTable))
	hr, _, _ := syscall.SyscallN(vt.getRadiosAsync, uintptr(unsafe.Pointer(factory)), uintptr(unsafe.Pointer(&op)))
	if hr != 0 {
		return "unauthorized"
	}
	list, err := winResult[*collections.IVectorView](ctx, op)
	if err != nil || list == nil {
		return "unknown"
	}
	defer list.Release()
	count, err := list.GetSize()
	if err != nil {
		return "unknown"
	}
	result := "unsupported"
	for i := uint32(0); i < count; i++ {
		ptr, err := list.GetAt(i)
		if err != nil || ptr == nil {
			continue
		}
		radio := (*ole.IInspectable)(ptr)
		defer radio.Release()
		vt := (*radioVtbl)(unsafe.Pointer(radio.RawVTable))
		var kind, state int32
		if hr, _, _ := syscall.SyscallN(vt.kind, uintptr(ptr), uintptr(unsafe.Pointer(&kind))); hr != 0 || kind != 3 {
			continue
		} // RadioKind.Bluetooth
		if hr, _, _ := syscall.SyscallN(vt.state, uintptr(ptr), uintptr(unsafe.Pointer(&state))); hr != 0 {
			return "unknown"
		}
		switch state {
		case 1:
			return "powered_on"
		case 2:
			result = "powered_off"
		case 3:
			result = "unauthorized"
		default:
			result = "unknown"
		}
	}
	return result
}

func winHandler(sender, args string, fn func(sender, arg unsafe.Pointer)) *foundation.TypedEventHandler {
	iid := winrt.ParameterizedInstanceGUID(foundation.GUIDTypedEventHandler, sender, args)
	return foundation.NewTypedEventHandler(ole.NewGUID(iid), func(_ *foundation.TypedEventHandler, sender, arg unsafe.Pointer) { fn(sender, arg) })
}

// The generated Remove methods pass a pointer to EventRegistrationToken.
// Win64 passes the 64-bit token by value. Slots count from IInspectable.
func winUnsubscribe(obj *ole.IUnknown, iid string, slot int, token foundation.EventRegistrationToken) {
	itf, err := obj.QueryInterface(ole.NewGUID(iid))
	if err != nil {
		return
	}
	defer itf.Release()
	methods := unsafe.Add(unsafe.Pointer(itf.RawVTable), unsafe.Sizeof(ole.IInspectableVtbl{}))
	remove := unsafe.Slice((*uintptr)(methods), slot+1)[slot]
	syscall.SyscallN(remove, uintptr(unsafe.Pointer(itf)), uintptr(token.Value))
}

// Copy the buffer before returning from the WinRT event callback.
func winBytes(buffer *streams.IBuffer) []byte {
	defer buffer.Release()
	n, err := buffer.GetLength()
	if err != nil || n == 0 || n > maxBLEFrameBytes+1 {
		return nil
	}
	// IBufferByteAccess exposes the bytes without creating a DataReader
	// and retaining a new activation factory reference on each notification.
	access, err := buffer.QueryInterface(ole.NewGUID("905a0fef-bc53-11df-8c49-001e4fc686da"))
	if err != nil {
		return nil
	}
	defer access.Release()
	type byteAccessVtbl struct {
		ole.IUnknownVtbl
		buffer uintptr
	}
	vt := (*byteAccessVtbl)(unsafe.Pointer(access.RawVTable))
	var data *byte
	hr, _, _ := syscall.SyscallN(vt.buffer, uintptr(unsafe.Pointer(access)), uintptr(unsafe.Pointer(&data)))
	if hr != 0 || data == nil {
		return nil
	}
	return append([]byte(nil), unsafe.Slice(data, n)...)
}

func winHasService(packet *adv.BluetoothLEAdvertisement) bool {
	uuids, err := packet.GetServiceUuids()
	if err != nil {
		return false
	}
	defer uuids.Release()
	n, _ := uuids.GetSize()
	for i := uint32(0); i < n; i++ {
		// IVector<Guid> writes a 16-byte value. The generated GetAt wrapper
		// only allocates a pointer-sized result for object vectors.
		var uuid ole.GUID
		hr, _, _ := syscall.SyscallN(uuids.VTable().GetAt, uintptr(unsafe.Pointer(uuids)), uintptr(i), uintptr(unsafe.Pointer(&uuid)))
		if hr == 0 && uuid == *ole.NewGUID(AgentMateBLEServiceUUID) {
			return true
		}
	}
	return false
}

func winManufacturer(packet *adv.BluetoothLEAdvertisement) BLEAdvertisement {
	items, err := packet.GetManufacturerData()
	if err != nil {
		return BLEAdvertisement{}
	}
	defer items.Release()
	n, _ := items.GetSize()
	for i := uint32(0); i < n; i++ {
		ptr, err := items.GetAt(i)
		if err != nil || ptr == nil {
			continue
		}
		m := (*adv.BluetoothLEManufacturerData)(ptr)
		defer m.Release()
		if company, _ := m.GetCompanyId(); company == 0xffff {
			if buf, err := m.GetData(); err == nil && buf != nil {
				if ad := manufacturerAdvertisement(winBytes(buf)); ad.DeviceIDHint != "" {
					return ad
				}
			}
		}
	}
	return BLEAdvertisement{}
}

func (windowsRadio) scan(ctx context.Context, started func(), report func(BLEAdvertisement)) error {
	if err := enterWinRT(); err != nil {
		return err
	}
	defer leaveWinRT()
	w, err := adv.NewBluetoothLEAdvertisementWatcher()
	if err != nil {
		return err
	}
	defer w.Release()
	if err = w.SetScanningMode(adv.BluetoothLEScanningModeActive); err != nil {
		return err
	}
	received := winHandler(adv.SignatureBluetoothLEAdvertisementWatcher, adv.SignatureBluetoothLEAdvertisementReceivedEventArgs, func(_, arg unsafe.Pointer) {
		args := (*adv.BluetoothLEAdvertisementReceivedEventArgs)(arg)
		packet, err := args.GetAdvertisement()
		if err != nil || packet == nil {
			return
		}
		defer packet.Release()
		ad := winManufacturer(packet)
		if ad.DeviceIDHint == "" && !winHasService(packet) {
			return
		}
		addr, err := args.GetBluetoothAddress()
		if err != nil {
			return
		}
		ad.Identifier = fmt.Sprintf("%02X:%02X:%02X:%02X:%02X:%02X", byte(addr>>40), byte(addr>>32), byte(addr>>24), byte(addr>>16), byte(addr>>8), byte(addr))
		ad.Name, _ = packet.GetLocalName()
		rssi, _ := args.GetRawSignalStrengthInDBm()
		ad.RSSI = int(rssi)
		if ctx.Err() == nil {
			report(ad)
		}
	})
	defer received.IUnknown.Release()
	token, err := w.AddReceived(received)
	if err != nil {
		return err
	}
	defer winUnsubscribe(&w.IUnknown, adv.GUIDiBluetoothLEAdvertisementWatcher, 14, token) // RemoveReceived
	stopped := make(chan bt.BluetoothError, 1)
	handler := winHandler(adv.SignatureBluetoothLEAdvertisementWatcher, adv.SignatureBluetoothLEAdvertisementWatcherStoppedEventArgs, func(_, arg unsafe.Pointer) {
		code, _ := (*adv.BluetoothLEAdvertisementWatcherStoppedEventArgs)(arg).GetError()
		select {
		case stopped <- code:
		default:
		}
	})
	defer handler.IUnknown.Release()
	stopToken, err := w.AddStopped(handler)
	if err != nil {
		return err
	}
	defer winUnsubscribe(&w.IUnknown, adv.GUIDiBluetoothLEAdvertisementWatcher, 16, stopToken) // RemoveStopped
	if err = w.Start(); err != nil {
		return err
	}
	defer w.Stop()
	if status, err := w.GetStatus(); err != nil || status != adv.BluetoothLEAdvertisementWatcherStatusStarted {
		return errors.New("Bluetooth scan unavailable")
	}
	started()
	select {
	case <-ctx.Done():
		return nil
	case code := <-stopped:
		return fmt.Errorf("Bluetooth watcher stopped (code %d)", code)
	}
}

func checkGatt(status gatt.GattCommunicationStatus, err error) error {
	if err != nil {
		return err
	}
	if status != gatt.GattCommunicationStatusSuccess {
		return fmt.Errorf("Bluetooth GATT operation failed (status %d)", status)
	}
	return nil
}

func winService(ctx context.Context, device *bt.BluetoothLEDevice) (*gatt.GattDeviceService, error) {
	op, err := device.GetGattServicesWithCacheModeAsync(bt.BluetoothCacheModeUncached)
	if err != nil {
		return nil, err
	}
	result, err := winResult[*gatt.GattDeviceServicesResult](ctx, op)
	if err != nil {
		return nil, err
	}
	defer result.Release()
	if err := checkGatt(result.GetStatus()); err != nil {
		return nil, err
	}
	list, err := result.GetServices()
	if err != nil {
		return nil, err
	}
	defer list.Release()
	n, err := list.GetSize()
	if err != nil {
		return nil, err
	}
	for i := uint32(0); i < n; i++ {
		ptr, err := list.GetAt(i)
		if err != nil {
			return nil, err
		}
		service := (*gatt.GattDeviceService)(ptr)
		id, err := service.GetUuid()
		if err == nil && ole.GUID(id) == *ole.NewGUID(AgentMateBLEServiceUUID) {
			return service, nil
		}
		service.Close()
		service.Release()
	}
	return nil, errors.New("AgentMate GATT service missing")
}

func winCharacteristics(ctx context.Context, service *gatt.GattDeviceService) (rx, tx *gatt.GattCharacteristic, err error) {
	op, err := service.GetCharacteristicsWithCacheModeAsync(bt.BluetoothCacheModeUncached)
	if err != nil {
		return nil, nil, err
	}
	result, err := winResult[*gatt.GattCharacteristicsResult](ctx, op)
	if err != nil {
		return nil, nil, err
	}
	defer result.Release()
	if err := checkGatt(result.GetStatus()); err != nil {
		return nil, nil, err
	}
	list, err := result.GetCharacteristics()
	if err != nil {
		return nil, nil, err
	}
	defer list.Release()
	n, err := list.GetSize()
	if err != nil {
		return nil, nil, err
	}
	for i := uint32(0); i < n; i++ {
		ptr, err := list.GetAt(i)
		if err != nil {
			continue
		}
		ch := (*gatt.GattCharacteristic)(ptr)
		id, _ := ch.GetUuid()
		switch {
		case rx == nil && ole.GUID(id) == *ole.NewGUID(AgentMateBLERXCharUUID):
			rx = ch
		case tx == nil && ole.GUID(id) == *ole.NewGUID(AgentMateBLETXCharUUID):
			tx = ch
		default:
			ch.Release()
		}
	}
	if rx == nil || tx == nil {
		if rx != nil {
			rx.Release()
		}
		if tx != nil {
			tx.Release()
		}
		return nil, nil, errors.New("AgentMate GATT characteristics missing")
	}
	return rx, tx, nil
}

func winWrite(ctx context.Context, rx *gatt.GattCharacteristic, chunk []byte) error {
	writer, err := streams.NewDataWriter()
	if err != nil {
		return err
	}
	defer writer.Release()
	defer writer.Close()
	if err = writer.WriteBytes(uint32(len(chunk)), chunk); err != nil {
		return err
	}
	buf, err := writer.DetachBuffer()
	if err != nil {
		return err
	}
	defer buf.Release()
	op, err := rx.WriteValueWithOptionAsync(buf, gatt.GattWriteOptionWriteWithResponse)
	if err != nil {
		return err
	}
	return checkGatt(winResult[gatt.GattCommunicationStatus](ctx, op))
}

func (windowsRadio) connect(link *nativeBLELink, address string) error {
	if err := enterWinRT(); err != nil {
		return err
	}
	defer leaveWinRT()
	ctx := link.ctx
	addr, err := strconv.ParseUint(strings.ReplaceAll(address, ":", ""), 16, 48)
	if err != nil {
		return err
	}
	op, err := bt.BluetoothLEDeviceFromBluetoothAddressAsync(addr)
	if err != nil {
		return err
	}
	device, err := winResult[*bt.BluetoothLEDevice](ctx, op)
	if err != nil {
		return err
	}
	if device == nil {
		return errors.New("Bluetooth device not discovered by Windows")
	}
	defer device.Release()
	defer device.Close()
	service, err := winService(ctx, device)
	if err != nil {
		return err
	}
	defer service.Release()
	defer service.Close()
	rx, tx, err := winCharacteristics(ctx, service)
	if err != nil {
		return err
	}
	defer rx.Release()
	defer tx.Release()
	changed := winHandler(bt.SignatureBluetoothLEDevice, "cinterface(IInspectable)", func(sender, _ unsafe.Pointer) {
		status, err := (*bt.BluetoothLEDevice)(sender).GetConnectionStatus()
		if err != nil || status == bt.BluetoothConnectionStatusDisconnected {
			link.cancel()
		}
	})
	defer changed.IUnknown.Release()
	statusToken, err := device.AddConnectionStatusChanged(changed)
	if err != nil {
		return err
	}
	defer winUnsubscribe(&device.IUnknown, bt.GUIDiBluetoothLEDevice, 11, statusToken) // RemoveConnectionStatusChanged
	notify := winHandler(gatt.SignatureGattCharacteristic, gatt.SignatureGattValueChangedEventArgs, func(_, arg unsafe.Pointer) {
		buf, err := (*gatt.GattValueChangedEventArgs)(arg).GetCharacteristicValue()
		if err != nil || buf == nil {
			link.cancel()
			return
		}
		data := winBytes(buf)
		if len(data) == 0 {
			link.cancel()
			return
		}
		link.notify(data)
	})
	defer notify.IUnknown.Release()
	token, err := tx.AddValueChanged(notify)
	if err != nil {
		return err
	}
	defer winUnsubscribe(&tx.IUnknown, gatt.GUIDiGattCharacteristic, 15, token) // RemoveValueChanged
	op, err = tx.WriteClientCharacteristicConfigurationDescriptorAsync(gatt.GattClientCharacteristicConfigurationDescriptorValueNotify)
	if err != nil {
		return err
	}
	if err := checkGatt(winResult[gatt.GattCommunicationStatus](ctx, op)); err != nil {
		return fmt.Errorf("subscribe to Bluetooth notifications: %w", err)
	}
	var mtu uint16
	if id, err := device.GetBluetoothDeviceId(); err == nil && id != nil {
		defer id.Release()
		if op, err := gatt.GattSessionFromDeviceIdAsync(id); err == nil {
			if session, err := winResult[*gatt.GattSession](ctx, op); err == nil && session != nil {
				defer session.Release()
				defer session.Close()
				mtu, _ = session.GetMaxPduSize()
			}
		}
	}
	return link.serve(mtu, func(ctx context.Context, chunk []byte) error { return winWrite(ctx, rx, chunk) })
}
