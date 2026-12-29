package apps

import (
	"syscall"
	"unsafe"
)

// swap exchanges two files in one step, as renamex_np with RENAME_SWAP does.
func swap(a, b string) error {
	const renameatxNP, atFDCWD, renameSwap = 488, -2, 2
	pa, err := syscall.BytePtrFromString(a)
	if err != nil {
		return err
	}
	pb, err := syscall.BytePtrFromString(b)
	if err != nil {
		return err
	}
	cwd := atFDCWD
	_, _, e := syscall.Syscall6(renameatxNP, uintptr(cwd), uintptr(unsafe.Pointer(pa)), uintptr(cwd), uintptr(unsafe.Pointer(pb)), renameSwap, 0)
	if e != 0 {
		return e
	}
	return nil
}

func msync(b []byte) error {
	const msSync = 0x10
	_, _, e := syscall.Syscall(syscall.SYS_MSYNC, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), msSync)
	if e != 0 {
		return e
	}
	return nil
}
