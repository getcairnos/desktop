//go:build !windows

package main

func queryPublicDefaultRouteInterfaces() (map[uint32]bool, bool) {
	return nil, false
}
