// Package migrations holds Lambda's single goose migration history.
package migrations

import "embed"

// FS contains every migration file.
//
//go:embed *.sql
var FS embed.FS
