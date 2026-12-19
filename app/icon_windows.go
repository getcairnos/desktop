//go:build windows

package main

import (
	"math"
	"syscall"
	"unsafe"
)

var (
	modGdi32             = syscall.NewLazyDLL("gdi32.dll")
	procCreateDIBSection = modGdi32.NewProc("CreateDIBSection")
	procCreateBitmap     = modGdi32.NewProc("CreateBitmap")
	procDeleteObject     = modGdi32.NewProc("DeleteObject")

	procCreateIconIndirect = modUser32.NewProc("CreateIconIndirect")
	procDestroyIcon        = modUser32.NewProc("DestroyIcon")
)

type bitmapInfoHeader struct {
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

type bitmapInfo struct {
	BmiHeader bitmapInfoHeader
	BmiColors [1]uint32
}

type iconInfo struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	HbmMask  uintptr
	HbmColor uintptr
}

// createStatusIcon builds a crisp 32x32 32-bit ARGB HICON in memory (a glowing solid-color
// status orb with outer ring & specular highlight so 16x16 tray states are unmistakable).
func createStatusIcon(r, g, b byte, ringR, ringG, ringB byte) uintptr {
	const size = 32
	bi := bitmapInfo{
		BmiHeader: bitmapInfoHeader{
			BiSize:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
			BiWidth:       size,
			BiHeight:      -size, // top-down DIB
			BiPlanes:      1,
			BiBitCount:    32,
			BiCompression: 0, // BI_RGB
		},
	}

	var bits unsafe.Pointer
	hColor, _, _ := procCreateDIBSection.Call(
		0,
		uintptr(unsafe.Pointer(&bi)),
		0, // DIB_RGB_COLORS
		uintptr(unsafe.Pointer(&bits)),
		0,
		0,
	)
	if hColor == 0 {
		return 0
	}
	defer procDeleteObject.Call(hColor)
	if bits == nil {
		return 0
	}

	pixels := unsafe.Slice((*byte)(bits), size*size*4)
	cx, cy := float64(size-1)/2.0, float64(size-1)/2.0
	outerR := 14.2
	innerR := 10.6

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			dx := float64(x) - cx
			dy := float64(y) - cy
			dist := math.Sqrt(dx*dx + dy*dy)

			var pr, pg, pb, pa byte
			if dist <= innerR {
				// Subtle top-left specular highlight for a polished glass orb look
				hx := float64(x) - (cx - 3.8)
				hy := float64(y) - (cy - 4.0)
				hdist := math.Sqrt(hx*hx + hy*hy)
				boost := 0.0
				if hdist < 6.0 {
					boost = (1.0 - hdist/6.0) * 65.0
				}
				pr = clampByte(float64(r) + boost)
				pg = clampByte(float64(g) + boost)
				pb = clampByte(float64(b) + boost)
				pa = 255
			} else if dist <= outerR {
				// Outer ring with anti-aliased edge
				alpha := 1.0
				if dist > outerR-1.2 {
					alpha = (outerR - dist) / 1.2
				}
				if alpha < 0 {
					alpha = 0
				}
				pr = ringR
				pg = ringG
				pb = ringB
				pa = clampByte(alpha * 230.0)
			}

			// Premultiplied BGRA for Windows layered/icon alpha
			idx := (y*size + x) * 4
			af := float64(pa) / 255.0
			pixels[idx+0] = clampByte(float64(pb) * af)
			pixels[idx+1] = clampByte(float64(pg) * af)
			pixels[idx+2] = clampByte(float64(pr) * af)
			pixels[idx+3] = pa
		}
	}

	// Empty 1-bpp AND mask (alpha channel in color DIB controls transparency)
	maskBytes := make([]byte, (size/8)*size)
	hMask, _, _ := procCreateBitmap.Call(
		size,
		size,
		1,
		1,
		uintptr(unsafe.Pointer(&maskBytes[0])),
	)
	if hMask == 0 {
		return 0
	}
	defer procDeleteObject.Call(hMask)

	ii := iconInfo{
		FIcon:    1,
		HbmMask:  hMask,
		HbmColor: hColor,
	}
	hIcon, _, _ := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	return hIcon
}

func clampByte(v float64) byte {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return byte(v)
}

func destroyIcon(hIcon uintptr) {
	if hIcon != 0 {
		_, _, _ = procDestroyIcon.Call(hIcon)
	}
}
