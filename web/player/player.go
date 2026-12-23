// package player embeds the terminal and live sessions pages.
package player

import _ "embed"

//go:embed index.html
var index []byte

//go:embed live.html
var live []byte

// Pages maps a path to its html.
var Pages = map[string][]byte{"/play": index, "/live": live}
