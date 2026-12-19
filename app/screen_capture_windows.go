//go:build windows

package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"syscall"
	"unsafe"
)

const (
	smCXScreen = 0
	smCYScreen = 1
	srcCopy    = 0x00CC0020
	dibRGBCols = 0

	defaultCaptureMaxWidth = 1280
	defaultCaptureQuality  = 75
)

var (
	capUser32 = syscall.NewLazyDLL("user32.dll")
	capGdi32  = syscall.NewLazyDLL("gdi32.dll")

	capProcGetForegroundWindow = capUser32.NewProc("GetForegroundWindow")
	capProcGetWindowRect       = capUser32.NewProc("GetWindowRect")
	capProcGetSystemMetrics    = capUser32.NewProc("GetSystemMetrics")
	capProcGetDC               = capUser32.NewProc("GetDC")
	capProcReleaseDC           = capUser32.NewProc("ReleaseDC")

	capProcCreateCompatibleDC     = capGdi32.NewProc("CreateCompatibleDC")
	capProcDeleteDC               = capGdi32.NewProc("DeleteDC")
	capProcCreateCompatibleBitmap = capGdi32.NewProc("CreateCompatibleBitmap")
	capProcSelectObject           = capGdi32.NewProc("SelectObject")
	capProcDeleteObject           = capGdi32.NewProc("DeleteObject")
	capProcBitBlt                 = capGdi32.NewProc("BitBlt")
	capProcGetDIBits              = capGdi32.NewProc("GetDIBits")
)

type capWinRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type capBitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type capBitmapInfo struct {
	BmiHeader capBitmapInfoHeader
	BmiColors [1]uint32
}

// ScreenCaptureResult holds an in-memory JPEG data URL captured from the Windows desktop.
// Zero temporary files are written to disk (ADR-017).
type ScreenCaptureResult struct {
	OK        bool   `json:"ok"`
	DataURL   string `json:"data_url"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	SizeBytes int    `json:"size_bytes"`
	Source    string `json:"source"` // "screen" | "window"
}

// CaptureDesktopScreen captures the primary desktop screen (or active foreground window when
// mode == "window" and the window bounds are valid) using Win32 GDI BitBlt + GetDIBits,
// scales it proportionally to width <= 1280px, and encodes it as JPEG (quality 75) entirely in RAM.
func CaptureDesktopScreen(mode string) (ScreenCaptureResult, error) {
	swR, _, _ := capProcGetSystemMetrics.Call(uintptr(smCXScreen))
	shR, _, _ := capProcGetSystemMetrics.Call(uintptr(smCYScreen))
	screenW, screenH := int(swR), int(shR)

	srcX, srcY := 0, 0
	capW, capH := screenW, screenH
	source := "screen"

	if strings.EqualFold(strings.TrimSpace(mode), "window") {
		hwnd, _, _ := capProcGetForegroundWindow.Call()
		if hwnd != 0 {
			var rc capWinRect
			ok, _, _ := capProcGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
			if ok != 0 {
				w := int(rc.Right - rc.Left)
				h := int(rc.Bottom - rc.Top)
				if w >= 200 && h >= 150 && w <= 8192 && h <= 8192 {
					srcX, srcY = int(rc.Left), int(rc.Top)
					capW, capH = w, h
					source = "window"
				}
			}
		}
	}

	if capW <= 0 || capH <= 0 || capW > 8192 || capH > 8192 {
		return ScreenCaptureResult{}, fmt.Errorf("无法获取当前桌面分辨率或分辨率超出安全上限，请确认桌面会话处于活动状态")
	}

	hdcScreen, _, _ := capProcGetDC.Call(0)
	if hdcScreen == 0 {
		return ScreenCaptureResult{}, fmt.Errorf("获取屏幕设备上下文失败")
	}
	defer capProcReleaseDC.Call(0, hdcScreen)

	hdcMem, _, _ := capProcCreateCompatibleDC.Call(hdcScreen)
	if hdcMem == 0 {
		return ScreenCaptureResult{}, fmt.Errorf("创建内存绘图上下文失败")
	}
	defer capProcDeleteDC.Call(hdcMem)

	hBitmap, _, _ := capProcCreateCompatibleBitmap.Call(hdcScreen, uintptr(capW), uintptr(capH))
	if hBitmap == 0 {
		return ScreenCaptureResult{}, fmt.Errorf("创建兼容位图失败")
	}
	defer capProcDeleteObject.Call(hBitmap)

	oldObj, _, _ := capProcSelectObject.Call(hdcMem, hBitmap)
	if oldObj == 0 || oldObj == ^uintptr(0) {
		return ScreenCaptureResult{}, fmt.Errorf("选入兼容位图失败 (SelectObject)")
	}
	selected := true
	defer func() {
		if selected {
			capProcSelectObject.Call(hdcMem, oldObj)
		}
	}()

	bltOK, _, _ := capProcBitBlt.Call(
		hdcMem,
		0, 0,
		uintptr(capW), uintptr(capH),
		hdcScreen,
		uintptr(srcX), uintptr(srcY),
		uintptr(srcCopy),
	)
	if bltOK == 0 {
		return ScreenCaptureResult{}, fmt.Errorf("桌面画面抓取失败 (BitBlt)")
	}

	// Per Win32 MSDN contract, hBitmap must NOT be selected into any DC when calling GetDIBits.
	capProcSelectObject.Call(hdcMem, oldObj)
	selected = false

	bi := capBitmapInfo{
		BmiHeader: capBitmapInfoHeader{
			BiSize:        uint32(unsafe.Sizeof(capBitmapInfoHeader{})),
			BiWidth:       int32(capW),
			BiHeight:      -int32(capH), // top-down DIB
			BiPlanes:      1,
			BiBitCount:    32,
			BiCompression: 0, // BI_RGB
		},
	}

	bufSize := capW * capH * 4
	raw := make([]byte, bufSize)
	scanlines, _, _ := capProcGetDIBits.Call(
		hdcMem,
		hBitmap,
		0,
		uintptr(capH),
		uintptr(unsafe.Pointer(&raw[0])),
		uintptr(unsafe.Pointer(&bi)),
		uintptr(dibRGBCols),
	)
	if scanlines == 0 {
		return ScreenCaptureResult{}, fmt.Errorf("提取桌面位图像素失败 (GetDIBits)")
	}

	img := image.NewRGBA(image.Rect(0, 0, capW, capH))
	// Convert BGRA -> RGBA in place into img.Pix
	for i := 0; i+3 < len(raw); i += 4 {
		img.Pix[i] = raw[i+2]   // R
		img.Pix[i+1] = raw[i+1] // G
		img.Pix[i+2] = raw[i]   // B
		img.Pix[i+3] = 255      // A
	}

	res, err := EncodeRGBAAsJPEGDataURL(img, defaultCaptureMaxWidth, defaultCaptureQuality)
	if err != nil {
		return ScreenCaptureResult{}, err
	}
	res.Source = source
	return res, nil
}

// ResizeRGBAToMaxWidth proportionally scales img so its width is at most maxWidth.
func ResizeRGBAToMaxWidth(src *image.RGBA, maxWidth int) *image.RGBA {
	if src == nil {
		return nil
	}
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	if maxWidth <= 0 || srcW <= maxWidth || srcW <= 0 || srcH <= 0 {
		return src
	}
	dstW := maxWidth
	dstH := int(int64(srcH) * int64(dstW) / int64(srcW))
	if dstH < 1 {
		dstH = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for y := 0; y < dstH; y++ {
		sy := b.Min.Y + int(int64(y)*int64(srcH)/int64(dstH))
		if sy >= b.Max.Y {
			sy = b.Max.Y - 1
		}
		for x := 0; x < dstW; x++ {
			sx := b.Min.X + int(int64(x)*int64(srcW)/int64(dstW))
			if sx >= b.Max.X {
				sx = b.Max.X - 1
			}
			c := src.RGBAAt(sx, sy)
			dst.SetRGBA(x, y, color.RGBA{R: c.R, G: c.G, B: c.B, A: 255})
		}
	}
	return dst
}

// EncodeRGBAAsJPEGDataURL scales and JPEG-encodes img completely in memory.
func EncodeRGBAAsJPEGDataURL(img *image.RGBA, maxWidth, quality int) (ScreenCaptureResult, error) {
	if img == nil {
		return ScreenCaptureResult{}, fmt.Errorf("empty image")
	}
	if quality <= 0 || quality > 100 {
		quality = defaultCaptureQuality
	}
	scaled := ResizeRGBAToMaxWidth(img, maxWidth)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, scaled, &jpeg.Options{Quality: quality}); err != nil {
		return ScreenCaptureResult{}, fmt.Errorf("JPEG 编码失败: %w", err)
	}
	data := buf.Bytes()
	if len(data) > AIMaxAttachmentDecodedBytes {
		// Retry at lower quality to respect the 4 MiB attachment budget.
		buf.Reset()
		if err := jpeg.Encode(&buf, scaled, &jpeg.Options{Quality: 55}); err != nil {
			return ScreenCaptureResult{}, fmt.Errorf("JPEG 压缩失败: %w", err)
		}
		data = buf.Bytes()
	}
	b := scaled.Bounds()
	return ScreenCaptureResult{
		OK:        true,
		DataURL:   "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(data),
		Width:     b.Dx(),
		Height:    b.Dy(),
		SizeBytes: len(data),
		Source:    "screen",
	}, nil
}
