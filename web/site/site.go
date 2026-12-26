// Package site embeds the pages around the terminal: catalog, labs, editor, classes, profiles, admin.
package site

import _ "embed"

//go:embed index.html
var index []byte

//go:embed style.css
var style []byte

//go:embed app.js
var app []byte

// Pages maps a path to its file.
var Pages = map[string][]byte{"/": index, "/style.css": style, "/app.js": app}
