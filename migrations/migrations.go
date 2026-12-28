// Package migrations хранит SQL-миграции внутри бинарника: образу не нужны
// отдельные файлы.
package migrations

import "embed"

// FS содержит миграции в формате goose.
//
//go:embed *.sql
var FS embed.FS
