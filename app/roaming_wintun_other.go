//go:build !windows

package main

import (
	"context"
	"errors"
)

const (
	DefaultWintunRingCapacity uint32 = 0x400000
	DefaultWintunAdapterName         = "CairnGateway"
	DefaultWintunTunnelType          = "Cairn"
)

type RoamingTunDevice interface {
	Name() string
	ReadPacket(ctx context.Context) ([]byte, error)
	WritePacket(pkt []byte) error
	Close() error
}

type WintunAdapter struct{}

func FindWintunDLLPath(explicitPath string) string {
	return ""
}

func OpenWintunAdapter(dllPath, adapterName, tunnelType string, ringCapacity uint32) (*WintunAdapter, error) {
	return nil, errors.New("wintun: 仅支持 Windows 平台")
}

func (w *WintunAdapter) Name() string                               { return "" }
func (w *WintunAdapter) ReadPacket(ctx context.Context) ([]byte, error) { return nil, errors.New("unsupported") }
func (w *WintunAdapter) WritePacket(pkt []byte) error               { return errors.New("unsupported") }
func (w *WintunAdapter) Close() error                               { return nil }
