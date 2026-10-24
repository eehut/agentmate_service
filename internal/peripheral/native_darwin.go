//go:build darwin && cgo

package peripheral

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework CoreBluetooth -framework IOKit
#cgo LDFLAGS: -Wl,-sectcreate,__TEXT,__info_plist,${SRCDIR}/bluetooth_darwin.plist
#include <stdlib.h>
char *am_bluetooth_scan(const char *inventory);
*/
import "C"

import (
	"encoding/json"
	"fmt"
	"runtime"
	"unsafe"
)

func scanMacNative(rows []macObservation) ([]macObservation, error) {
	data, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	input := C.CString(string(data))
	defer C.free(unsafe.Pointer(input))
	// IOHID's callbacks and run loop must remain on the same OS thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	result := C.am_bluetooth_scan(input)
	if result == nil {
		return nil, fmt.Errorf("native Bluetooth collection failed")
	}
	defer C.free(unsafe.Pointer(result))
	var observations []macObservation
	if err := json.Unmarshal([]byte(C.GoString(result)), &observations); err != nil {
		return nil, fmt.Errorf("decode native Bluetooth devices: %w", err)
	}
	return observations, nil
}
