//go:build !setup_embed

package main

// Embedded payloads are populated at release build time via -tags setup_embed.
var (
	embeddedHelperExe   []byte
	embeddedEasyTierExe []byte
	embeddedPacketDLL   []byte
	embeddedWintunDLL   []byte
)
