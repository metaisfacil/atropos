// Package onnxrt is a minimal, cgo-free binding to the ONNX Runtime C API.
//
// The ONNX Runtime shared library (onnxruntime.dll / libonnxruntime.so /
// libonnxruntime.dylib) is loaded at runtime and its C API is invoked through
// raw function pointers taken from the OrtApi table. On Windows the library is
// loaded with LoadLibraryEx and called through syscall.SyscallN; elsewhere
// github.com/ebitengine/purego provides dlopen/dlsym and the call trampoline.
//
// Only the small subset of the API needed for running inference sessions on
// tensors is exposed.
package onnxrt

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"unsafe"
)

// APIVersion is the OrtApi version requested from OrtGetApiBase()->GetApi.
// Requesting 16 means any ONNX Runtime >= 1.16 can be used; the function
// table layout is append-only, so the indices below are stable for every
// later version.
const APIVersion = 16

// Zero-based indices of the OrtApi function-pointer table entries used by this
// package, extracted from build/native/include/onnxruntime_c_api.h in the
// Microsoft.ML.OnnxRuntime.DirectML 1.24.4 NuGet package (ORT_API_VERSION 24,
// 415 entries). Every index used here is < 101, i.e. part of the API since
// ORT 1.x's first versioned table, and therefore valid for APIVersion 16.
const (
	idxGetErrorCode                  = 1
	idxGetErrorMessage               = 2
	idxCreateEnv                     = 3
	idxCreateSession                 = 7
	idxRun                           = 9
	idxCreateSessionOptions          = 10
	idxSetSessionExecutionMode       = 13
	idxDisableMemPattern             = 17
	idxSetSessionGraphOptimization   = 23
	idxSetIntraOpNumThreads          = 24
	idxSetInterOpNumThreads          = 25
	idxSessionGetInputCount          = 30
	idxSessionGetOutputCount         = 31
	idxSessionGetInputName           = 36
	idxSessionGetOutputName          = 37
	idxCreateRunOptions              = 39
	idxRunOptionsSetTerminate        = 46
	idxRunOptionsUnsetTerminate      = 47
	idxCreateTensorAsOrtValue        = 48
	idxIsTensor                      = 50
	idxGetTensorMutableData          = 51
	idxGetTensorElementType          = 60
	idxGetDimensionsCount            = 61
	idxGetDimensions                 = 62
	idxGetTensorShapeElementCount    = 64
	idxGetTensorTypeAndShape         = 65
	idxAllocatorFree                 = 76
	idxGetAllocatorWithDefaultOption = 78
	idxReleaseEnv                    = 92
	idxReleaseStatus                 = 93
	idxReleaseSession                = 95
	idxReleaseValue                  = 96
	idxReleaseRunOptions             = 97
	idxReleaseTensorTypeAndShapeInfo = 99
	idxReleaseSessionOptions         = 100
)

const ptrSize = unsafe.Sizeof(uintptr(0))

// Error is an ONNX Runtime error converted from an OrtStatus.
type Error struct {
	Code int // OrtErrorCode
	Msg  string
}

func (e *Error) Error() string {
	return fmt.Sprintf("onnxruntime: %s (code %d)", e.Msg, e.Code)
}

// ErrProviderUnavailable is returned when an execution provider entry point is
// not exported by the loaded ONNX Runtime library.
var ErrProviderUnavailable = errors.New("onnxruntime: execution provider not available in this build")

type apiFuncs struct {
	getErrorCode, getErrorMessage, releaseStatus                       uintptr
	createEnv, releaseEnv                                              uintptr
	createSessionOptions, releaseSessionOptions                        uintptr
	setExecutionMode, disableMemPattern, setGraphOpt                   uintptr
	setIntraOpThreads, setInterOpThreads                               uintptr
	createSession, releaseSession, run                                 uintptr
	inputCount, outputCount, inputName, outputName                     uintptr
	createRunOptions, runSetTerminate, runUnsetTerminate, releaseRunOp uintptr
	createTensor, isTensor, tensorData, releaseValue                   uintptr
	typeAndShape, elementType, dimsCount, dims, elementCount           uintptr
	releaseTypeShape                                                   uintptr
	allocatorFree, defaultAllocator                                    uintptr
}

// Runtime is a loaded ONNX Runtime shared library.
type Runtime struct {
	path      string
	lib       uintptr
	api       uintptr
	version   string
	f         apiFuncs
	allocator uintptr
	appendCUDA uintptr
	appendDML  uintptr
}

var (
	loadMu  sync.Mutex
	loadMap = map[string]*Runtime{}
)

// Load loads (once per path, process-wide) the ONNX Runtime shared library at
// path and resolves the OrtApi table. Libraries are never unloaded.
func Load(path string) (*Runtime, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	loadMu.Lock()
	defer loadMu.Unlock()
	if rt, ok := loadMap[abs]; ok {
		return rt, nil
	}
	lib, err := openLibrary(abs)
	if err != nil {
		return nil, fmt.Errorf("onnxruntime: load %s: %w", abs, err)
	}
	getBase := lookup(lib, "OrtGetApiBase")
	if getBase == 0 {
		return nil, fmt.Errorf("onnxruntime: %s does not export OrtGetApiBase", abs)
	}
	base := call(getBase)
	if base == 0 {
		return nil, errors.New("onnxruntime: OrtGetApiBase returned NULL")
	}
	getAPI := readPtr(base, 0)
	getVersion := readPtr(base, 1)
	version := cString(call(getVersion))
	api := call(getAPI, APIVersion)
	if api == 0 {
		return nil, fmt.Errorf("onnxruntime: library version %s does not support API version %d (need ONNX Runtime >= 1.%d)", version, APIVersion, APIVersion)
	}
	rt := &Runtime{path: abs, lib: lib, api: api, version: version}
	fn := func(i int) uintptr { return readPtr(api, i) }
	rt.f = apiFuncs{
		getErrorCode:          fn(idxGetErrorCode),
		getErrorMessage:       fn(idxGetErrorMessage),
		releaseStatus:         fn(idxReleaseStatus),
		createEnv:             fn(idxCreateEnv),
		releaseEnv:            fn(idxReleaseEnv),
		createSessionOptions:  fn(idxCreateSessionOptions),
		releaseSessionOptions: fn(idxReleaseSessionOptions),
		setExecutionMode:      fn(idxSetSessionExecutionMode),
		disableMemPattern:     fn(idxDisableMemPattern),
		setGraphOpt:           fn(idxSetSessionGraphOptimization),
		setIntraOpThreads:     fn(idxSetIntraOpNumThreads),
		setInterOpThreads:     fn(idxSetInterOpNumThreads),
		createSession:         fn(idxCreateSession),
		releaseSession:        fn(idxReleaseSession),
		run:                   fn(idxRun),
		inputCount:            fn(idxSessionGetInputCount),
		outputCount:           fn(idxSessionGetOutputCount),
		inputName:             fn(idxSessionGetInputName),
		outputName:            fn(idxSessionGetOutputName),
		createRunOptions:      fn(idxCreateRunOptions),
		runSetTerminate:       fn(idxRunOptionsSetTerminate),
		runUnsetTerminate:     fn(idxRunOptionsUnsetTerminate),
		releaseRunOp:          fn(idxReleaseRunOptions),
		createTensor:          fn(idxCreateTensorAsOrtValue),
		isTensor:              fn(idxIsTensor),
		tensorData:            fn(idxGetTensorMutableData),
		releaseValue:          fn(idxReleaseValue),
		typeAndShape:          fn(idxGetTensorTypeAndShape),
		elementType:           fn(idxGetTensorElementType),
		dimsCount:             fn(idxGetDimensionsCount),
		dims:                  fn(idxGetDimensions),
		elementCount:          fn(idxGetTensorShapeElementCount),
		releaseTypeShape:      fn(idxReleaseTensorTypeAndShapeInfo),
		allocatorFree:         fn(idxAllocatorFree),
		defaultAllocator:      fn(idxGetAllocatorWithDefaultOption),
	}
	var alloc uintptr
	if err := rt.status(call(rt.f.defaultAllocator, uintptr(unsafe.Pointer(&alloc)))); err != nil {
		return nil, err
	}
	rt.allocator = alloc
	rt.appendCUDA = lookup(lib, "OrtSessionOptionsAppendExecutionProvider_CUDA")
	rt.appendDML = lookup(lib, "OrtSessionOptionsAppendExecutionProvider_DML")
	loadMap[abs] = rt
	return rt, nil
}

// Path returns the absolute path of the loaded library.
func (rt *Runtime) Path() string { return rt.path }

// Version returns the ONNX Runtime version string (e.g. "1.24.4").
func (rt *Runtime) Version() string { return rt.version }

// HasCUDA reports whether the library exports the CUDA provider entry point.
// The provider may still fail to initialize when appended.
func (rt *Runtime) HasCUDA() bool { return rt.appendCUDA != 0 }

// HasDirectML reports whether the library exports the DirectML provider entry
// point.
func (rt *Runtime) HasDirectML() bool { return rt.appendDML != 0 }

// status converts an OrtStatus* into a Go error and releases it.
func (rt *Runtime) status(st uintptr) error {
	if st == 0 {
		return nil
	}
	code := int(int32(call(rt.f.getErrorCode, st)))
	msg := cString(call(rt.f.getErrorMessage, st))
	call(rt.f.releaseStatus, st)
	return &Error{Code: code, Msg: msg}
}

func (rt *Runtime) freeAllocated(p uintptr) {
	if p != 0 {
		call(rt.f.allocatorFree, rt.allocator, p)
	}
}

// readPtr reads the idx-th pointer-sized word at the C address base.
func readPtr(base uintptr, idx int) uintptr {
	p := *(*unsafe.Pointer)(unsafe.Pointer(&base))
	return *(*uintptr)(unsafe.Add(p, uintptr(idx)*ptrSize))
}

// cPointer reinterprets a C address held in a uintptr as unsafe.Pointer
// without tripping vet's unsafeptr check. The memory must not be Go memory.
func cPointer(addr uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&addr))
}

// cString copies a NUL-terminated C string.
func cString(addr uintptr) string {
	if addr == 0 {
		return ""
	}
	p := cPointer(addr)
	n := 0
	for *(*byte)(unsafe.Add(p, n)) != 0 {
		n++
	}
	return string(unsafe.Slice((*byte)(p), n))
}

// cBytes returns a NUL-terminated copy of s.
func cBytes(s string) []byte {
	b := make([]byte, len(s)+1)
	copy(b, s)
	return b
}
