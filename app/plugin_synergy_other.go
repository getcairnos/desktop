//go:build !windows

package main

import "errors"

func ReadSystemClipboardText() (string, error) {
	return "", errors.New("当前系统暂不支持原生剪贴板读取")
}

func WriteSystemClipboardText(text string) error {
	return errors.New("当前系统暂不支持原生剪贴板写入")
}
