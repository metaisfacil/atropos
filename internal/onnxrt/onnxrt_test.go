package onnxrt

import (
	"math"
	"os"
	"testing"
)

func TestFloat16ToFloat32(t *testing.T) {
	cases := []struct {
		bits uint16
		want float32
	}{
		{0x0000, 0},
		{0x8000, float32(math.Copysign(0, -1))},
		{0x3c00, 1.0},
		{0xbc00, -1.0},
		{0x4000, 2.0},
		{0x3800, 0.5},
		{0x7bff, 65504.0},      // max normal
		{0x0400, 6.1035156e-5}, // min normal (2^-14)
		{0x0001, 5.9604645e-8}, // min subnormal (2^-24)
		{0x7c00, float32(math.Inf(1))},
		{0xfc00, float32(math.Inf(-1))},
	}
	for _, tc := range cases {
		got := float16ToFloat32(tc.bits)
		if math.IsInf(float64(tc.want), 0) {
			if got != tc.want {
				t.Errorf("0x%04x: got %v, want %v", tc.bits, got, tc.want)
			}
			continue
		}
		if tc.want == 0 {
			if got != 0 || math.Signbit(float64(got)) != math.Signbit(float64(tc.want)) {
				t.Errorf("0x%04x: got %v (sign=%v), want %v", tc.bits, got, math.Signbit(float64(got)), tc.want)
			}
			continue
		}
		if math.Abs(float64(got-tc.want)) > 1e-10 {
			t.Errorf("0x%04x: got %v, want %v", tc.bits, got, tc.want)
		}
	}
	if !math.IsNaN(float64(float16ToFloat32(0x7e00))) {
		t.Error("expected NaN for 0x7e00")
	}
}

func TestLoadRuntimeSmoke(t *testing.T) {
	path := os.Getenv("ATROPOS_ONNXRUNTIME_PATH")
	if path == "" {
		t.Skip("set ATROPOS_ONNXRUNTIME_PATH to run runtime smoke test")
	}
	rt, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	t.Logf("loaded onnxruntime %s (CUDA=%v DirectML=%v)", rt.Version(), rt.HasCUDA(), rt.HasDirectML())
	env, err := rt.NewEnv(LogWarning, "atropos-test")
	if err != nil {
		t.Fatalf("NewEnv: %v", err)
	}
	defer env.Release()

	fVal, err := rt.NewFloat32Tensor([]int64{1, 3}, []float32{1.5, -2.25, 4.0})
	if err != nil {
		t.Fatalf("NewFloat32Tensor: %v", err)
	}
	defer fVal.Release()
	gotF, shape, err := fVal.ToFloat32()
	if err != nil {
		t.Fatalf("ToFloat32: %v", err)
	}
	if len(shape) != 2 || shape[0] != 1 || shape[1] != 3 || gotF[0] != 1.5 || gotF[1] != -2.25 || gotF[2] != 4.0 {
		t.Fatalf("roundtrip mismatch: shape=%v data=%v", shape, gotF)
	}

	iVal, err := rt.NewInt64Tensor([]int64{1, 2}, []int64{49406, 49407})
	if err != nil {
		t.Fatalf("NewInt64Tensor: %v", err)
	}
	defer iVal.Release()
	gotI, _, err := iVal.ToFloat32()
	if err != nil {
		t.Fatalf("int64 ToFloat32: %v", err)
	}
	if gotI[0] != 49406 || gotI[1] != 49407 {
		t.Fatalf("int64 roundtrip mismatch: %v", gotI)
	}
}
