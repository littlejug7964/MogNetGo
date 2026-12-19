// Package migrations embeds the SQL migrations, applied in file-name order.
package migrations

import "embed"

// FS holds the numbered migration files.
//
//go:embed *.sql
var FS embed.FS
