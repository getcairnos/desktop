//go:build !windows

package main

import (
	"context"
	"errors"
)

type unsupportedOfflineNetOps struct{}

func defaultPlatformOfflineNetOps() onboardOfflineNetOps {
	return unsupportedOfflineNetOps{}
}

func (unsupportedOfflineNetOps) Supported() bool {
	return false
}

func (unsupportedOfflineNetOps) ReadEthernetIPv4Config(_ context.Context, _ string) (OnboardNICIPv4Config, error) {
	return OnboardNICIPv4Config{}, errors.New("静态 IP 读取仅在 Windows 平台受支持")
}

func (unsupportedOfflineNetOps) ApplyEthernetStaticIP(_ context.Context, _, _, _, _ string) error {
	return errors.New("静态 IP 切换仅在 Windows 平台受支持")
}

func (unsupportedOfflineNetOps) RestoreEthernetDHCP(_ context.Context, _ string) error {
	return errors.New("DHCP 自动恢复仅在 Windows 平台受支持")
}
