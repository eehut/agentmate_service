//go:build darwin && !cgo

package peripheral

import "errors"

func scanMacNative([]macObservation) ([]macObservation, error) {
	return nil, errors.New("此构建仅支持系统电量；BLE 和 Logitech 电量采集需要启用 cgo")
}
