//go:build setup_embed

package main

import _ "embed"

//go:embed payload/CairnHelper.exe
var embeddedHelperExe []byte
