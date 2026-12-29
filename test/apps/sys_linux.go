package apps

import (
	"runtime"
	"syscall"
	"unsafe"
)

// swap exchanges two files in one step, as renameat2 with RENAME_EXCHANGE does.
func swap(a, b string) error {
	const atFDCWD, renameExchange = -100, 2
	number := map[string]uintptr{"amd64": 316, "arm64": 276}[runtime.GOARCH]
	if number == 0 {
		return syscall.ENOTSUP
	}
	pa, err := syscall.BytePtrFromString(a)
	if err != nil {
		return err
	}
	pb, err := syscall.BytePtrFromString(b)
	if err != nil {
		return err
	}
	cwd := atFDCWD
	_, _, e := syscall.Syscall6(number, uintptr(cwd), uintptr(unsafe.Pointer(pa)), uintptr(cwd), uintptr(unsafe.Pointer(pb)), renameExchange, 0)
	if e != 0 {
		return e
	}
	return nil
}

func msync(b []byte) error {
	const msSync = 4
	_, _, e := syscall.Syscall(syscall.SYS_MSYNC, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), msSync)
	if e != 0 {
		return e
	}
	return nil
}
