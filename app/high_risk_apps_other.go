//go:build !windows

package main

// listRunningProcessNamesPlatform provides a lightweight non-Windows fallback.
func listRunningProcessNamesPlatform() []string {
	return nil
}
