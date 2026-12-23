package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"sort"
	"unicode/utf16"
)

const appManifestXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <assemblyIdentity
    version="1.11.0.0"
    processorArchitecture="amd64"
    name="Cairn.CairnHelper"
    type="win32"/>
  <description>成蹊电脑助手 (Cairn Desktop Helper)</description>
  <trustInfo xmlns="urn:schemas-microsoft-com:asm.v3">
    <security>
      <requestedPrivileges>
        <requestedExecutionLevel level="asInvoker" uiAccess="false"/>
      </requestedPrivileges>
    </security>
  </trustInfo>
  <compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1">
    <application>
      <!-- Windows 10 and Windows 11 -->
      <supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>
      <!-- Windows 8.1 -->
      <supportedOS Id="{1f676c76-80e1-4239-95bb-83d0f6d0da78}"/>
      <!-- Windows 8 -->
      <supportedOS Id="{4a2f28e3-53b9-4441-ba9c-d69d4a4a6e38}"/>
      <!-- Windows 7 -->
      <supportedOS Id="{35138b9a-5d96-4fbd-8e2d-a2440225f93a}"/>
    </application>
  </compatibility>
  <application xmlns="urn:schemas-microsoft-com:asm.v3">
    <windowsSettings>
      <dpiAware xmlns="http://schemas.microsoft.com/SMI/2005/WindowsSettings">true/pm</dpiAware>
      <dpiAwareness xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">PerMonitorV2</dpiAwareness>
      <longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware>
    </windowsSettings>
  </application>
</assembly>
`

func main() {
	outSyso := flag.String("out", "rsrc_windows_amd64.syso", "output .syso path")
	outIco := flag.String("ico", "assets/cairn.ico", "optional output .ico path")
	outVaultIco := flag.String("vault-ico", "", "optional output deep-emerald AI Vault .ico path")
	outVaultPreview := flag.String("vault-preview", "", "optional output 256px preview PNG for vault.ico")
	outManifest := flag.String("manifest", "assets/CairnHelper.manifest", "optional output .manifest path")
	pngDir := flag.String("png-dir", "assets", "directory containing official icon128.png")
	goldrimSrc := flag.String("goldrim-src", "", "optional high-res gold-rimmed PNG source to regenerate 6-layer assets/icon*.png")
	flag.Parse()

	if *goldrimSrc != "" {
		regenerateGoldRimmedPNGSet(*goldrimSrc, *pngDir)
	}

	if *outVaultIco != "" {
		vSizes, vPNGs := buildVaultEmeraldPNGIcons(*pngDir)
		icoBytes := buildICOFile(vSizes, vPNGs)
		if err := writeFileCreatingDirs(*outVaultIco, icoBytes); err != nil {
			fatal("write vault ico: %v", err)
		}
		fmt.Printf("Generated %s (%d layers, %d bytes)\n", *outVaultIco, len(vSizes), len(icoBytes))
		if *outVaultPreview != "" && len(vPNGs) > 0 {
			if err := writeFileCreatingDirs(*outVaultPreview, vPNGs[len(vPNGs)-1]); err != nil {
				fatal("write vault preview png: %v", err)
			}
			fmt.Printf("Generated %s\n", *outVaultPreview)
		}
		if *outSyso == "" && *outIco == "" && *outManifest == "" {
			return
		}
	}

	sizes, pngIcons := loadOfficialPNGIcons(*pngDir)
	if len(pngIcons) == 0 {
		sizes = []int{16, 32, 48, 256}
		pngIcons = make([][]byte, 0, len(sizes))
		for _, sz := range sizes {
			img := renderCairnIcon(sz)
			var buf bytes.Buffer
			if err := png.Encode(&buf, img); err != nil {
				fatal("encode png %d: %v", sz, err)
			}
			pngIcons = append(pngIcons, buf.Bytes())
		}
	}

	if *outIco != "" {
		icoBytes := buildICOFile(sizes, pngIcons)
		if err := writeFileCreatingDirs(*outIco, icoBytes); err != nil {
			fatal("write ico: %v", err)
		}
	}

	if *outManifest != "" {
		if err := writeFileCreatingDirs(*outManifest, []byte(appManifestXML)); err != nil {
			fatal("write manifest: %v", err)
		}
	}

	const langENUS = 0x0409
	var resources []rsrcItem

	// RT_ICON (3): IDs 1..4
	for i, data := range pngIcons {
		resources = append(resources, rsrcItem{
			TypeID: 3,
			NameID: uint32(i + 1),
			LangID: langENUS,
			Data:   data,
		})
	}

	// RT_GROUP_ICON (14): ID 1
	resources = append(resources, rsrcItem{
		TypeID: 14,
		NameID: 1,
		LangID: langENUS,
		Data:   buildGroupIconDir(sizes, pngIcons),
	})

	// RT_VERSION (16): ID 1
	resources = append(resources, rsrcItem{
		TypeID: 16,
		NameID: 1,
		LangID: langENUS,
		Data:   buildVersionInfo(),
	})

	// RT_MANIFEST (24): ID 1
	resources = append(resources, rsrcItem{
		TypeID: 24,
		NameID: 1,
		LangID: langENUS,
		Data:   []byte(appManifestXML),
	})

	coff := buildCOFFRsrcAMD64(resources)
	if err := writeFileCreatingDirs(*outSyso, coff); err != nil {
		fatal("write syso: %v", err)
	}

	fmt.Printf("Generated %s (%d bytes)\n", *outSyso, len(coff))
	if *outIco != "" {
		fmt.Printf("Generated %s\n", *outIco)
	}
	if *outManifest != "" {
		fmt.Printf("Generated %s\n", *outManifest)
	}
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "genrsrc: "+format+"\n", args...)
	os.Exit(1)
}

func writeFileCreatingDirs(path string, data []byte) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	return os.WriteFile(path, data, 0644)
}

func loadOfficialPNGIcons(dir string) ([]int, [][]byte) {
	if dir == "" {
		return nil, nil
	}
	srcPath := filepath.Join(dir, "icon128.png")
	raw128, err := os.ReadFile(srcPath)
	if err != nil || len(raw128) == 0 {
		return nil, nil
	}
	srcImg, err := png.Decode(bytes.NewReader(raw128))
	if err != nil {
		fatal("decode official png %s: %v", srcPath, err)
	}

	targetSizes := []int{16, 32, 48, 64, 128, 256}
	sizes := make([]int, 0, len(targetSizes))
	icons := make([][]byte, 0, len(targetSizes))
	for _, sz := range targetSizes {
		nativePath := filepath.Join(dir, fmt.Sprintf("icon%d.png", sz))
		if rawNative, err := os.ReadFile(nativePath); err == nil && len(rawNative) > 0 {
			if cfg, err := png.DecodeConfig(bytes.NewReader(rawNative)); err == nil && cfg.Width == sz && cfg.Height == sz {
				sizes = append(sizes, sz)
				icons = append(icons, rawNative)
				continue
			}
		}
		if sz == 128 {
			sizes = append(sizes, sz)
			icons = append(icons, raw128)
			continue
		}
		var scaled *image.NRGBA
		if sz < srcImg.Bounds().Dx() {
			scaled = resizeImageArea(srcImg, sz, sz)
		} else {
			scaled = resizeImageBilinear(srcImg, sz, sz)
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, scaled); err != nil {
			fatal("encode %dpx png: %v", sz, err)
		}
		sizes = append(sizes, sz)
		icons = append(icons, buf.Bytes())
	}
	return sizes, icons
}

// buildVaultEmeraldPNGIcons transforms the official 6-layer Cairn A2 PNGs (16..256)
// into a distinct deep-emerald AI Vault icon set (#0A362A -> #135B46 gradient + #2AD6A3 rim).
func buildVaultEmeraldPNGIcons(dir string) ([]int, [][]byte) {
	sizes, basePNGs := loadOfficialPNGIcons(dir)
	if len(basePNGs) == 0 {
		fatal("no official icon*.png found in %s", dir)
	}
	outPNGs := make([][]byte, 0, len(sizes))
	for i, sz := range sizes {
		srcImg, err := png.Decode(bytes.NewReader(basePNGs[i]))
		if err != nil {
			fatal("decode official icon%d.png: %v", sz, err)
		}
		vaultImg := renderVaultEmeraldIconFromBase(srcImg, sz)
		var buf bytes.Buffer
		if err := png.Encode(&buf, vaultImg); err != nil {
			fatal("encode vault %dpx png: %v", sz, err)
		}
		outPNGs = append(outPNGs, buf.Bytes())
	}
	return sizes, outPNGs
}

// regenerateGoldRimmedPNGSet reads a high-res gold-rimmed Cairn square PNG,
// applies a crisp anti-aliased rounded-square alpha mask (matching the outer gold rim)
// to strip opaque dark corner pixels, and writes 6 area-downsampled PNG layers
// (icon16..icon256.png) into outDir.
func regenerateGoldRimmedPNGSet(srcPath, outDir string) {
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		fatal("read goldrim-src %s: %v", srcPath, err)
	}
	srcImg, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		fatal("decode goldrim-src %s: %v", srcPath, err)
	}
	sb := srcImg.Bounds()
	w, h := sb.Dx(), sb.Dy()
	masked := image.NewNRGBA(image.Rect(0, 0, w, h))
	aa := math.Max(2.2/float64(w), 0.004)
	const cornerR = 0.22
	for y := 0; y < h; y++ {
		py := (float64(y)+0.5)/float64(h)*2.0 - 1.0
		for x := 0; x < w; x++ {
			px := (float64(x)+0.5)/float64(w)*2.0 - 1.0
			d := sdRoundedBox(px, py, 0.992, 0.992, cornerR)
			alphaMask := 1.0 - smoothStep(-aa, aa, d)
			if alphaMask <= 0.001 {
				continue
			}
			c := color.NRGBAModel.Convert(srcImg.At(sb.Min.X+x, sb.Min.Y+y)).(color.NRGBA)
			c.A = clampU8(float64(c.A) * alphaMask)
			masked.SetNRGBA(x, y, c)
		}
	}
	for _, sz := range []int{16, 32, 48, 64, 128, 256} {
		scaled := resizeImageArea(masked, sz, sz)
		var buf bytes.Buffer
		if err := png.Encode(&buf, scaled); err != nil {
			fatal("encode goldrim icon%d.png: %v", sz, err)
		}
		dst := filepath.Join(outDir, fmt.Sprintf("icon%d.png", sz))
		if err := writeFileCreatingDirs(dst, buf.Bytes()); err != nil {
			fatal("write %s: %v", dst, err)
		}
		fmt.Printf("Generated %s (%d bytes)\n", dst, buf.Len())
	}
}

func renderVaultEmeraldIconFromBase(src image.Image, size int) *image.NRGBA {
	sb := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, size, size))

	// Rim geometry in normalized [-1, 1] space: matches full-bleed gold-rimmed rounded-square (r ≈ 0.22).
	const cornerR = 0.22
	rimStart := 0.0
	rimWidth := 0.068
	if size <= 16 {
		rimWidth = 0.14
	} else if size <= 32 {
		rimWidth = 0.10
	} else if size <= 48 {
		rimWidth = 0.082
	}
	aa := math.Max(2.2/float64(size), 0.008)

	for y := 0; y < size; y++ {
		v := (float64(y) + 0.5) / float64(size)
		py := v*2.0 - 1.0
		for x := 0; x < size; x++ {
			u := (float64(x) + 0.5) / float64(size)
			px := u*2.0 - 1.0

			c := color.NRGBAModel.Convert(src.At(sb.Min.X+x, sb.Min.Y+y)).(color.NRGBA)
			if c.A == 0 {
				continue
			}

			// 1. Deep emerald diagonal gradient (#135B46 top-left -> #0A362A bottom-right)
			// plus a subtle upper-left radial emerald glow for depth.
			diag := clamp01((u + v) * 0.5)
			bgR := lerp(19.0, 10.0, diag) // #13 -> #0A
			bgG := lerp(91.0, 54.0, diag) // #5B -> #36
			bgB := lerp(70.0, 42.0, diag) // #46 -> #2A

			// Subtle upper-left specular sheen so the emerald surface feels rich, not flat.
			glowDist := math.Hypot(px+0.35, py+0.35)
			sheen := math.Exp(-glowDist*glowDist*1.6) * 0.24
			bgR, bgG, bgB = blendOver(bgR, bgG, bgB, 42.0, 214.0, 163.0, sheen)

			// 2. Refined emerald-gold metallic rim matching the full-bleed Cairn icon border.
			inwardDist := -sdRoundedBox(px, py, 0.992, 0.992, cornerR)
			outerEdge := smoothStep(rimStart-aa, rimStart+aa, inwardDist)
			innerEdge := 1.0 - smoothStep(rimStart+rimWidth-aa, rimStart+rimWidth+aa, inwardDist)
			rimMask := clamp01(outerEdge * innerEdge)
			if rimMask > 0 {
				// Blend champagne-gold metallic sheen with bright emerald tint for unmistakable Vault identity.
				rimShade := clamp01((u*0.6 + v*0.4))
				rimR := lerp(168.0, 112.0, rimShade)
				rimG := lerp(236.0, 198.0, rimShade)
				rimB := lerp(164.0, 134.0, rimShade)
				rimAlpha := lerp(0.94, 0.72, rimShade) * rimMask
				bgR, bgG, bgB = blendOver(bgR, bgG, bgB, rimR, rimG, rimB, rimAlpha)
			}

			// 3. Extract inner Cairn A2 foreground logo cleanly (excluding outer gold rim band) and composite over emerald.
			outR, outG, outB := bgR, bgG, bgB
			if inwardDist > rimWidth+0.025 {
				origBgR := lerp(30.0, 14.0, diag)
				origBgG := lerp(29.0, 13.0, diag)
				origBgB := lerp(26.0, 12.0, diag)
				origBgMax := origBgR

				maxCh := math.Max(float64(c.R), math.Max(float64(c.G), float64(c.B)))
				delta := maxCh - origBgMax
				fgAlpha := smoothStep(14.0, 56.0, delta)
				if fgAlpha > 0 {
					fgR := float64(c.R)
					fgG := float64(c.G)
					fgB := float64(c.B)
					if fgAlpha < 0.99 {
						inv := 1.0 / math.Max(fgAlpha, 0.15)
						fgR = clamp255((fgR - (1.0-fgAlpha)*origBgR) * inv)
						fgG = clamp255((fgG - (1.0-fgAlpha)*origBgG) * inv)
						fgB = clamp255((fgB - (1.0-fgAlpha)*origBgB) * inv)
					}
					outR, outG, outB = blendOver(bgR, bgG, bgB, fgR, fgG, fgB, fgAlpha)
				}
			}

			dst.SetNRGBA(x, y, color.NRGBA{
				R: clampU8(outR),
				G: clampU8(outG),
				B: clampU8(outB),
				A: c.A,
			})
		}
	}
	return dst
}

func resizeImageArea(src image.Image, dstW, dstH int) *image.NRGBA {
	sb := src.Bounds()
	srcW, srcH := sb.Dx(), sb.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	if srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0 {
		return dst
	}
	nrgba := image.NewNRGBA(image.Rect(0, 0, srcW, srcH))
	for y := 0; y < srcH; y++ {
		for x := 0; x < srcW; x++ {
			nrgba.Set(x, y, color.NRGBAModel.Convert(src.At(sb.Min.X+x, sb.Min.Y+y)))
		}
	}
	scaleX := float64(srcW) / float64(dstW)
	scaleY := float64(srcH) / float64(dstH)
	for y := 0; y < dstH; y++ {
		sy0 := float64(y) * scaleY
		sy1 := float64(y+1) * scaleY
		iy0 := int(math.Floor(sy0))
		iy1 := int(math.Ceil(sy1))
		if iy1 > srcH {
			iy1 = srcH
		}
		for x := 0; x < dstW; x++ {
			sx0 := float64(x) * scaleX
			sx1 := float64(x+1) * scaleX
			ix0 := int(math.Floor(sx0))
			ix1 := int(math.Ceil(sx1))
			if ix1 > srcW {
				ix1 = srcW
			}
			var sumR, sumG, sumB, sumA, sumW float64
			for sy := iy0; sy < iy1; sy++ {
				wy := math.Min(float64(sy+1), sy1) - math.Max(float64(sy), sy0)
				if wy <= 0 {
					continue
				}
				for sx := ix0; sx < ix1; sx++ {
					wx := math.Min(float64(sx+1), sx1) - math.Max(float64(sx), sx0)
					if wx <= 0 {
						continue
					}
					w := wx * wy
					c := nrgba.NRGBAAt(sx, sy)
					a := float64(c.A)
					sumR += float64(c.R) * a * w
					sumG += float64(c.G) * a * w
					sumB += float64(c.B) * a * w
					sumA += a * w
					sumW += w
				}
			}
			if sumW <= 1e-6 || sumA <= 1e-3 {
				continue
			}
			dst.SetNRGBA(x, y, color.NRGBA{
				R: clampU8(sumR / sumA),
				G: clampU8(sumG / sumA),
				B: clampU8(sumB / sumA),
				A: clampU8(sumA / sumW),
			})
		}
	}
	return dst
}

func resizeImageBilinear(src image.Image, dstW, dstH int) *image.NRGBA {
	sb := src.Bounds()
	srcW, srcH := sb.Dx(), sb.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	if srcW <= 0 || srcH <= 0 {
		return dst
	}
	nrgba := image.NewNRGBA(image.Rect(0, 0, srcW, srcH))
	for y := 0; y < srcH; y++ {
		for x := 0; x < srcW; x++ {
			nrgba.Set(x, y, color.NRGBAModel.Convert(src.At(sb.Min.X+x, sb.Min.Y+y)))
		}
	}
	for y := 0; y < dstH; y++ {
		fy := (float64(y)+0.5)*float64(srcH)/float64(dstH) - 0.5
		y0 := int(math.Floor(fy))
		y1 := y0 + 1
		wy := fy - float64(y0)
		if y0 < 0 {
			y0 = 0
			wy = 0
		}
		if y1 >= srcH {
			y1 = srcH - 1
		}
		for x := 0; x < dstW; x++ {
			fx := (float64(x)+0.5)*float64(srcW)/float64(dstW) - 0.5
			x0 := int(math.Floor(fx))
			x1 := x0 + 1
			wx := fx - float64(x0)
			if x0 < 0 {
				x0 = 0
				wx = 0
			}
			if x1 >= srcW {
				x1 = srcW - 1
			}
			c00 := nrgba.NRGBAAt(x0, y0)
			c10 := nrgba.NRGBAAt(x1, y0)
			c01 := nrgba.NRGBAAt(x0, y1)
			c11 := nrgba.NRGBAAt(x1, y1)
			w00 := (1 - wx) * (1 - wy)
			w10 := wx * (1 - wy)
			w01 := (1 - wx) * wy
			w11 := wx * wy
			a := float64(c00.A)*w00 + float64(c10.A)*w10 + float64(c01.A)*w01 + float64(c11.A)*w11
			if a <= 1e-3 {
				continue
			}
			r := (float64(c00.R)*float64(c00.A)*w00 + float64(c10.R)*float64(c10.A)*w10 + float64(c01.R)*float64(c01.A)*w01 + float64(c11.R)*float64(c11.A)*w11) / a
			g := (float64(c00.G)*float64(c00.A)*w00 + float64(c10.G)*float64(c10.A)*w10 + float64(c01.G)*float64(c01.A)*w01 + float64(c11.G)*float64(c11.A)*w11) / a
			b := (float64(c00.B)*float64(c00.A)*w00 + float64(c10.B)*float64(c10.A)*w10 + float64(c01.B)*float64(c01.A)*w01 + float64(c11.B)*float64(c11.A)*w11) / a
			dst.SetNRGBA(x, y, color.NRGBA{
				R: clampU8(r),
				G: clampU8(g),
				B: clampU8(b),
				A: clampU8(a),
			})
		}
	}
	return dst
}

// --- Icon Rendering (Cairn Hex-Shield + Emerald-Cyan Core) ---

func renderCairnIcon(size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	ss := 4
	if size >= 256 {
		ss = 2
	}
	invSS := 1.0 / float64(ss)
	invSamples := 1.0 / float64(ss*ss)

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var ar, ag, ab, aa float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					u := (float64(x) + (float64(sx)+0.5)*invSS) / float64(size)
					v := (float64(y) + (float64(sy)+0.5)*invSS) / float64(size)
					r, g, b, a := sampleCairnPixel(u, v)
					ar += r * a
					ag += g * a
					ab += b * a
					aa += a
				}
			}
			aa *= invSamples
			if aa <= 1e-6 {
				continue
			}
			r := clampU8((ar * invSamples) / aa)
			g := clampU8((ag * invSamples) / aa)
			b := clampU8((ab * invSamples) / aa)
			a := clampU8(aa * 255.0)
			img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: a})
		}
	}
	return img
}

func sampleCairnPixel(u, v float64) (r, g, b, a float64) {
	// Normalized coordinates in [-1, 1]
	px := u*2.0 - 1.0
	py := v*2.0 - 1.0

	// 1. Rounded square dark badge (#0A0E1C)
	bgDist := sdRoundedBox(px, py, 0.92, 0.92, 0.36)
	bgAlpha := smoothStep(0.025, -0.025, bgDist)
	if bgAlpha <= 0 {
		return 0, 0, 0, 0
	}

	// Base background + soft cyan/emerald radial halo
	r, g, b = 10.0, 14.0, 28.0 // #0A0E1C
	distCenter := math.Hypot(px, py)
	halo := math.Exp(-distCenter * distCenter * 2.8)
	r += halo * 20.0
	g += halo * 95.0
	b += halo * 110.0

	// Gradient color from cyan-emerald (#35E3D6) to bright blue (#3B82FF)
	t := clamp01((px + 0.75) / 1.5)
	gradR := lerp(53.0, 59.0, t)
	gradG := lerp(227.0, 130.0, t)
	gradB := lerp(214.0, 255.0, t)

	// 2. Outer Hexagon Shield Stroke (pointy-top hexagon)
	hexD := sdHexagonPointy(px, py, 0.64)
	hexStroke := smoothStep(0.068, 0.042, math.Abs(hexD))
	r, g, b = blendOver(r, g, b, gradR, gradG, gradB, hexStroke)

	// Subtle inner glow on hexagon
	innerGlow := smoothStep(0.14, 0.0, math.Abs(hexD)) * 0.22
	r, g, b = blendOver(r, g, b, gradR, gradG, gradB, innerGlow)

	// 3. Left & Right symmetric gateway chevrons (representing routing lanes)
	leftLane := sdSegment(px, py, -0.34, -0.22, -0.14, 0.0)
	leftLane2 := sdSegment(px, py, -0.14, 0.0, -0.34, 0.22)
	rightLane := sdSegment(px, py, 0.34, -0.22, 0.14, 0.0)
	rightLane2 := sdSegment(px, py, 0.14, 0.0, 0.34, 0.22)
	laneD := math.Min(math.Min(leftLane, leftLane2), math.Min(rightLane, rightLane2))
	laneAlpha := smoothStep(0.056, 0.032, laneD)
	r, g, b = blendOver(r, g, b, gradR, gradG, gradB, laneAlpha*0.92)

	// 4. Central Cairn glowing emerald-cyan core orb (matches tray status orb)
	orbD := math.Hypot(px, py-0.02) - 0.14
	orbAlpha := smoothStep(0.025, -0.015, orbD)
	if orbAlpha > 0 {
		// Specular highlight top-left
		spec := math.Exp(-((px+0.04)*(px+0.04)+(py+0.04)*(py+0.04))*80.0) * 140.0
		or := clamp255(36.0 + spec)
		og := clamp255(230.0 + spec)
		ob := clamp255(198.0 + spec)
		r, g, b = blendOver(r, g, b, or, og, ob, orbAlpha)
	}

	// Top & bottom cairn signal nodes
	topDot := smoothStep(0.02, -0.01, math.Hypot(px, py+0.30)-0.055)
	botDot := smoothStep(0.02, -0.01, math.Hypot(px, py-0.32)-0.055)
	r, g, b = blendOver(r, g, b, 240.0, 248.0, 255.0, math.Max(topDot, botDot)*0.95)

	return r, g, b, bgAlpha
}

func sdRoundedBox(px, py, bx, by, r float64) float64 {
	qx := math.Abs(px) - bx + r
	qy := math.Abs(py) - by + r
	return math.Hypot(math.Max(qx, 0), math.Max(qy, 0)) + math.Min(math.Max(qx, qy), 0) - r
}

func sdHexagonPointy(px, py, r float64) float64 {
	// Pointy-top regular hexagon SDF (rounded slightly via corner radius)
	ax := math.Abs(px)
	ay := math.Abs(py)
	// Swap x/y to use standard flat-top formula rotated 90 deg
	kx, ky, kz := -0.866025404, 0.5, 0.577350269
	x, y := ay, ax
	dot := 2.0 * math.Min(kx*x+ky*y, 0.0)
	x -= dot * kx
	y -= dot * ky
	x -= clampRange(x, -kz*r, kz*r)
	y -= r
	d := math.Hypot(x, y)
	if y < 0 {
		d = -d
	}
	return d
}

func sdSegment(px, py, ax, ay, bx, by float64) float64 {
	pax, pay := px-ax, py-ay
	bax, bay := bx-ax, by-ay
	h := clamp01((pax*bax + pay*bay) / (bax*bax + bay*bay))
	return math.Hypot(pax-bax*h, pay-bay*h)
}

func blendOver(br, bg, bb, fr, fg, fb, fa float64) (float64, float64, float64) {
	return br*(1-fa) + fr*fa, bg*(1-fa) + fg*fa, bb*(1-fa) + fb*fa
}

func smoothStep(edge0, edge1, x float64) float64 {
	t := clamp01((x - edge0) / (edge1 - edge0))
	return t * t * (3.0 - 2.0*t)
}

func lerp(a, b, t float64) float64       { return a + (b-a)*t }
func clamp01(v float64) float64          { return clampRange(v, 0, 1) }
func clamp255(v float64) float64         { return clampRange(v, 0, 255) }
func clampRange(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
func clampU8(v float64) uint8 { return uint8(math.Round(clamp255(v))) }

// --- ICO & RT_GROUP_ICON Builders ---

func buildICOFile(sizes []int, pngs [][]byte) []byte {
	var buf bytes.Buffer
	// ICONDIR
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))          // idReserved
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))          // idType = ICON
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(sizes))) // idCount

	offset := uint32(6 + 16*len(sizes))
	for i, sz := range sizes {
		dim := uint8(sz)
		if sz >= 256 {
			dim = 0
		}
		buf.WriteByte(dim)                                                 // bWidth
		buf.WriteByte(dim)                                                 // bHeight
		buf.WriteByte(0)                                                   // bColorCount
		buf.WriteByte(0)                                                   // bReserved
		_ = binary.Write(&buf, binary.LittleEndian, uint16(1))             // wPlanes
		_ = binary.Write(&buf, binary.LittleEndian, uint16(32))            // wBitCount
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(pngs[i])))  // dwBytesInRes
		_ = binary.Write(&buf, binary.LittleEndian, offset)                // dwImageOffset
		offset += uint32(len(pngs[i]))
	}
	for _, p := range pngs {
		buf.Write(p)
	}
	return buf.Bytes()
}

func buildGroupIconDir(sizes []int, pngs [][]byte) []byte {
	var buf bytes.Buffer
	// GRPICONDIR
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(sizes)))

	for i, sz := range sizes {
		dim := uint8(sz)
		if sz >= 256 {
			dim = 0
		}
		buf.WriteByte(dim)
		buf.WriteByte(dim)
		buf.WriteByte(0)
		buf.WriteByte(0)
		_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
		_ = binary.Write(&buf, binary.LittleEndian, uint16(32))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(pngs[i])))
		_ = binary.Write(&buf, binary.LittleEndian, uint16(i+1)) // nID matches RT_ICON
	}
	return buf.Bytes()
}

// --- VS_VERSION_INFO Builder ---

type kv struct {
	K, V string
}

func buildVersionInfo() []byte {
	// VS_FIXEDFILEINFO (52 bytes)
	var fixed bytes.Buffer
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0xFEEF04BD)) // dwSignature
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0x00010000)) // dwStrucVersion
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(1<<16|11))   // dwFileVersionMS (1.11)
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0<<16|0))    // dwFileVersionLS (0.0)
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(1<<16|11))   // dwProductVersionMS (1.11)
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0<<16|0))    // dwProductVersionLS (0.0)
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0x0000003F)) // dwFileFlagsMask
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0x00000000)) // dwFileFlags
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0x00040004)) // dwFileOS (VOS_NT_WINDOWS32)
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0x00000001)) // dwFileType (VFT_APP)
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0x00000000)) // dwFileSubtype
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0x00000000)) // dwFileDateMS
	_ = binary.Write(&fixed, binary.LittleEndian, uint32(0x00000000)) // dwFileDateLS

	stringsKV := []kv{
		{"CompanyName", "成蹊 CairnOS"},
		{"FileDescription", "成蹊电脑助手 (Cairn Desktop Helper)"},
		{"FileVersion", "1.11.0.0"},
		{"InternalName", "CairnHelper"},
		{"LegalCopyright", "Copyright (C) 2026 成蹊 CairnOS"},
		{"OriginalFilename", "CairnHelper.exe"},
		{"ProductName", "成蹊电脑助手 (CairnHelper)"},
		{"ProductVersion", "1.11.0.0"},
	}

	var stringEntries [][]byte
	for _, item := range stringsKV {
		stringEntries = append(stringEntries, buildVersionStringNode(item.K, item.V))
	}
	stringTable := buildVersionNode("040904b0", 1, nil, stringEntries)
	stringFileInfo := buildVersionNode("StringFileInfo", 1, nil, [][]byte{stringTable})

	var transVal bytes.Buffer
	_ = binary.Write(&transVal, binary.LittleEndian, uint16(0x0409)) // US English
	_ = binary.Write(&transVal, binary.LittleEndian, uint16(0x04B0)) // Unicode CP 1200
	varNode := buildVersionNode("Translation", 0, transVal.Bytes(), nil)
	varFileInfo := buildVersionNode("VarFileInfo", 1, nil, [][]byte{varNode})

	return buildVersionNode("VS_VERSION_INFO", 0, fixed.Bytes(), [][]byte{stringFileInfo, varFileInfo})
}

func buildVersionStringNode(key, val string) []byte {
	valUTF16 := encodeUTF16Null(val)
	valWords := uint16(len(valUTF16) / 2)

	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))        // wLength placeholder
	_ = binary.Write(&buf, binary.LittleEndian, valWords)         // wValueLength (in WORDs for string type)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))        // wType = 1 (text)
	buf.Write(encodeUTF16Null(key))
	padTo4(&buf)
	buf.Write(valUTF16)

	out := buf.Bytes()
	binary.LittleEndian.PutUint16(out[0:2], uint16(len(out)))
	return out
}

func buildVersionNode(key string, wType uint16, value []byte, children [][]byte) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))          // wLength placeholder
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(value))) // wValueLength (in bytes for binary/empty)
	_ = binary.Write(&buf, binary.LittleEndian, wType)              // wType
	buf.Write(encodeUTF16Null(key))
	padTo4(&buf)
	if len(value) > 0 {
		buf.Write(value)
		padTo4(&buf)
	}
	for i, child := range children {
		buf.Write(child)
		if i < len(children)-1 {
			padTo4(&buf)
		}
	}

	out := buf.Bytes()
	binary.LittleEndian.PutUint16(out[0:2], uint16(len(out)))
	return out
}

func encodeUTF16Null(s string) []byte {
	u16 := utf16.Encode([]rune(s))
	u16 = append(u16, 0)
	out := make([]byte, len(u16)*2)
	for i, c := range u16 {
		binary.LittleEndian.PutUint16(out[i*2:], c)
	}
	return out
}

func padTo4(buf *bytes.Buffer) {
	for buf.Len()%4 != 0 {
		buf.WriteByte(0)
	}
}

// --- Windows AMD64 COFF .rsrc (.syso) Builder ---

type rsrcItem struct {
	TypeID uint32
	NameID uint32
	LangID uint32
	Data   []byte
}

func buildCOFFRsrcAMD64(items []rsrcItem) []byte {
	// Organize 3-level tree: Type -> Name -> Lang
	type langMap map[uint32]rsrcItem
	type nameMap map[uint32]langMap
	tree := make(map[uint32]nameMap)

	for _, it := range items {
		if tree[it.TypeID] == nil {
			tree[it.TypeID] = make(nameMap)
		}
		if tree[it.TypeID][it.NameID] == nil {
			tree[it.TypeID][it.NameID] = make(langMap)
		}
		tree[it.TypeID][it.NameID][it.LangID] = it
	}

	typeIDs := sortedKeys(tree)

	// Calculate sizes for directory tables and data entries so offsets are exact.
	// Root directory: 16 + 8*len(typeIDs)
	dirSize := func(n int) uint32 { return uint32(16 + 8*n) }

	cursor := dirSize(len(typeIDs))
	typeDirOff := make(map[uint32]uint32, len(typeIDs))
	typeNameKeys := make(map[uint32][]uint32, len(typeIDs))

	for _, tid := range typeIDs {
		nids := sortedKeys(tree[tid])
		typeNameKeys[tid] = nids
		typeDirOff[tid] = cursor
		cursor += dirSize(len(nids))
	}

	type tnKey struct{ tid, nid uint32 }
	langDirOff := make(map[tnKey]uint32)
	langKeys := make(map[tnKey][]uint32)
	totalLeaves := 0
	for _, tid := range typeIDs {
		for _, nid := range typeNameKeys[tid] {
			lids := sortedKeys(tree[tid][nid])
			k := tnKey{tid, nid}
			langKeys[k] = lids
			langDirOff[k] = cursor
			cursor += dirSize(len(lids))
			totalLeaves += len(lids)
		}
	}

	// Data entries follow all directory tables (16 bytes each)
	type tnlKey struct{ tid, nid, lid uint32 }
	dataEntryOff := make(map[tnlKey]uint32, totalLeaves)
	for _, tid := range typeIDs {
		for _, nid := range typeNameKeys[tid] {
			for _, lid := range langKeys[tnKey{tid, nid}] {
				dataEntryOff[tnlKey{tid, nid, lid}] = cursor
				cursor += 16
			}
		}
	}

	// Raw resource payloads follow data entries (4-byte aligned)
	payloadOff := make(map[tnlKey]uint32, totalLeaves)
	for _, tid := range typeIDs {
		for _, nid := range typeNameKeys[tid] {
			for _, lid := range langKeys[tnKey{tid, nid}] {
				k := tnlKey{tid, nid, lid}
				for cursor%4 != 0 {
					cursor++
				}
				payloadOff[k] = cursor
				cursor += uint32(len(tree[tid][nid][lid].Data))
			}
		}
	}
	for cursor%4 != 0 {
		cursor++
	}

	// Write .rsrc section bytes and collect AMD64 ADDR32NB relocations
	var rsrc bytes.Buffer
	var relocOffsets []uint32

	writeDirHeader := func(n int) {
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // Characteristics
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // TimeDateStamp
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // MajorVersion
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // MinorVersion
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // NumberOfNamedEntries
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(n)) // NumberOfIdEntries
	}

	// Level 1: Root (Type)
	writeDirHeader(len(typeIDs))
	for _, tid := range typeIDs {
		_ = binary.Write(&rsrc, binary.LittleEndian, tid)
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0x80000000)|typeDirOff[tid])
	}

	// Level 2: Name/ID
	for _, tid := range typeIDs {
		nids := typeNameKeys[tid]
		writeDirHeader(len(nids))
		for _, nid := range nids {
			_ = binary.Write(&rsrc, binary.LittleEndian, nid)
			_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0x80000000)|langDirOff[tnKey{tid, nid}])
		}
	}

	// Level 3: Language
	for _, tid := range typeIDs {
		for _, nid := range typeNameKeys[tid] {
			lids := langKeys[tnKey{tid, nid}]
			writeDirHeader(len(lids))
			for _, lid := range lids {
				_ = binary.Write(&rsrc, binary.LittleEndian, lid)
				_ = binary.Write(&rsrc, binary.LittleEndian, dataEntryOff[tnlKey{tid, nid, lid}])
			}
		}
	}

	// IMAGE_RESOURCE_DATA_ENTRY list
	for _, tid := range typeIDs {
		for _, nid := range typeNameKeys[tid] {
			for _, lid := range langKeys[tnKey{tid, nid}] {
				k := tnlKey{tid, nid, lid}
				relocOffsets = append(relocOffsets, uint32(rsrc.Len()))
				_ = binary.Write(&rsrc, binary.LittleEndian, payloadOff[k])              // OffsetToData (RVA via reloc)
				_ = binary.Write(&rsrc, binary.LittleEndian, uint32(len(tree[tid][nid][lid].Data))) // Size
				_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0))                  // CodePage
				_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0))                  // Reserved
			}
		}
	}

	// Payloads
	for _, tid := range typeIDs {
		for _, nid := range typeNameKeys[tid] {
			for _, lid := range langKeys[tnKey{tid, nid}] {
				padTo4(&rsrc)
				rsrc.Write(tree[tid][nid][lid].Data)
			}
		}
	}
	padTo4(&rsrc)

	rsrcBytes := rsrc.Bytes()

	// Assemble full COFF object file
	const (
		coffHeaderSize    = 20
		sectionHeaderSize = 40
		relocEntrySize    = 10
	)
	rawDataPtr := uint32(coffHeaderSize + sectionHeaderSize)
	relocPtr := rawDataPtr + uint32(len(rsrcBytes))
	symTabPtr := relocPtr + uint32(len(relocOffsets)*relocEntrySize)

	var coff bytes.Buffer

	// COFF File Header (20 bytes)
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0x8664)) // Machine = AMD64
	_ = binary.Write(&coff, binary.LittleEndian, uint16(1))      // NumberOfSections
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))      // TimeDateStamp
	_ = binary.Write(&coff, binary.LittleEndian, symTabPtr)      // PointerToSymbolTable
	_ = binary.Write(&coff, binary.LittleEndian, uint32(1))      // NumberOfSymbols
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))      // SizeOfOptionalHeader
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))      // Characteristics

	// Section Header ".rsrc" (40 bytes)
	secName := [8]byte{'.', 'r', 's', 'r', 'c', 0, 0, 0}
	coff.Write(secName[:])
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))                   // VirtualSize
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))                   // VirtualAddress
	_ = binary.Write(&coff, binary.LittleEndian, uint32(len(rsrcBytes)))      // SizeOfRawData
	_ = binary.Write(&coff, binary.LittleEndian, rawDataPtr)                  // PointerToRawData
	_ = binary.Write(&coff, binary.LittleEndian, relocPtr)                    // PointerToRelocations
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))                   // PointerToLinenumbers
	_ = binary.Write(&coff, binary.LittleEndian, uint16(len(relocOffsets)))   // NumberOfRelocations
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))                   // NumberOfLinenumbers
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0x40000040))          // Characteristics: INITIALIZED_DATA | MEM_READ

	// Section Raw Data
	coff.Write(rsrcBytes)

	// Relocations (IMAGE_REL_AMD64_ADDR32NB = 0x0003)
	for _, off := range relocOffsets {
		_ = binary.Write(&coff, binary.LittleEndian, off)       // VirtualAddress
		_ = binary.Write(&coff, binary.LittleEndian, uint32(0)) // SymbolTableIndex (".rsrc")
		_ = binary.Write(&coff, binary.LittleEndian, uint16(3)) // Type = IMAGE_REL_AMD64_ADDR32NB
	}

	// Symbol Table: 1 symbol ".rsrc" (18 bytes)
	coff.Write(secName[:])
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0)) // Value
	_ = binary.Write(&coff, binary.LittleEndian, int16(1))  // SectionNumber = 1
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0)) // Type
	coff.WriteByte(3)                                       // StorageClass = IMAGE_SYM_CLASS_STATIC
	coff.WriteByte(0)                                       // NumberOfAuxSymbols

	// String Table (4 bytes = size of table itself, empty)
	_ = binary.Write(&coff, binary.LittleEndian, uint32(4))

	return coff.Bytes()
}

func sortedKeys[V any](m map[uint32]V) []uint32 {
	keys := make([]uint32, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}
