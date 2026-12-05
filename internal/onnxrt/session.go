package onnxrt

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"
)

// LogLevel controls ONNX Runtime's own log verbosity.
type LogLevel int

const (
	LogVerbose LogLevel = 0
	LogInfo    LogLevel = 1
	LogWarning LogLevel = 2
	LogError   LogLevel = 3
	LogFatal   LogLevel = 4
)

// GraphOptimizationLevel matches ONNX Runtime's GraphOptimizationLevel enum.
type GraphOptimizationLevel int

const (
	GraphOptDisableAll GraphOptimizationLevel = 0
	GraphOptBasic      GraphOptimizationLevel = 1
	GraphOptExtended   GraphOptimizationLevel = 2
	GraphOptLayout     GraphOptimizationLevel = 3
	GraphOptAll        GraphOptimizationLevel = 99
)

// ExecutionMode matches ONNX Runtime's ExecutionMode enum.
type ExecutionMode int

const (
	ExecutionSequential ExecutionMode = 0
	ExecutionParallel   ExecutionMode = 1
)

// Env wraps an OrtEnv.
type Env struct {
	rt *Runtime
	h  uintptr
}

// NewEnv creates an ONNX Runtime environment.
func (rt *Runtime) NewEnv(level LogLevel, logID string) (*Env, error) {
	if logID == "" {
		logID = "atropos"
	}
	idBytes := cBytes(logID)
	var h uintptr
	err := rt.status(call(
		rt.f.createEnv,
		uintptr(level),
		uintptr(unsafe.Pointer(&idBytes[0])),
		uintptr(unsafe.Pointer(&h)),
	))
	runtime.KeepAlive(idBytes)
	if err != nil {
		return nil, err
	}
	return &Env{rt: rt, h: h}, nil
}

// Release frees the OrtEnv. Safe to call more than once.
func (e *Env) Release() {
	if e != nil && e.h != 0 {
		call(e.rt.f.releaseEnv, e.h)
		e.h = 0
	}
}

// SessionOptions wraps an OrtSessionOptions.
type SessionOptions struct {
	rt *Runtime
	h  uintptr
}

// NewSessionOptions allocates a default OrtSessionOptions.
func (rt *Runtime) NewSessionOptions() (*SessionOptions, error) {
	var h uintptr
	if err := rt.status(call(rt.f.createSessionOptions, uintptr(unsafe.Pointer(&h)))); err != nil {
		return nil, err
	}
	return &SessionOptions{rt: rt, h: h}, nil
}

// Release frees the OrtSessionOptions. Safe to call more than once.
func (o *SessionOptions) Release() {
	if o != nil && o.h != 0 {
		call(o.rt.f.releaseSessionOptions, o.h)
		o.h = 0
	}
}

// SetGraphOptimizationLevel sets the graph optimization level.
func (o *SessionOptions) SetGraphOptimizationLevel(level GraphOptimizationLevel) error {
	return o.rt.status(call(o.rt.f.setGraphOpt, o.h, uintptr(level)))
}

// SetIntraOpNumThreads sets the number of threads used inside a single op.
func (o *SessionOptions) SetIntraOpNumThreads(n int) error {
	return o.rt.status(call(o.rt.f.setIntraOpThreads, o.h, uintptr(n)))
}

// SetInterOpNumThreads sets the number of threads used across parallel ops.
func (o *SessionOptions) SetInterOpNumThreads(n int) error {
	return o.rt.status(call(o.rt.f.setInterOpThreads, o.h, uintptr(n)))
}

// DisableMemPattern disables the memory pattern optimization (required by DirectML).
func (o *SessionOptions) DisableMemPattern() error {
	return o.rt.status(call(o.rt.f.disableMemPattern, o.h))
}

// SetExecutionMode sets sequential or parallel operator execution.
func (o *SessionOptions) SetExecutionMode(mode ExecutionMode) error {
	return o.rt.status(call(o.rt.f.setExecutionMode, o.h, uintptr(mode)))
}

// AppendCUDA registers the CUDA execution provider if exported by the library.
func (o *SessionOptions) AppendCUDA(deviceID int) error {
	if o.rt.appendCUDA == 0 {
		return ErrProviderUnavailable
	}
	return o.rt.status(call(o.rt.appendCUDA, o.h, uintptr(deviceID)))
}

// AppendDirectML registers the DirectML execution provider if exported by the
// library. DirectML requires sequential execution and disabled memory pattern;
// callers should configure those options on o before creating a session.
func (o *SessionOptions) AppendDirectML(deviceID int) error {
	if o.rt.appendDML == 0 {
		return ErrProviderUnavailable
	}
	return o.rt.status(call(o.rt.appendDML, o.h, uintptr(deviceID)))
}

// Session wraps an OrtSession along with its cached input and output names.
type Session struct {
	rt          *Runtime
	h           uintptr
	inputNames  []string
	outputNames []string
}

// NewSession loads an ONNX model from modelPath into an inference session.
func (rt *Runtime) NewSession(env *Env, modelPath string, opts *SessionOptions) (*Session, error) {
	if env == nil || env.h == 0 {
		return nil, errors.New("onnxruntime: nil Env")
	}
	var ownOpts *SessionOptions
	if opts == nil {
		var err error
		ownOpts, err = rt.NewSessionOptions()
		if err != nil {
			return nil, err
		}
		defer ownOpts.Release()
		opts = ownOpts
	}
	pathPtr, keep, err := ortString(modelPath)
	if err != nil {
		return nil, fmt.Errorf("onnxruntime: encode path %q: %w", modelPath, err)
	}
	var h uintptr
	err = rt.status(call(
		rt.f.createSession,
		env.h,
		uintptr(pathPtr),
		opts.h,
		uintptr(unsafe.Pointer(&h)),
	))
	runtime.KeepAlive(keep)
	if err != nil {
		return nil, err
	}
	s := &Session{rt: rt, h: h}
	if s.inputNames, err = s.queryNames(rt.f.inputCount, rt.f.inputName); err != nil {
		s.Release()
		return nil, err
	}
	if s.outputNames, err = s.queryNames(rt.f.outputCount, rt.f.outputName); err != nil {
		s.Release()
		return nil, err
	}
	return s, nil
}

func (s *Session) queryNames(countFn, nameFn uintptr) ([]string, error) {
	var count uintptr
	if err := s.rt.status(call(countFn, s.h, uintptr(unsafe.Pointer(&count)))); err != nil {
		return nil, err
	}
	names := make([]string, int(count))
	for i := 0; i < int(count); i++ {
		var namePtr uintptr
		if err := s.rt.status(call(nameFn, s.h, uintptr(i), s.rt.allocator, uintptr(unsafe.Pointer(&namePtr)))); err != nil {
			return nil, err
		}
		names[i] = cString(namePtr)
		s.rt.freeAllocated(namePtr)
	}
	return names, nil
}

// InputNames returns a copy of the session's input tensor names in index order.
func (s *Session) InputNames() []string {
	return append([]string(nil), s.inputNames...)
}

// OutputNames returns a copy of the session's output tensor names in index order.
func (s *Session) OutputNames() []string {
	return append([]string(nil), s.outputNames...)
}

// Release frees the OrtSession. Safe to call more than once.
func (s *Session) Release() {
	if s != nil && s.h != 0 {
		call(s.rt.f.releaseSession, s.h)
		s.h = 0
	}
}

// Run executes the session with the named inputs and returns values matching
// outputNames (or all session outputs in index order if outputNames is empty).
// Callers must Release every returned Value.
//
// If ctx is cancelled while Run is executing, RunOptionsSetTerminate is invoked
// to abort inference as soon as ONNX Runtime checks the flag between ops.
func (s *Session) Run(ctx context.Context, inputs map[string]*Value, outputNames []string) ([]*Value, error) {
	if s == nil || s.h == 0 {
		return nil, errors.New("onnxruntime: session is closed")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if len(outputNames) == 0 {
		outputNames = s.outputNames
	}
	if len(outputNames) == 0 {
		return nil, errors.New("onnxruntime: session has no outputs")
	}

	// Build input arrays in deterministic session-input order when available,
	// falling back to any extra keys if supplied.
	inNames := make([]string, 0, len(inputs))
	seen := make(map[string]bool, len(inputs))
	for _, n := range s.inputNames {
		if _, ok := inputs[n]; ok {
			inNames = append(inNames, n)
			seen[n] = true
		}
	}
	for n := range inputs {
		if !seen[n] {
			inNames = append(inNames, n)
		}
	}

	inNameBufs := make([][]byte, len(inNames))
	inNamePtrs := make([]unsafe.Pointer, len(inNames))
	inValPtrs := make([]uintptr, len(inNames))
	for i, name := range inNames {
		v := inputs[name]
		if v == nil || v.h == 0 {
			return nil, fmt.Errorf("onnxruntime: nil input value for %q", name)
		}
		b := cBytes(name)
		inNameBufs[i] = b
		inNamePtrs[i] = unsafe.Pointer(&b[0])
		inValPtrs[i] = v.h
	}

	outNameBufs := make([][]byte, len(outputNames))
	outNamePtrs := make([]unsafe.Pointer, len(outputNames))
	outValPtrs := make([]uintptr, len(outputNames))
	for i, name := range outputNames {
		b := cBytes(name)
		outNameBufs[i] = b
		outNamePtrs[i] = unsafe.Pointer(&b[0])
	}

	var runOpts uintptr
	var done chan struct{}
	var wg sync.WaitGroup
	if ctx != nil && ctx.Done() != nil {
		if err := s.rt.status(call(s.rt.f.createRunOptions, uintptr(unsafe.Pointer(&runOpts)))); err != nil {
			return nil, err
		}
		done = make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case <-ctx.Done():
				call(s.rt.f.runSetTerminate, runOpts)
			case <-done:
			}
		}()
	}

	var inNamesArg, inValsArg uintptr
	if len(inNames) > 0 {
		inNamesArg = uintptr(unsafe.Pointer(&inNamePtrs[0]))
		inValsArg = uintptr(unsafe.Pointer(&inValPtrs[0]))
	}
	outNamesArg := uintptr(unsafe.Pointer(&outNamePtrs[0]))
	outValsArg := uintptr(unsafe.Pointer(&outValPtrs[0]))

	err := s.rt.status(call(
		s.rt.f.run,
		s.h,
		runOpts,
		inNamesArg,
		inValsArg,
		uintptr(len(inNames)),
		outNamesArg,
		uintptr(len(outputNames)),
		outValsArg,
	))

	if done != nil {
		close(done)
		wg.Wait()
		call(s.rt.f.releaseRunOp, runOpts)
	}

	runtime.KeepAlive(inNameBufs)
	runtime.KeepAlive(inNamePtrs)
	runtime.KeepAlive(inValPtrs)
	runtime.KeepAlive(outNameBufs)
	runtime.KeepAlive(outNamePtrs)
	runtime.KeepAlive(outValPtrs)
	runtime.KeepAlive(inputs)

	if err != nil {
		for _, h := range outValPtrs {
			if h != 0 {
				call(s.rt.f.releaseValue, h)
			}
		}
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}

	out := make([]*Value, len(outValPtrs))
	for i, h := range outValPtrs {
		out[i] = &Value{rt: s.rt, h: h}
	}
	return out, nil
}
