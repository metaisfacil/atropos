// Package sam3 implements in-process SAM3 ("sam3-image") text-prompted
// segmentation on top of internal/onnxrt, including first-use download of the
// ONNX Runtime shared library and SAM3 ONNX model weights.
package sam3

import (
	"archive/zip"
	"compress/flate"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"atropos/internal/onnxrt"
)

const (
	// ORTVersion is the ONNX Runtime NuGet package version downloaded on first use.
	ORTVersion = "1.24.4"
	// DirectMLVersion is the Microsoft.AI.DirectML NuGet package version paired with ORTVersion.
	DirectMLVersion = "1.15.4"

	sam3ReleaseBase = "https://github.com/jamjamjon/assets/releases/download/sam3/"
	nugetBase       = "https://api.nuget.org/v3-flatcontainer/"
)

// DefaultPrompts mirrors kropp's sam3-fg default flatbed-scan object prompts.
var DefaultPrompts = []string{"photo", "document", "card", "booklet", "leaflet", "disc"}

// Progress describes the current stage of a download, model load, or detection.
type Progress struct {
	Stage string // human readable stage name
	Done  int64  // bytes or steps completed
	Total int64  // 0 = indeterminate
}

// Config configures SAM3 asset locations, model precision, and execution device.
type Config struct {
	// Dir is the asset root directory; empty selects DefaultDir().
	Dir string
	// Precision selects the ONNX quantization: "q8" (default), "fp16", "fp32", "q4f16".
	Precision string
	// Device selects the execution provider: "auto" (default: CUDA -> DirectML -> CPU),
	// "cuda", "dml" (or "directml"), or "cpu".
	Device string
	// RuntimePath optionally points to an existing ONNX Runtime shared library.
	// Empty checks env ATROPOS_ONNXRUNTIME_PATH, then the auto-downloaded runtime.
	RuntimePath string
}

// DefaultConfig returns the default SAM3 configuration (q8 precision, device
// from ATROPOS_SAM3_DEVICE or "auto").
func DefaultConfig() Config {
	dev := strings.TrimSpace(os.Getenv("ATROPOS_SAM3_DEVICE"))
	if dev == "" {
		dev = "auto"
	}
	prec := strings.TrimSpace(os.Getenv("ATROPOS_SAM3_PRECISION"))
	if prec == "" {
		prec = "q8"
	}
	return Config{
		Precision: prec,
		Device:    dev,
	}
}

// DefaultDir returns the default on-disk cache directory for SAM3 assets.
func DefaultDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "atropos", "sam3"), nil
}

// AssetStatus reports whether the ONNX Runtime and SAM3 model files are ready.
type AssetStatus struct {
	Ready        bool
	Dir          string
	Missing      []string // human-readable names of missing files
	MissingBytes int64    // approximate download bytes still required (0 when Ready)
}

type assetSpec struct {
	label         string // human-readable name for UI/progress
	localPath     string // destination path on disk
	url           string // direct file URL or nupkg URL
	zipEntry      string // if non-empty, extract this single entry from the zip at url
	approxBytes   int64  // approximate network download size
	expectedBytes int64  // exact expected on-disk size if known (0 = unknown)
}

type modelFileTable struct {
	visionName  string
	visionSize  int64
	textName    string
	textSize    int64
	decoderName string
	decoderSize int64
}

var precisionFiles = map[string]modelFileTable{
	"q8": {
		visionName:  "vision-encoder-q8.onnx",
		visionSize:  498348929,
		textName:    "text-encoder-q8.onnx",
		textSize:    354865834,
		decoderName: "geo-encoder-mask-decoder-q8.onnx",
		decoderSize: 33594091,
	},
	"fp16": {
		visionName:  "vision-encoder-fp16.onnx",
		visionSize:  920476220,
		textName:    "text-encoder-fp16.onnx",
		textSize:    706777044,
		decoderName: "geo-encoder-mask-decoder-fp16.onnx",
		decoderSize: 64774481,
	},
	"fp32": {
		visionName:  "vision-encoder.onnx",
		visionSize:  1840414607,
		textName:    "text-encoder.onnx",
		textSize:    1413177890,
		decoderName: "geo-encoder-mask-decoder.onnx",
		decoderSize: 129171356,
	},
	"q4f16": {
		visionName:  "vision-encoder-q4f16.onnx",
		visionSize:  288364335,
		textName:    "text-encoder-q4f16.onnx",
		textSize:    277048388,
		decoderName: "geo-encoder-mask-decoder-q4f16.onnx",
		decoderSize: 25981463,
	},
}

const (
	vocabSizeBytes  = 862328
	mergesSizeBytes = 524619

	orientDetModelURL      = "https://huggingface.co/PaddlePaddle/PP-OCRv6_small_det_onnx/resolve/main/inference.onnx"
	orientTextlineModelURL = "https://huggingface.co/marsena/paddleocr-onnx-models/resolve/06c3603ca8002e22e1f41d47c1aae0a251b4d940/PP-LCNet_x1_0_textline_ori_infer.onnx"
	orientDocModelURL      = "https://huggingface.co/marsena/paddleocr-onnx-models/resolve/06c3603ca8002e22e1f41d47c1aae0a251b4d940/PP-LCNet_x1_0_doc_ori_infer.onnx"

	orientDetSizeBytes      = 9_880_512
	orientTextlineSizeBytes = 6_772_806
	orientDocSizeBytes      = 6_783_057
)

func (c Config) resolved() (dir, precision, device, explicitRT string, err error) {
	dir = strings.TrimSpace(c.Dir)
	if dir == "" {
		dir, err = DefaultDir()
		if err != nil {
			return "", "", "", "", fmt.Errorf("resolve SAM3 cache directory: %w", err)
		}
	}
	precision = strings.ToLower(strings.TrimSpace(c.Precision))
	if precision == "" {
		precision = "q8"
	}
	if _, ok := precisionFiles[precision]; !ok {
		return "", "", "", "", fmt.Errorf("unsupported SAM3 precision %q (want q8, fp16, fp32, or q4f16)", precision)
	}
	device = strings.ToLower(strings.TrimSpace(c.Device))
	if device == "" {
		device = "auto"
	}
	explicitRT = strings.TrimSpace(c.RuntimePath)
	if explicitRT == "" {
		explicitRT = strings.TrimSpace(os.Getenv("ATROPOS_ONNXRUNTIME_PATH"))
	}
	return dir, precision, device, explicitRT, nil
}

type resolvedPaths struct {
	dir         string
	precision   string
	device      string
	runtimePath string
	visionPath  string
	textPath    string
	decoderPath string
	vocabPath   string
	mergesPath  string
	assets      []assetSpec
	runtimeErr  error // non-nil if auto-download runtime is unsupported on this OS/arch
}

func resolvePaths(cfg Config) (resolvedPaths, error) {
	dir, precision, device, explicitRT, err := cfg.resolved()
	if err != nil {
		return resolvedPaths{}, err
	}
	tbl := precisionFiles[precision]
	modelDir := filepath.Join(dir, "models", precision)
	tokDir := filepath.Join(dir, "models", "tokenizer")
	rtDir := filepath.Join(dir, "runtime", ORTVersion)

	p := resolvedPaths{
		dir:         dir,
		precision:   precision,
		device:      device,
		visionPath:  filepath.Join(modelDir, tbl.visionName),
		textPath:    filepath.Join(modelDir, tbl.textName),
		decoderPath: filepath.Join(modelDir, tbl.decoderName),
		vocabPath:   filepath.Join(tokDir, "vocab.json"),
		mergesPath:  filepath.Join(tokDir, "merges.txt"),
	}

	if explicitRT != "" {
		p.runtimePath = explicitRT
	} else {
		p.runtimePath = filepath.Join(rtDir, onnxrt.LibraryName)
		rtSpecs, rtErr := runtimeAssets(rtDir)
		p.runtimeErr = rtErr
		p.assets = append(p.assets, rtSpecs...)
	}

	p.assets = append(p.assets,
		assetSpec{
			label:         "tokenizer vocabulary",
			localPath:     p.vocabPath,
			url:           sam3ReleaseBase + "vocab.json",
			approxBytes:   vocabSizeBytes,
			expectedBytes: vocabSizeBytes,
		},
		assetSpec{
			label:         "tokenizer merges",
			localPath:     p.mergesPath,
			url:           sam3ReleaseBase + "merges.txt",
			approxBytes:   mergesSizeBytes,
			expectedBytes: mergesSizeBytes,
		},
		assetSpec{
			label:         "mask decoder",
			localPath:     p.decoderPath,
			url:           sam3ReleaseBase + tbl.decoderName,
			approxBytes:   tbl.decoderSize,
			expectedBytes: tbl.decoderSize,
		},
		assetSpec{
			label:         "text encoder",
			localPath:     p.textPath,
			url:           sam3ReleaseBase + tbl.textName,
			approxBytes:   tbl.textSize,
			expectedBytes: tbl.textSize,
		},
		assetSpec{
			label:         "vision encoder",
			localPath:     p.visionPath,
			url:           sam3ReleaseBase + tbl.visionName,
			approxBytes:   tbl.visionSize,
			expectedBytes: tbl.visionSize,
		},
	)
	return p, nil
}

func runtimeAssets(rtDir string) ([]assetSpec, error) {
	ortDMLURL := fmt.Sprintf("%smicrosoft.ml.onnxruntime.directml/%s/microsoft.ml.onnxruntime.directml.%s.nupkg", nugetBase, ORTVersion, ORTVersion)
	dmlURL := fmt.Sprintf("%smicrosoft.ai.directml/%s/microsoft.ai.directml.%s.nupkg", nugetBase, DirectMLVersion, DirectMLVersion)
	ortCPUURL := fmt.Sprintf("%smicrosoft.ml.onnxruntime/%s/microsoft.ml.onnxruntime.%s.nupkg", nugetBase, ORTVersion, ORTVersion)

	switch runtime.GOOS {
	case "windows":
		switch runtime.GOARCH {
		case "amd64":
			return []assetSpec{
				{
					label:         "ONNX Runtime",
					localPath:     filepath.Join(rtDir, "onnxruntime.dll"),
					url:           ortDMLURL,
					zipEntry:      "runtimes/win-x64/native/onnxruntime.dll",
					approxBytes:   6_200_000,
					expectedBytes: 17_328_152,
				},
				{
					label:         "DirectML runtime",
					localPath:     filepath.Join(rtDir, "DirectML.dll"),
					url:           dmlURL,
					zipEntry:      "bin/x64-win/DirectML.dll",
					approxBytes:   9_332_741,
					expectedBytes: 18_527_776,
				},
			}, nil
		case "arm64":
			return []assetSpec{
				{
					label:         "ONNX Runtime",
					localPath:     filepath.Join(rtDir, "onnxruntime.dll"),
					url:           ortDMLURL,
					zipEntry:      "runtimes/win-arm64/native/onnxruntime.dll",
					approxBytes:   6_300_000,
					expectedBytes: 17_546_784,
				},
				{
					label:         "DirectML runtime",
					localPath:     filepath.Join(rtDir, "DirectML.dll"),
					url:           dmlURL,
					zipEntry:      "bin/arm64-win/DirectML.dll",
					approxBytes:   9_202_115,
					expectedBytes: 18_444_832,
				},
			}, nil
		}
	case "linux":
		switch runtime.GOARCH {
		case "amd64":
			return []assetSpec{{
				label:         "ONNX Runtime",
				localPath:     filepath.Join(rtDir, "libonnxruntime.so"),
				url:           ortCPUURL,
				zipEntry:      "runtimes/linux-x64/native/libonnxruntime.so",
				approxBytes:   7_950_245,
				expectedBytes: 22_159_232,
			}}, nil
		case "arm64":
			return []assetSpec{{
				label:         "ONNX Runtime",
				localPath:     filepath.Join(rtDir, "libonnxruntime.so"),
				url:           ortCPUURL,
				zipEntry:      "runtimes/linux-arm64/native/libonnxruntime.so",
				approxBytes:   6_977_175,
				expectedBytes: 18_625_376,
			}}, nil
		}
	case "darwin":
		if runtime.GOARCH == "arm64" {
			return []assetSpec{{
				label:         "ONNX Runtime",
				localPath:     filepath.Join(rtDir, "libonnxruntime.dylib"),
				url:           ortCPUURL,
				zipEntry:      "runtimes/osx-arm64/native/libonnxruntime.dylib",
				approxBytes:   9_742_969,
				expectedBytes: 35_451_632,
			}}, nil
		}
	}
	return nil, fmt.Errorf("automatic ONNX Runtime download is not supported on %s/%s; install ONNX Runtime >= 1.%d and set ATROPOS_ONNXRUNTIME_PATH", runtime.GOOS, runtime.GOARCH, onnxrt.APIVersion)
}

func filePresent(path string, expected int64) bool {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() || st.Size() <= 0 {
		return false
	}
	if expected > 0 && st.Size() != expected {
		return false
	}
	return true
}

// CheckAssets reports which runtime and model files are missing for cfg.
func CheckAssets(cfg Config) AssetStatus {
	p, err := resolvePaths(cfg)
	if err != nil {
		return AssetStatus{Ready: false, Missing: []string{err.Error()}}
	}
	return checkAssetSpecs(cfg, p.dir, p.runtimePath, p.runtimeErr, p.assets)
}

type resolvedOrientPaths struct {
	dir          string
	device       string
	runtimePath  string
	detPath      string
	textlinePath string
	docPath      string
	assets       []assetSpec
	runtimeErr   error
}

func resolveOrientPaths(cfg Config) (resolvedOrientPaths, error) {
	dir, _, device, explicitRT, err := cfg.resolved()
	if err != nil {
		return resolvedOrientPaths{}, err
	}
	orientDir := filepath.Join(dir, "models", "orient")
	rtDir := filepath.Join(dir, "runtime", ORTVersion)

	p := resolvedOrientPaths{
		dir:          dir,
		device:       device,
		detPath:      filepath.Join(orientDir, "ppocrv6_small_det.onnx"),
		textlinePath: filepath.Join(orientDir, "pp_lcnet_textline_ori.onnx"),
		docPath:      filepath.Join(orientDir, "pp_lcnet_doc_ori.onnx"),
	}
	if explicitRT != "" {
		p.runtimePath = explicitRT
	} else {
		p.runtimePath = filepath.Join(rtDir, onnxrt.LibraryName)
		rtSpecs, rtErr := runtimeAssets(rtDir)
		p.runtimeErr = rtErr
		p.assets = append(p.assets, rtSpecs...)
	}
	p.assets = append(p.assets,
		assetSpec{
			label:       "text detector",
			localPath:   p.detPath,
			url:         orientDetModelURL,
			approxBytes: orientDetSizeBytes,
			// Upstream ref is main; validate via HTTP Content-Length rather than a hardcoded byte count.
			expectedBytes: 0,
		},
		assetSpec{
			label:         "textline orientation model",
			localPath:     p.textlinePath,
			url:           orientTextlineModelURL,
			approxBytes:   orientTextlineSizeBytes,
			expectedBytes: orientTextlineSizeBytes,
		},
		assetSpec{
			label:         "document orientation model",
			localPath:     p.docPath,
			url:           orientDocModelURL,
			approxBytes:   orientDocSizeBytes,
			expectedBytes: orientDocSizeBytes,
		},
	)
	return p, nil
}

// CheckOrientAssets reports whether the ONNX Runtime and auto-rotation models
// (PP-OCRv6 text detector, PP-LCNet textline & document orientation classifiers)
// are present on disk.
func CheckOrientAssets(cfg Config) AssetStatus {
	p, err := resolveOrientPaths(cfg)
	if err != nil {
		return AssetStatus{Ready: false, Missing: []string{err.Error()}}
	}
	return checkAssetSpecs(cfg, p.dir, p.runtimePath, p.runtimeErr, p.assets)
}

// OrientModelsApproxBytes returns the combined approximate download size of
// the three orientation ONNX models (excluding ONNX Runtime itself).
func OrientModelsApproxBytes() int64 {
	return orientDetSizeBytes + orientTextlineSizeBytes + orientDocSizeBytes
}

func checkAssetSpecs(cfg Config, dir, runtimePath string, runtimeErr error, assets []assetSpec) AssetStatus {
	status := AssetStatus{Dir: dir}
	if cfg.RuntimePath != "" || strings.TrimSpace(os.Getenv("ATROPOS_ONNXRUNTIME_PATH")) != "" {
		if !filePresent(runtimePath, 0) {
			status.Missing = append(status.Missing, "ONNX Runtime ("+runtimePath+")")
		}
	} else if runtimeErr != nil {
		status.Missing = append(status.Missing, "ONNX Runtime")
	}
	for _, a := range assets {
		if !filePresent(a.localPath, a.expectedBytes) {
			status.Missing = append(status.Missing, a.label)
			status.MissingBytes += a.approxBytes
		}
	}
	status.Ready = len(status.Missing) == 0
	return status
}

// EnsureAssets downloads any missing ONNX Runtime and SAM3 model files.
// Downloads are atomic (.part then rename) and honour ctx cancellation.
func EnsureAssets(ctx context.Context, cfg Config, progress func(Progress)) error {
	p, err := resolvePaths(cfg)
	if err != nil {
		return err
	}
	return ensureAssetSpecs(ctx, cfg, p.runtimePath, p.runtimeErr, p.assets, progress)
}

// EnsureOrientAssets downloads any missing ONNX Runtime and auto-rotation model
// files. Downloads are atomic (.part then rename) and honour ctx cancellation.
func EnsureOrientAssets(ctx context.Context, cfg Config, progress func(Progress)) error {
	p, err := resolveOrientPaths(cfg)
	if err != nil {
		return err
	}
	return ensureAssetSpecs(ctx, cfg, p.runtimePath, p.runtimeErr, p.assets, progress)
}

func ensureAssetSpecs(ctx context.Context, cfg Config, runtimePath string, runtimeErr error, assets []assetSpec, progress func(Progress)) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.RuntimePath != "" || strings.TrimSpace(os.Getenv("ATROPOS_ONNXRUNTIME_PATH")) != "" {
		if !filePresent(runtimePath, 0) {
			return fmt.Errorf("configured ONNX Runtime library not found: %s", runtimePath)
		}
	} else if runtimeErr != nil {
		return runtimeErr
	}

	var missing []assetSpec
	var totalBytes int64
	for _, a := range assets {
		if !filePresent(a.localPath, a.expectedBytes) {
			missing = append(missing, a)
			totalBytes += a.approxBytes
		}
	}
	if len(missing) == 0 {
		return nil
	}

	client := &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ResponseHeaderTimeout: 30 * time.Second,
			IdleConnTimeout:       60 * time.Second,
		},
	}

	var completedBefore int64
	for i, a := range missing {
		if err := ctx.Err(); err != nil {
			return err
		}
		stage := fmt.Sprintf("Downloading %s (%d/%d)…", a.label, i+1, len(missing))
		emit := func(fileDone, fileTotal int64) {
			if progress == nil {
				return
			}
			// Keep the cumulative bar monotonic even if the server's actual
			// compressed size differs slightly from approxBytes.
			estTotal := totalBytes
			if fileTotal > 0 {
				estTotal = totalBytes - a.approxBytes + fileTotal
			}
			done := completedBefore + fileDone
			if estTotal > 0 && done > estTotal {
				done = estTotal
			}
			progress(Progress{Stage: stage, Done: done, Total: estTotal})
		}
		emit(0, a.approxBytes)

		var dlErr error
		if a.zipEntry != "" {
			dlErr = downloadZipEntry(ctx, client, a.url, a.zipEntry, a.localPath, emit)
		} else {
			dlErr = downloadDirectFile(ctx, client, a.url, a.localPath, a.expectedBytes, emit)
		}
		if dlErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("download %s: %w", a.label, dlErr)
		}
		emit(a.approxBytes, a.approxBytes)
		completedBefore += a.approxBytes
	}
	return nil
}

func downloadDirectFile(ctx context.Context, client *http.Client, url, dest string, expectedBytes int64, onBytes func(done, total int64)) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "atropos-sam3")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %s from %s", resp.Status, url)
	}
	total := resp.ContentLength
	if total <= 0 {
		total = expectedBytes
	}

	part := dest + ".part"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(part)
	}

	n, err := copyWithProgress(ctx, f, resp.Body, total, onBytes)
	if err != nil {
		cleanup()
		return err
	}
	if resp.ContentLength > 0 && n != resp.ContentLength {
		cleanup()
		return fmt.Errorf("incomplete download: got %d of %d bytes", n, resp.ContentLength)
	}
	if expectedBytes > 0 && n != expectedBytes {
		cleanup()
		return fmt.Errorf("unexpected file size: got %d bytes, expected %d", n, expectedBytes)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(part)
		return err
	}
	return replaceFile(part, dest)
}

var errRangeUnsupported = errors.New("server does not support HTTP range requests")

// downloadZipEntry extracts a single file from a remote zip archive. It reads
// only the central directory and the target entry's byte range via HTTP 206
// Range requests when supported, falling back to downloading the full archive
// to a temporary file otherwise.
func downloadZipEntry(ctx context.Context, client *http.Client, url, entryName, dest string, onBytes func(done, total int64)) error {
	err := downloadZipEntryRange(ctx, client, url, entryName, dest, onBytes)
	if err == nil || !errors.Is(err, errRangeUnsupported) {
		return err
	}
	return downloadZipEntryFull(ctx, client, url, entryName, dest, onBytes)
}

func downloadZipEntryRange(ctx context.Context, client *http.Client, url, entryName, dest string, onBytes func(done, total int64)) error {
	rr, err := newHTTPRangeReader(ctx, client, url)
	if err != nil {
		return err
	}
	zr, err := zip.NewReader(rr, rr.size)
	if err != nil {
		if rr.rangeUnsupported {
			return errRangeUnsupported
		}
		return err
	}
	var target *zip.File
	for _, f := range zr.File {
		if f.Name == entryName {
			target = f
			break
		}
	}
	if target == nil {
		return fmt.Errorf("zip entry %q not found in %s", entryName, url)
	}
	dataOff, err := target.DataOffset()
	if err != nil {
		if rr.rangeUnsupported {
			return errRangeUnsupported
		}
		return err
	}
	compSize := int64(target.CompressedSize64)
	if compSize <= 0 {
		return fmt.Errorf("zip entry %q has empty compressed payload", entryName)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rr.resolvedURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "atropos-sam3")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", dataOff, dataOff+compSize-1))
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		return errRangeUnsupported
	}

	// Track progress on the compressed network stream so the percentage aligns
	// cleanly with the bytes actually downloaded.
	pr := &progressReader{ctx: ctx, r: resp.Body, total: compSize, onBytes: onBytes}
	var src io.Reader
	switch target.Method {
	case zip.Store:
		src = pr
	case zip.Deflate:
		fr := flate.NewReader(pr)
		defer fr.Close()
		src = fr
	default:
		return fmt.Errorf("unsupported zip compression method %d for %q", target.Method, entryName)
	}

	return writeVerifiedEntry(ctx, src, dest, target.UncompressedSize64, target.CRC32)
}

func downloadZipEntryFull(ctx context.Context, client *http.Client, url, entryName, dest string, onBytes func(done, total int64)) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), "sam3-dl-*.zip")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		_ = tmp.Close()
		return err
	}
	req.Header.Set("User-Agent", "atropos-sam3")
	resp, err := client.Do(req)
	if err != nil {
		_ = tmp.Close()
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = tmp.Close()
		return fmt.Errorf("HTTP %s from %s", resp.Status, url)
	}
	n, err := copyWithProgress(ctx, tmp, resp.Body, resp.ContentLength, onBytes)
	if err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	zr, err := zip.OpenReader(tmpPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	_ = n
	for _, f := range zr.File {
		if f.Name == entryName {
			rc, err := f.Open()
			if err != nil {
				return err
			}
			defer rc.Close()
			return writeVerifiedEntry(ctx, rc, dest, f.UncompressedSize64, f.CRC32)
		}
	}
	return fmt.Errorf("zip entry %q not found in %s", entryName, url)
}

func writeVerifiedEntry(ctx context.Context, src io.Reader, dest string, wantSize uint64, wantCRC uint32) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	part := dest + ".part"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(part)
	}
	hasher := crc32.NewIEEE()
	n, err := copyWithProgress(ctx, io.MultiWriter(f, hasher), src, 0, nil)
	if err != nil {
		cleanup()
		return err
	}
	if uint64(n) != wantSize {
		cleanup()
		return fmt.Errorf("extracted size mismatch: got %d, want %d", n, wantSize)
	}
	if gotCRC := hasher.Sum32(); gotCRC != wantCRC {
		cleanup()
		return fmt.Errorf("CRC32 mismatch: got 0x%08x, want 0x%08x", gotCRC, wantCRC)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(part)
		return err
	}
	return replaceFile(part, dest)
}

func replaceFile(part, dest string) error {
	if err := os.Rename(part, dest); err == nil {
		return nil
	}
	// On Windows os.Rename fails if dest already exists.
	_ = os.Remove(dest)
	if err := os.Rename(part, dest); err != nil {
		_ = os.Remove(part)
		return err
	}
	return nil
}

func copyWithProgress(ctx context.Context, dst io.Writer, src io.Reader, total int64, onBytes func(done, total int64)) (int64, error) {
	buf := make([]byte, 64*1024)
	var written int64
	var lastEmit time.Time
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		nr, rerr := src.Read(buf)
		if nr > 0 {
			nw, werr := dst.Write(buf[:nr])
			written += int64(nw)
			if werr != nil {
				return written, werr
			}
			if nw != nr {
				return written, io.ErrShortWrite
			}
			if onBytes != nil && (time.Since(lastEmit) >= 80*time.Millisecond || rerr == io.EOF) {
				lastEmit = time.Now()
				onBytes(written, total)
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				if onBytes != nil {
					onBytes(written, total)
				}
				return written, nil
			}
			return written, rerr
		}
	}
}

type progressReader struct {
	ctx      context.Context
	r        io.Reader
	total    int64
	done     int64
	lastEmit time.Time
	onBytes  func(done, total int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := p.r.Read(b)
	if n > 0 {
		p.done += int64(n)
		if p.onBytes != nil && (time.Since(p.lastEmit) >= 80*time.Millisecond || err == io.EOF) {
			p.lastEmit = time.Now()
			p.onBytes(p.done, p.total)
		}
	}
	return n, err
}

// httpRangeReader implements io.ReaderAt over HTTP byte ranges with a small
// chunk cache so archive/zip can read central directories in 1–2 round trips.
type httpRangeReader struct {
	ctx              context.Context
	client           *http.Client
	resolvedURL      string
	size             int64
	rangeUnsupported bool

	cacheOff  int64
	cacheData []byte
}

func newHTTPRangeReader(ctx context.Context, client *http.Client, url string) (*httpRangeReader, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "atropos-sam3")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength <= 0 {
		return nil, errRangeUnsupported
	}
	finalURL := url
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	return &httpRangeReader{
		ctx:         ctx,
		client:      client,
		resolvedURL: finalURL,
		size:        resp.ContentLength,
	}, nil
}

func (r *httpRangeReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= r.size {
		return 0, io.EOF
	}
	want := int64(len(p))
	if off+want > r.size {
		want = r.size - off
	}
	if want == 0 {
		return 0, nil
	}

	// Serve from cached chunk if fully covered.
	if len(r.cacheData) > 0 && off >= r.cacheOff && off+want <= r.cacheOff+int64(len(r.cacheData)) {
		start := off - r.cacheOff
		copy(p[:want], r.cacheData[start:start+want])
		if want < int64(len(p)) {
			return int(want), io.EOF
		}
		return int(want), nil
	}

	// Fetch at least 64 KiB so consecutive zip central-directory reads hit cache.
	const minChunk = 64 * 1024
	fetchStart := off
	fetchLen := want
	if fetchLen < minChunk {
		fetchLen = minChunk
		if fetchStart+fetchLen > r.size {
			fetchStart = max(int64(0), r.size-fetchLen)
			fetchLen = r.size - fetchStart
		}
	}
	fetchEnd := fetchStart + fetchLen - 1

	req, err := http.NewRequestWithContext(r.ctx, http.MethodGet, r.resolvedURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "atropos-sam3")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", fetchStart, fetchEnd))
	resp, err := r.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		r.rangeUnsupported = true
		return 0, errRangeUnsupported
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, err
	}
	r.cacheOff = fetchStart
	r.cacheData = data

	start := off - fetchStart
	if start < 0 || start >= int64(len(data)) {
		return 0, io.ErrUnexpectedEOF
	}
	avail := int64(len(data)) - start
	n := min(want, avail)
	copy(p[:n], data[start:start+n])
	if n < int64(len(p)) {
		return int(n), io.EOF
	}
	return int(n), nil
}

// DeleteResult summarizes an on-disk SAM3 asset cleanup pass.
type DeleteResult struct {
	RemovedBytes   int64
	RemainingBytes int64
	RuntimeLocked  bool
}

func resolveCacheDir(cfg Config) (string, error) {
	if dir := strings.TrimSpace(cfg.Dir); dir != "" {
		return dir, nil
	}
	return DefaultDir()
}

// CachedBytes returns the total size in bytes of files stored under the SAM3
// models and runtime subdirectories of cfg's cache directory.
func CachedBytes(cfg Config) int64 {
	dir, err := resolveCacheDir(cfg)
	if err != nil || dir == "" {
		return 0
	}
	var total int64
	for _, sub := range []string{"models", "runtime"} {
		root := filepath.Join(dir, sub)
		_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return nil
			}
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
			return nil
		})
	}
	return total
}

func removeAssetSubtree(root string) (removed, remaining int64, firstErr error) {
	if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
		return 0, 0, nil
	}
	var dirs []string
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if firstErr == nil {
				firstErr = err
			}
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		var size int64
		if info, infoErr := d.Info(); infoErr == nil {
			size = info.Size()
		}
		if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			remaining += size
			if firstErr == nil {
				firstErr = rmErr
			}
		} else {
			removed += size
		}
		return nil
	})
	if walkErr != nil && firstErr == nil {
		firstErr = walkErr
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = os.Remove(dirs[i])
	}
	return removed, remaining, firstErr
}

// DeleteAssets removes locally cached SAM3 model weights, tokenizer files,
// auto-rotation models, and ONNX Runtime libraries from cfg's cache directory.
// Callers should close any open Model / Orienter sessions first so model files
// are unlocked. If the OS keeps loaded runtime shared libraries locked (such as
// onnxruntime.dll on Windows), model files are still removed and RuntimeLocked
// is reported as true without failing the cleanup.
func DeleteAssets(cfg Config) (DeleteResult, error) {
	dir, err := resolveCacheDir(cfg)
	if err != nil {
		return DeleteResult{}, fmt.Errorf("resolve SAM3 cache directory: %w", err)
	}
	var res DeleteResult
	modRemoved, modRemaining, modErr := removeAssetSubtree(filepath.Join(dir, "models"))
	res.RemovedBytes += modRemoved
	res.RemainingBytes += modRemaining

	rtRemoved, rtRemaining, rtErr := removeAssetSubtree(filepath.Join(dir, "runtime"))
	res.RemovedBytes += rtRemoved
	res.RemainingBytes += rtRemaining
	if rtRemaining > 0 || rtErr != nil {
		res.RuntimeLocked = true
	}

	// Remove the cache directory itself only if completely empty.
	_ = os.Remove(dir)

	if modErr != nil {
		return res, fmt.Errorf("removing SAM3 models: %w", modErr)
	}
	return res, nil
}
