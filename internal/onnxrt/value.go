package onnxrt

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"runtime"
	"unsafe"
)

// TensorElementType matches ONNXTensorElementDataType in onnxruntime_c_api.h.
type TensorElementType int32

const (
	TensorUndefined TensorElementType = 0
	TensorFloat32   TensorElementType = 1
	TensorUint8     TensorElementType = 2
	TensorInt8      TensorElementType = 3
	TensorUint16    TensorElementType = 4
	TensorInt16     TensorElementType = 5
	TensorInt32     TensorElementType = 6
	TensorInt64     TensorElementType = 7
	TensorString    TensorElementType = 8
	TensorBool      TensorElementType = 9
	TensorFloat16   TensorElementType = 10
	TensorFloat64   TensorElementType = 11
	TensorUint32    TensorElementType = 12
	TensorUint64    TensorElementType = 13
	TensorBFloat16  TensorElementType = 16
)

func (t TensorElementType) String() string {
	switch t {
	case TensorFloat32:
		return "float32"
	case TensorUint8:
		return "uint8"
	case TensorInt8:
		return "int8"
	case TensorUint16:
		return "uint16"
	case TensorInt16:
		return "int16"
	case TensorInt32:
		return "int32"
	case TensorInt64:
		return "int64"
	case TensorBool:
		return "bool"
	case TensorFloat16:
		return "float16"
	case TensorFloat64:
		return "float64"
	case TensorUint32:
		return "uint32"
	case TensorUint64:
		return "uint64"
	case TensorBFloat16:
		return "bfloat16"
	default:
		return fmt.Sprintf("tensor_type(%d)", int(t))
	}
}

// Value wraps an OrtValue (tensor). Values returned by constructors or
// Session.Run must be freed with Release.
type Value struct {
	rt *Runtime
	h  uintptr
}

// Release frees the OrtValue. Safe to call more than once.
func (v *Value) Release() {
	if v != nil && v.h != 0 {
		call(v.rt.f.releaseValue, v.h)
		v.h = 0
	}
}

func shapeElementCount(shape []int64) (int, error) {
	n := int64(1)
	for _, d := range shape {
		if d < 0 {
			return 0, fmt.Errorf("onnxruntime: negative tensor dimension %d", d)
		}
		n *= d
	}
	return int(n), nil
}

func (rt *Runtime) allocTensor(shape []int64, elemType TensorElementType) (*Value, unsafe.Pointer, error) {
	var shapeArg uintptr
	if len(shape) > 0 {
		shapeArg = uintptr(unsafe.Pointer(&shape[0]))
	}
	var h uintptr
	err := rt.status(call(
		rt.f.createTensor,
		rt.allocator,
		shapeArg,
		uintptr(len(shape)),
		uintptr(elemType),
		uintptr(unsafe.Pointer(&h)),
	))
	runtime.KeepAlive(shape)
	if err != nil {
		return nil, nil, err
	}
	var dataPtr uintptr
	if err := rt.status(call(rt.f.tensorData, h, uintptr(unsafe.Pointer(&dataPtr)))); err != nil {
		call(rt.f.releaseValue, h)
		return nil, nil, err
	}
	return &Value{rt: rt, h: h}, cPointer(dataPtr), nil
}

// NewFloat32Tensor creates an ORT-owned float32 tensor with the given shape and
// copies data into it.
func (rt *Runtime) NewFloat32Tensor(shape []int64, data []float32) (*Value, error) {
	n, err := shapeElementCount(shape)
	if err != nil {
		return nil, err
	}
	if len(data) != n {
		return nil, fmt.Errorf("onnxruntime: float32 tensor length %d does not match shape %v (%d)", len(data), shape, n)
	}
	v, dstPtr, err := rt.allocTensor(shape, TensorFloat32)
	if err != nil {
		return nil, err
	}
	if n > 0 {
		dst := unsafe.Slice((*float32)(dstPtr), n)
		copy(dst, data)
	}
	return v, nil
}

// NewInt64Tensor creates an ORT-owned int64 tensor with the given shape and
// copies data into it.
func (rt *Runtime) NewInt64Tensor(shape []int64, data []int64) (*Value, error) {
	n, err := shapeElementCount(shape)
	if err != nil {
		return nil, err
	}
	if len(data) != n {
		return nil, fmt.Errorf("onnxruntime: int64 tensor length %d does not match shape %v (%d)", len(data), shape, n)
	}
	v, dstPtr, err := rt.allocTensor(shape, TensorInt64)
	if err != nil {
		return nil, err
	}
	if n > 0 {
		dst := unsafe.Slice((*int64)(dstPtr), n)
		copy(dst, data)
	}
	return v, nil
}

// NewBoolTensor creates an ORT-owned bool tensor with the given shape and
// copies data into it.
func (rt *Runtime) NewBoolTensor(shape []int64, data []bool) (*Value, error) {
	n, err := shapeElementCount(shape)
	if err != nil {
		return nil, err
	}
	if len(data) != n {
		return nil, fmt.Errorf("onnxruntime: bool tensor length %d does not match shape %v (%d)", len(data), shape, n)
	}
	v, dstPtr, err := rt.allocTensor(shape, TensorBool)
	if err != nil {
		return nil, err
	}
	if n > 0 {
		dst := unsafe.Slice((*byte)(dstPtr), n)
		for i, b := range data {
			if b {
				dst[i] = 1
			} else {
				dst[i] = 0
			}
		}
	}
	return v, nil
}

// TensorInfo queries a tensor's element type, shape, and total element count.
func (v *Value) TensorInfo() (TensorElementType, []int64, int, error) {
	if v == nil || v.h == 0 {
		return TensorUndefined, nil, 0, errors.New("onnxruntime: value is closed")
	}
	var isTensor int32
	if err := v.rt.status(call(v.rt.f.isTensor, v.h, uintptr(unsafe.Pointer(&isTensor)))); err != nil {
		return TensorUndefined, nil, 0, err
	}
	if isTensor == 0 {
		return TensorUndefined, nil, 0, errors.New("onnxruntime: value is not a tensor")
	}
	var info uintptr
	if err := v.rt.status(call(v.rt.f.typeAndShape, v.h, uintptr(unsafe.Pointer(&info)))); err != nil {
		return TensorUndefined, nil, 0, err
	}
	defer call(v.rt.f.releaseTypeShape, info)

	var elemType TensorElementType
	if err := v.rt.status(call(v.rt.f.elementType, info, uintptr(unsafe.Pointer(&elemType)))); err != nil {
		return TensorUndefined, nil, 0, err
	}
	var ndims uintptr
	if err := v.rt.status(call(v.rt.f.dimsCount, info, uintptr(unsafe.Pointer(&ndims)))); err != nil {
		return TensorUndefined, nil, 0, err
	}
	shape := make([]int64, int(ndims))
	if ndims > 0 {
		if err := v.rt.status(call(v.rt.f.dims, info, uintptr(unsafe.Pointer(&shape[0])), ndims)); err != nil {
			return TensorUndefined, nil, 0, err
		}
	}
	var elemCount uintptr
	if err := v.rt.status(call(v.rt.f.elementCount, info, uintptr(unsafe.Pointer(&elemCount)))); err != nil {
		return TensorUndefined, nil, 0, err
	}
	runtime.KeepAlive(shape)
	return elemType, shape, int(elemCount), nil
}

// ToFloat32 copies the tensor's elements into a Go float32 slice, converting
// from float16, bfloat16, float64, bool, or integer types as needed.
func (v *Value) ToFloat32() ([]float32, []int64, error) {
	elemType, shape, count, err := v.TensorInfo()
	if err != nil {
		return nil, nil, err
	}
	out := make([]float32, count)
	if count == 0 {
		return out, shape, nil
	}
	var dataPtr uintptr
	if err := v.rt.status(call(v.rt.f.tensorData, v.h, uintptr(unsafe.Pointer(&dataPtr)))); err != nil {
		return nil, nil, err
	}
	p := cPointer(dataPtr)
	switch elemType {
	case TensorFloat32:
		copy(out, unsafe.Slice((*float32)(p), count))
	case TensorFloat16:
		raw := unsafe.Slice((*byte)(p), count*2)
		for i := 0; i < count; i++ {
			bits := binary.LittleEndian.Uint16(raw[i*2 : i*2+2])
			out[i] = float16ToFloat32(bits)
		}
	case TensorBFloat16:
		raw := unsafe.Slice((*byte)(p), count*2)
		for i := 0; i < count; i++ {
			bits := uint32(binary.LittleEndian.Uint16(raw[i*2:i*2+2])) << 16
			out[i] = math.Float32frombits(bits)
		}
	case TensorFloat64:
		src := unsafe.Slice((*float64)(p), count)
		for i, x := range src {
			out[i] = float32(x)
		}
	case TensorBool:
		src := unsafe.Slice((*byte)(p), count)
		for i, x := range src {
			if x != 0 {
				out[i] = 1
			}
		}
	case TensorUint8:
		src := unsafe.Slice((*byte)(p), count)
		for i, x := range src {
			out[i] = float32(x)
		}
	case TensorInt32:
		src := unsafe.Slice((*int32)(p), count)
		for i, x := range src {
			out[i] = float32(x)
		}
	case TensorInt64:
		src := unsafe.Slice((*int64)(p), count)
		for i, x := range src {
			out[i] = float32(x)
		}
	default:
		return nil, nil, fmt.Errorf("onnxruntime: unsupported tensor element type %s", elemType)
	}
	return out, shape, nil
}

// float16ToFloat32 converts an IEEE 754 binary16 bit pattern to float32.
func float16ToFloat32(h uint16) float32 {
	sign := uint32(h>>15) << 31
	exp := uint32((h >> 10) & 0x1f)
	frac := uint32(h & 0x3ff)
	switch exp {
	case 0:
		if frac == 0 {
			return math.Float32frombits(sign)
		}
		// Subnormal: normalize by shifting mantissa left until implicit 1 appears.
		exp32 := uint32(127 - 14)
		for (frac & 0x400) == 0 {
			frac <<= 1
			exp32--
		}
		frac &= 0x3ff
		return math.Float32frombits(sign | (exp32 << 23) | (frac << 13))
	case 31:
		// Inf or NaN.
		return math.Float32frombits(sign | (0xff << 23) | (frac << 13))
	default:
		return math.Float32frombits(sign | ((exp + (127 - 15)) << 23) | (frac << 13))
	}
}
