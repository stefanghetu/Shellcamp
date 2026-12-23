// Package migrations embeds the SQL files, so tests can build a schema without the migrate CLI.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
