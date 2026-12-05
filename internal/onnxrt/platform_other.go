//go:build !windows

package onnxrt

import (
	"runtime"
	"unsafe"

	"github.com/ebitengine/purego"
)

// LibraryName is the platform file name of the ONNX Runtime shared library.
var LibraryName = func() string {
	if runtime.GOOS == "darwin" {
		return "libonnxruntime.dylib"
	}
	return "libonnxruntime.so"
}()

func openLibrary(path string) (uintptr, error) {
	return purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_GLOBAL)
}

func lookup(lib uintptr, name string) uintptr {
	p, err := purego.Dlsym(lib, name)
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
	r, _, _ := purego.SyscallN(fn, args...)
	return r
}

// ortString encodes a path as ORTCHAR_T (UTF-8 char on non-Windows).
func ortString(s string) (unsafe.Pointer, any, error) {
	b := cBytes(s)
	return unsafe.Pointer(&b[0]), b, nil
}
