//go:build windows

package main

// listRunningProcessNamesPlatform enumerates active Windows executable names via Win32
// CreateToolhelp32Snapshot (<0.3ms, zero drivers, zero WMI, zero window titles or cmdline args).
func listRunningProcessNamesPlatform() []string {
	procs, err := snapshotRunningProcesses()
	if err != nil || len(procs) == 0 {
		return nil
	}
	names := make([]string, 0, len(procs))
	for _, p := range procs {
		if p.ExeName != "" {
			names = append(names, p.ExeName)
		}
	}
	return names
}
