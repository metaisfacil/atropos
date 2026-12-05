//go:build windows

package onnxrt

import (
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// LibraryName is the platform file name of the ONNX Runtime shared library.
const LibraryName = "onnxruntime.dll"

func openLibrary(path string) (uintptr, error) {
	// Preload the DirectML.dll that ships next to onnxruntime.dll by full path,
	// so the loader binds onnxruntime's DirectML import to it instead of the
	// (older) System32 copy.
	dml := filepath.Join(filepath.Dir(path), "DirectML.dll")
	if st, err := os.Stat(dml); err == nil && !st.IsDir() {
		_, _ = windows.LoadLibraryEx(dml, 0, windows.LOAD_WITH_ALTERED_SEARCH_PATH)
	}
	h, err := windows.LoadLibraryEx(path, 0, windows.LOAD_WITH_ALTERED_SEARCH_PATH)
	if err != nil {
		return 0, err
	}
	return uintptr(h), nil
}

func lookup(lib uintptr, name string) uintptr {
	p, err := windows.GetProcAddress(windows.Handle(lib), name)
	if err != nil {
		return 0
	}
	return p
}

// call invokes the C function at fn. uintptrescapes keeps any Go pointers
// converted to uintptr in the argument list alive (and heap allocated) for the
// duration of the call.
//
//go:uintptrescapes
func call(fn uintptr, args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(fn, args...)
	return r
}

// ortString encodes a path as ORTCHAR_T (UTF-16 on Windows).
func ortString(s string) (unsafe.Pointer, any, error) {
	u, err := windows.UTF16FromString(s)
	if err != nil {
		return nil, nil, err
	}
	return unsafe.Pointer(&u[0]), u, nil
}
