// Package docs embeds the description of the api, and Swagger UI to read and try it.
package docs

import (
	_ "embed"
	"mime"
)

//go:embed docs.html
var page []byte

//go:embed openapi.yaml
var spec []byte

// Pages maps a path to its file.
var Pages = map[string][]byte{"/docs": page, "/openapi.yaml": spec}

func init() { mime.AddExtensionType(".yaml", "application/yaml") }
