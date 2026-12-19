//go:build !windows

package main

import (
	"net"
	"syscall"
	"time"
)

func BindControlPhysicalInterface(ifaceIndex uint32) func(network, address string, c syscall.RawConn) error {
	return nil
}

func NewPhysicalBoundDialer(ifaceIndex uint32, timeout time.Duration) *net.Dialer {
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	return &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
	}
}

func FindDefaultPhysicalInterfaceIndex() uint32 {
	return 0
}
