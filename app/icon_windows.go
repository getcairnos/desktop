//go:build windows

package main

import (
	"bytes"
	_ "embed"
	"image"
	"image/color"
	"image/png"
	"math"
	"syscall"
	"unsafe"
)

//go:embed assets/icon32.png
var embeddedTrayBasePNG []byte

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

// createStatusIcon builds a crisp 32x32 32-bit ARGB HICON in memory using the
// official Cairn OS v2 black-gold (A2) brand mark with a bottom-right status badge
// dot so Windows taskbar tray icons match the brand while keeping connection states unmistakable.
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

	bgra := renderTrayIconBGRA(r, g, b, ringR, ringG, ringB)
	pixels := unsafe.Slice((*byte)(bits), size*size*4)
	copy(pixels, bgra)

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

// renderTrayIconBGRA renders the 32x32 premultiplied BGRA tray icon:
// Cairn OS v2 black-gold (A2) base icon + anti-aliased bottom-right status dot.
func renderTrayIconBGRA(r, g, b byte, ringR, ringG, ringB byte) []byte {
	const size = 32
	pixels := make([]byte, size*size*4)

	var baseImg image.Image
	if len(embeddedTrayBasePNG) > 0 {
		if decoded, err := png.Decode(bytes.NewReader(embeddedTrayBasePNG)); err == nil {
			baseImg = decoded
		}
	}

	if baseImg != nil {
		bounds := baseImg.Bounds()
		bw, bh := bounds.Dx(), bounds.Dy()
		for y := 0; y < size; y++ {
			sy := bounds.Min.Y + (y*bh)/size
			for x := 0; x < size; x++ {
				sx := bounds.Min.X + (x*bw)/size
				c := color.NRGBAModel.Convert(baseImg.At(sx, sy)).(color.NRGBA)
				idx := (y*size + x) * 4
				af := float64(c.A) / 255.0
				pixels[idx+0] = clampByte(float64(c.B) * af)
				pixels[idx+1] = clampByte(float64(c.G) * af)
				pixels[idx+2] = clampByte(float64(c.R) * af)
				pixels[idx+3] = c.A
			}
		}

		// Overlay crisp status badge dot in bottom-right corner with dark halo for contrast.
		dotCX, dotCY := 24.8, 24.8
		haloR := 6.6
		ringOuterR := 5.2
		coreR := 4.1
		for y := 0; y < size; y++ {
			for x := 0; x < size; x++ {
				dx := float64(x) - dotCX
				dy := float64(y) - dotCY
				dist := math.Sqrt(dx*dx + dy*dy)
				if dist > haloR {
					continue
				}
				var sr, sg, sb, sa float64
				if dist <= coreR {
					hx := float64(x) - (dotCX - 1.3)
					hy := float64(y) - (dotCY - 1.3)
					hdist := math.Sqrt(hx*hx + hy*hy)
					boost := 0.0
					if hdist < 2.8 {
						boost = (1.0 - hdist/2.8) * 55.0
					}
					sr = math.Min(255, float64(r)+boost)
					sg = math.Min(255, float64(g)+boost)
					sb = math.Min(255, float64(b)+boost)
					sa = 1.0
				} else if dist <= ringOuterR {
					sr, sg, sb, sa = float64(ringR), float64(ringG), float64(ringB), 1.0
				} else {
					edge := 1.0
					if dist > haloR-1.0 {
						edge = haloR - dist
						if edge < 0 {
							edge = 0
						}
					}
					sr, sg, sb, sa = 14.0, 14.0, 16.0, edge*0.95
				}
				idx := (y*size + x) * 4
				dstA := float64(pixels[idx+3]) / 255.0
				outA := sa + dstA*(1.0-sa)
				if outA > 1e-6 {
					pixels[idx+0] = clampByte(sb*sa + float64(pixels[idx+0])*(1.0-sa))
					pixels[idx+1] = clampByte(sg*sa + float64(pixels[idx+1])*(1.0-sa))
					pixels[idx+2] = clampByte(sr*sa + float64(pixels[idx+2])*(1.0-sa))
					pixels[idx+3] = clampByte(outA * 255.0)
				}
			}
		}
		return pixels
	}

	// Fallback: solid status orb if embedded PNG is unavailable.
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

			idx := (y*size + x) * 4
			af := float64(pa) / 255.0
			pixels[idx+0] = clampByte(float64(pb) * af)
			pixels[idx+1] = clampByte(float64(pg) * af)
			pixels[idx+2] = clampByte(float64(pr) * af)
			pixels[idx+3] = pa
		}
	}
	return pixels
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
