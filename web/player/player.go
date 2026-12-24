// package player embeds the terminal and live sessions pages.
package player

import _ "embed"

//go:embed index.html
var index []byte

//go:embed live.html
var live []byte

//go:embed common.js
var common []byte

// Pages maps a path to its file.
var Pages = map[string][]byte{"/play": index, "/live": live, "/common.js": common}
