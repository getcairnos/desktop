//go:build windows

package main

import (
	"os"
	"os/signal"
	"syscall"
)

func setupSignalChannels() (stopCh <-chan os.Signal, reloadCh <-chan os.Signal, cleanup func()) {
	stop := make(chan os.Signal, 2)
	reload := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	return stop, reload, func() {
		signal.Stop(stop)
	}
}

func isRootUser() bool {
	return false
}
