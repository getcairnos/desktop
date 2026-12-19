//go:build !setup_embed

package main

// embeddedHelperExe is populated at release build time via -tags setup_embed.
var embeddedHelperExe []byte
