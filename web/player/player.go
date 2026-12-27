// package player embeds the terminal and live sessions pages.
package player

import "embed"

//go:embed *.html *.js xterm
var files embed.FS

// Pages maps a path to its file. xterm is 5.5.0, with addon-fit 0.10.0, from npm.
var Pages = map[string][]byte{
	"/play": file("index.html"), "/live": file("live.html"), "/common.js": file("common.js"),
	"/xterm.js": file("xterm/xterm.js"), "/xterm.css": file("xterm/xterm.css"), "/addon-fit.js": file("xterm/addon-fit.js"),
}

func file(name string) []byte {
	b, err := files.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return b
}
