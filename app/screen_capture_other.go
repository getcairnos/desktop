//go:build !windows

package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/jpeg"
)

type ScreenCaptureResult struct {
	OK        bool   `json:"ok"`
	DataURL   string `json:"data_url"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	SizeBytes int    `json:"size_bytes"`
	Source    string `json:"source"`
}

func CaptureDesktopScreen(mode string) (ScreenCaptureResult, error) {
	return ScreenCaptureResult{}, fmt.Errorf("当前操作系统暂不支持一键桌面截屏，请使用剪贴板粘贴图片")
}

func EncodeRGBAAsJPEGDataURL(img *image.RGBA, maxWidth, quality int) (ScreenCaptureResult, error) {
	if img == nil {
		return ScreenCaptureResult{}, fmt.Errorf("empty image")
	}
	if quality <= 0 || quality > 100 {
		quality = 75
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return ScreenCaptureResult{}, err
	}
	b := img.Bounds()
	return ScreenCaptureResult{
		OK:        true,
		DataURL:   "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()),
		Width:     b.Dx(),
		Height:    b.Dy(),
		SizeBytes: buf.Len(),
		Source:    "screen",
	}, nil
}
