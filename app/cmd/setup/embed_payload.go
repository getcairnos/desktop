//go:build setup_embed

package main

import _ "embed"

//go:embed payload/CairnHelper.exe
var embeddedHelperExe []byte

//go:embed payload/easytier-core.exe
var embeddedEasyTierExe []byte

//go:embed payload/Packet.dll
var embeddedPacketDLL []byte

//go:embed payload/wintun.dll
var embeddedWintunDLL []byte
