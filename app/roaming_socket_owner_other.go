//go:build !windows

package main

func snapshotPlatformSocketOwners(engine *RoamingAIGuardEngine) map[socketOwnerKey]SocketOwnerInfo {
	return make(map[socketOwnerKey]SocketOwnerInfo)
}
