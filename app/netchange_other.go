//go:build !windows

package main

import "context"

func startNetworkChangeWatcher(ctx context.Context, onChange func()) (bool, <-chan struct{}) {
	done := make(chan struct{})
	close(done)
	return false, done
}
