package process

import (
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"strings"
	"unsafe"
)

func discoverByCWD(string, string) (Identity, bool) { return Identity{}, false }
func details(pid int) (int, string, string, error) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		if err == windows.ERROR_INVALID_PARAMETER {
			return 0, "", "", os.ErrNotExist
		}
		return 0, "", "", err
	}
	defer windows.CloseHandle(handle)
	var created, exited, kernel, user windows.Filetime
	if err = windows.GetProcessTimes(handle, &created, &exited, &kernel, &user); err != nil {
		return 0, "", "", err
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, "", "", err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	parent := 0
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if entry.ProcessID == uint32(pid) {
			parent = int(entry.ParentProcessID)
			break
		}
	}
	if err != nil {
		return 0, "", "", err
	}
	var size uint32
	_ = windows.NtQueryInformationProcess(handle, windows.ProcessCommandLineInformation, nil, 0, &size)
	if size == 0 || size > 1<<20 {
		return 0, "", "", fmt.Errorf("process command line is unavailable")
	}
	data := make([]byte, size)
	if err = windows.NtQueryInformationProcess(handle, windows.ProcessCommandLineInformation, unsafe.Pointer(&data[0]), size, &size); err != nil {
		return 0, "", "", err
	}
	value := (*windows.NTUnicodeString)(unsafe.Pointer(&data[0]))
	base := uintptr(unsafe.Pointer(&data[0]))
	ptr := uintptr(unsafe.Pointer(value.Buffer))
	if ptr < base || ptr+uintptr(value.Length) > base+uintptr(len(data)) || value.Length%2 != 0 {
		return 0, "", "", fmt.Errorf("invalid process command line")
	}
	command := windows.UTF16ToString(unsafe.Slice(value.Buffer, int(value.Length/2)))
	args, err := windows.DecomposeCommandLine(command)
	if err != nil || len(args) == 0 {
		return 0, "", "", fmt.Errorf("invalid process command line")
	}
	// Adapter process detection expects an unquoted executable name. Windows
	// executable paths frequently contain spaces, so decode them before matching.
	args[0] = filepath.Base(args[0])
	command = strings.Join(args, " ")
	return parent, fmt.Sprintf("%08x%08x", created.HighDateTime, created.LowDateTime), command, nil
}
