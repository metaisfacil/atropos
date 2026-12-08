package sam3

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"atropos/internal/raster"
)

func TestTokenizerSyntheticBPE(t *testing.T) {
	vocab := map[string]int64{
		"a</w>":          10,
		"p":              11,
		"h":              12,
		"o":              13,
		"t":              14,
		"ph":             15,
		"pho":            16,
		"to</w>":         17,
		"photo</w>":      18,
		"o</w>":          19,
		"'s</w>":         20,
		"<|startoftext|>": clipBOSID,
		"<|endoftext|>":   clipEOSID,
	}
	vb, _ := json.Marshal(vocab)
	merges := strings.Join([]string{
		"#version: 0.2",
		"p h",
		"ph o",
		"t o</w>",
		"pho to</w>",
		"' s</w>",
	}, "\n")
	tok, err := LoadTokenizerFromBytes(vb, []byte(merges))
	if err != nil {
		t.Fatalf("LoadTokenizerFromBytes: %v", err)
	}

	ids, mask := tok.Encode("  A   Photo's ")
	want := []int64{clipBOSID, 10, 18, 20, clipEOSID}
	if len(ids) != clipMaxLength || len(mask) != clipMaxLength {
		t.Fatalf("lengths = (%d,%d), want 32", len(ids), len(mask))
	}
	if !reflect.DeepEqual(ids[:len(want)], want) {
		t.Fatalf("ids prefix = %v, want %v", ids[:len(want)], want)
	}
	for i := 0; i < len(want); i++ {
		if mask[i] != 1 {
			t.Fatalf("mask[%d] = %d, want 1", i, mask[i])
		}
	}
	for i := len(want); i < clipMaxLength; i++ {
		if ids[i] != clipPadID || mask[i] != 0 {
			t.Fatalf("pad[%d] = (%d,%d), want (%d,0)", i, ids[i], mask[i], clipPadID)
		}
	}
}

func TestTokenizerGolden(t *testing.T) {
	// Golden vectors generated directly from HuggingFace tokenizers 0.21.0
	// on SAM3's tokenizer.json (padding=32 pad_id=49407, truncation=32).
	tok := loadRealTokenizerIfPresent(t)
	if tok == nil {
		t.Skip("real SAM3 vocab/merges not present on disk")
	}
	cases := []struct {
		text string
		want []int64
	}{
		{"", []int64{49406, 49407}},
		{"photo", []int64{49406, 1125, 49407}},
		{"document", []int64{49406, 15121, 49407}},
		{"card", []int64{49406, 2601, 49407}},
		{"booklet", []int64{49406, 27405, 49407}},
		{"leaflet", []int64{49406, 38289, 49407}},
		{"disc", []int64{49406, 10712, 49407}},
		{"a red car", []int64{49406, 320, 736, 1615, 49407}},
		{"CD-ROM's cover", []int64{49406, 4480, 268, 19205, 568, 2202, 49407}},
		{"  Multiple   Spaces\t\nHere! ", []int64{49406, 6470, 9006, 763, 256, 49407}},
		{"caf\u00e9 na\u00efve r\u00e9sum\u00e9", []int64{49406, 15304, 1097, 35689, 563, 29106, 7054, 4166, 49407}},
		{"12345 67.89", []int64{49406, 272, 273, 274, 275, 276, 277, 278, 269, 279, 280, 49407}},
		{strings.Repeat("a ", 40) + "end", []int64{
			49406, 320, 320, 320, 320, 320, 320, 320, 320, 320, 320, 320, 320, 320, 320, 320,
			320, 320, 320, 320, 320, 320, 320, 320, 320, 320, 320, 320, 320, 320, 320, 49407,
		}},
	}
	for _, tc := range cases {
		ids, mask := tok.Encode(tc.text)
		n := len(tc.want)
		if !reflect.DeepEqual(ids[:n], tc.want) {
			t.Errorf("Encode(%q) ids[:%d] = %v, want %v", tc.text, n, ids[:n], tc.want)
		}
		for i := 0; i < clipMaxLength; i++ {
			wantMask := int64(0)
			if i < n {
				wantMask = 1
			}
			if mask[i] != wantMask {
				t.Errorf("Encode(%q) mask[%d] = %d, want %d", tc.text, i, mask[i], wantMask)
			}
			if i >= n && ids[i] != clipPadID {
				t.Errorf("Encode(%q) pad id[%d] = %d, want %d", tc.text, i, ids[i], clipPadID)
			}
		}
	}
}

func loadRealTokenizerIfPresent(t *testing.T) *Tokenizer {
	t.Helper()
	if dir, err := DefaultDir(); err == nil {
		vp := filepath.Join(dir, "models", "tokenizer", "vocab.json")
		mp := filepath.Join(dir, "models", "tokenizer", "merges.txt")
		if tok, err := LoadTokenizer(vp, mp); err == nil {
			return tok
		}
	}
	// Fallback: extract vocab+merges from tokenizer.json if present in TEMP\ortapi.
	tjPath := filepath.Join(os.TempDir(), "ortapi", "tokenizer.json")
	raw, err := os.ReadFile(tjPath)
	if err != nil {
		return nil
	}
	var parsed struct {
		Model struct {
			Vocab  map[string]int64 `json:"vocab"`
			Merges []any            `json:"merges"`
		} `json:"model"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Model.Vocab) == 0 {
		return nil
	}
	vb, _ := json.Marshal(parsed.Model.Vocab)
	var mb bytes.Buffer
	for _, m := range parsed.Model.Merges {
		switch v := m.(type) {
		case string:
			mb.WriteString(v)
			mb.WriteByte('\n')
		case []any:
			if len(v) == 2 {
				fmt.Fprintf(&mb, "%v %v\n", v[0], v[1])
			}
		}
	}
	tok, err := LoadTokenizerFromBytes(vb, mb.Bytes())
	if err != nil {
		t.Fatalf("load tokenizer from tokenizer.json: %v", err)
	}
	return tok
}

func TestPreprocessImageNormalization(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 16, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 16; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 0, G: 128, B: 255, A: 255})
		}
	}
	got := preprocessImage(img, 4, 4)
	if len(got) != 3*4*4 {
		t.Fatalf("len = %d, want 48", len(got))
	}
	plane := 16
	for i := 0; i < plane; i++ {
		if math.Abs(float64(got[i]-(-1.0))) > 1e-4 {
			t.Fatalf("R[%d] = %v, want -1", i, got[i])
		}
		wantG := float32(128.0/127.5 - 1.0)
		if math.Abs(float64(got[plane+i]-wantG)) > 1e-4 {
			t.Fatalf("G[%d] = %v, want %v", i, got[plane+i], wantG)
		}
		if math.Abs(float64(got[2*plane+i]-1.0)) > 1e-4 {
			t.Fatalf("B[%d] = %v, want 1", i, got[2*plane+i])
		}
	}
}

func TestDownloadZipEntryRangeAndFallback(t *testing.T) {
	// Build an in-memory zip with a large dummy entry and a target entry.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f1, _ := zw.Create("other/huge.bin")
	_, _ = f1.Write(bytes.Repeat([]byte{0xAB}, 256*1024))
	wantPayload := bytes.Repeat([]byte("hello-onnxruntime-dll-payload!"), 4096)
	f2, _ := zw.Create("runtimes/win-x64/native/onnxruntime.dll")
	_, _ = f2.Write(wantPayload)
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	archive := zipBuf.Bytes()

	t.Run("range-206", func(t *testing.T) {
		rangeCalls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Range") != "" {
				rangeCalls++
			}
			http.ServeContent(w, r, "pkg.nupkg", time.Unix(0, 0), bytes.NewReader(archive))
		}))
		defer srv.Close()

		dest := filepath.Join(t.TempDir(), "onnxruntime.dll")
		if err := downloadZipEntry(context.Background(), srv.Client(), srv.URL+"/pkg.nupkg", "runtimes/win-x64/native/onnxruntime.dll", dest, nil); err != nil {
			t.Fatalf("downloadZipEntry: %v", err)
		}
		got, err := os.ReadFile(dest)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if !bytes.Equal(got, wantPayload) {
			t.Fatalf("extracted payload mismatch (%d vs %d bytes)", len(got), len(wantPayload))
		}
		if rangeCalls == 0 {
			t.Fatal("expected HTTP Range requests to be used")
		}
	})

	t.Run("fallback-no-range", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Ignore Range header and always return 200.
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(archive)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(archive)
			}
		}))
		defer srv.Close()

		dest := filepath.Join(t.TempDir(), "onnxruntime.dll")
		if err := downloadZipEntry(context.Background(), srv.Client(), srv.URL+"/pkg.nupkg", "runtimes/win-x64/native/onnxruntime.dll", dest, nil); err != nil {
			t.Fatalf("downloadZipEntry fallback: %v", err)
		}
		got, err := os.ReadFile(dest)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if !bytes.Equal(got, wantPayload) {
			t.Fatalf("fallback payload mismatch (%d vs %d bytes)", len(got), len(wantPayload))
		}
	})
}

func TestCheckAssetsEmptyDir(t *testing.T) {
	dir := t.TempDir()
	st := CheckAssets(Config{Dir: dir, Precision: "q8"})
	if st.Ready {
		t.Fatal("expected Ready=false for empty dir")
	}
	if len(st.Missing) < 5 {
		t.Fatalf("expected at least 5 missing assets, got %v", st.Missing)
	}
	if st.MissingBytes < 800_000_000 {
		t.Fatalf("expected MissingBytes >= 800 MB for q8, got %d", st.MissingBytes)
	}
}

func TestCachedBytesAndDeleteAssets(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sam3")
	q8File := filepath.Join(dir, "models", "q8", "vision-encoder-q8.onnx")
	orientFile := filepath.Join(dir, "models", "orient", "inference.onnx")
	rtFile := filepath.Join(dir, "runtime", ORTVersion, "onnxruntime.dll")
	unrelatedFile := filepath.Join(dir, "keep-me.txt")

	for _, f := range []struct {
		path string
		size int
	}{
		{q8File, 4096},
		{orientFile, 2048},
		{rtFile, 1024},
		{unrelatedFile, 512},
	} {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", f.path, err)
		}
		if err := os.WriteFile(f.path, make([]byte, f.size), 0o644); err != nil {
			t.Fatalf("write %s: %v", f.path, err)
		}
	}

	cfg := Config{Dir: dir, Precision: "q8"}
	if got := CachedBytes(cfg); got != 4096+2048+1024 {
		t.Fatalf("CachedBytes = %d, want %d", got, 4096+2048+1024)
	}

	res, err := DeleteAssets(cfg)
	if err != nil {
		t.Fatalf("DeleteAssets: %v", err)
	}
	if res.RemovedBytes != 4096+2048+1024 || res.RemainingBytes != 0 || res.RuntimeLocked {
		t.Fatalf("unexpected DeleteResult: %+v", res)
	}
	if got := CachedBytes(cfg); got != 0 {
		t.Fatalf("CachedBytes after delete = %d, want 0", got)
	}
	// Unrelated user files outside models/ and runtime/ must not be deleted.
	if _, err := os.Stat(unrelatedFile); err != nil {
		t.Fatalf("expected unrelated file preserved: %v", err)
	}
	// Removing unrelated file and running DeleteAssets on an empty dir is a no-op.
	_ = os.Remove(unrelatedFile)
	if _, err := DeleteAssets(cfg); err != nil {
		t.Fatalf("second DeleteAssets: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected empty cache dir to be removed, stat err = %v", err)
	}
}

func TestDetectE2E(t *testing.T) {
	if os.Getenv("ATROPOS_SAM3_E2E") != "1" {
		t.Skip("set ATROPOS_SAM3_E2E=1 to download SAM3 models and run live ONNX Runtime inference")
	}
	ctx := context.Background()
	cfg := DefaultConfig()
	if dev := os.Getenv("ATROPOS_SAM3_TEST_DEVICE"); dev != "" {
		cfg.Device = dev
	}

	t0 := time.Now()
	if err := EnsureAssets(ctx, cfg, func(p Progress) {
		if p.Total > 0 {
			t.Logf("[assets] %s (%.1f / %.1f MB)", p.Stage, float64(p.Done)/(1<<20), float64(p.Total)/(1<<20))
		} else {
			t.Logf("[assets] %s", p.Stage)
		}
	}); err != nil {
		t.Fatalf("EnsureAssets: %v", err)
	}
	t.Logf("EnsureAssets done in %s", time.Since(t0).Round(time.Millisecond))

	// Download demo-kids.jpg (multi-object natural photo) to temp cache.
	demoPath := filepath.Join(os.TempDir(), "atropos-sam3-demo-kids.jpg")
	if _, err := os.Stat(demoPath); err != nil {
		resp, err := http.Get(sam3ReleaseBase + "demo-kids.jpg")
		if err != nil {
			t.Fatalf("download demo-kids.jpg: %v", err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read demo-kids.jpg: %v", err)
		}
		if err := os.WriteFile(demoPath, data, 0o644); err != nil {
			t.Fatalf("write demo-kids.jpg: %v", err)
		}
	}
	f, err := os.Open(demoPath)
	if err != nil {
		t.Fatalf("open demo image: %v", err)
	}
	defer f.Close()
	decoded, _, err := image.Decode(f)
	if err != nil {
		t.Fatalf("decode demo image: %v", err)
	}
	nrgba := raster.ToNRGBA(decoded)

	tLoad := time.Now()
	model, err := Load(ctx, cfg, func(p Progress) { t.Logf("[load] %s", p.Stage) })
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	defer model.Close()
	t.Logf("Loaded SAM3 on %s in %s", model.Device(), time.Since(tLoad).Round(time.Millisecond))

	prompts := []string{"person", "shoe"}
	tDet := time.Now()
	dets, err := model.Detect(ctx, nrgba, DetectOptions{Prompts: prompts, Confidence: 0.5}, nil)
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	t.Logf("Detect (%s, 2 prompts) -> %d detections in %s", model.Device(), len(dets), time.Since(tDet).Round(time.Millisecond))
	for i, d := range dets {
		fg := 0
		for _, v := range d.Mask.Logits {
			if v > 0 {
				fg++
			}
		}
		t.Logf("  [%d] prompt=%q score=%.3f box=[%.3f,%.3f,%.3f,%.3f] mask=%dx%d fg=%d",
			i, d.Prompt, d.Score, d.Box[0], d.Box[1], d.Box[2], d.Box[3], d.Mask.W, d.Mask.H, fg)
	}
	if len(dets) < 2 {
		t.Fatalf("expected multiple detections on demo-kids.jpg, got %d", len(dets))
	}

	// Benchmark 6 default prompts as well (exercises full sam3-fg prompt list).
	tSix := time.Now()
	dets6, err := model.Detect(ctx, nrgba, DetectOptions{Prompts: DefaultPrompts, Confidence: 0.5}, nil)
	if err != nil {
		t.Fatalf("Detect 6 prompts: %v", err)
	}
	t.Logf("Detect (%s, 6 default prompts) -> %d detections in %s", model.Device(), len(dets6), time.Since(tSix).Round(time.Millisecond))
}

func TestModelDeviceNonBlockingWhileDetectMutexHeld(t *testing.T) {
	m := &Model{}
	if got := m.Device(); got != "" {
		t.Fatalf("initial Device() = %q, want empty", got)
	}
	m.setDeviceLocked("DirectML")

	// Hold m.mu just as Model.Detect does across ONNX Runtime inference.
	m.mu.Lock()
	done := make(chan string, 1)
	go func() {
		done <- m.Device()
	}()
	select {
	case got := <-done:
		if got != "DirectML" {
			m.mu.Unlock()
			t.Fatalf("Device() while m.mu held = %q, want DirectML", got)
		}
	case <-time.After(500 * time.Millisecond):
		m.mu.Unlock()
		t.Fatal("Model.Device() blocked while Model.mu was held by inference")
	}

	// Verify concurrent fallback device updates and lock-free reads are race-free.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					d := m.Device()
					if d != "DirectML" && d != "CPU" {
						t.Errorf("unexpected Device() value %q", d)
						return
					}
				}
			}
		}()
	}
	for i := 0; i < 200; i++ {
		if i%2 == 0 {
			m.setDeviceLocked("CPU")
		} else {
			m.setDeviceLocked("DirectML")
		}
	}
	m.setDeviceLocked("CPU")
	close(stop)
	wg.Wait()
	m.mu.Unlock()

	if got := m.Device(); got != "CPU" {
		t.Fatalf("final Device() = %q, want CPU", got)
	}
}

func TestModelReleaseSessionsClearsUsableAndDevice(t *testing.T) {
	m := &Model{}
	m.setDeviceLocked("DirectML")
	m.usable.Store(true)
	if !m.Usable() || m.Device() != "DirectML" {
		t.Fatalf("expected usable DirectML model before release, got usable=%v device=%q", m.Usable(), m.Device())
	}

	// Simulate failed GPU->CPU fallback tearing down sessions via releaseSessionsLocked.
	m.mu.Lock()
	m.releaseSessionsLocked()
	m.mu.Unlock()

	if m.Usable() {
		t.Fatal("expected Usable() == false after releaseSessionsLocked")
	}
	if got := m.Device(); got != "" {
		t.Fatalf("expected Device() == \"\" after releaseSessionsLocked, got %q", got)
	}
}
