//go:build !windows

package main

import (
	"os"
	"os/signal"
	"syscall"
)

func setupSignalChannels() (stopCh <-chan os.Signal, reloadCh <-chan os.Signal, cleanup func()) {
	stop := make(chan os.Signal, 2)
	reload := make(chan os.Signal, 2)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	signal.Notify(reload, syscall.SIGHUP)
	return stop, reload, func() {
		signal.Stop(stop)
		signal.Stop(reload)
	}
}

func isRootUser() bool {
	return os.Geteuid() == 0
}
