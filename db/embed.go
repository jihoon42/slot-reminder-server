// Package db carries the goose migrations as an embedded filesystem so the
// server binary can migrate its own database (`slotreminder migrate up`)
// without shipping the SQL files separately.
package db

import "embed"

// Migrations holds db/migrations/*.sql. goose reads them through SetBaseFS
// with "migrations" as the directory.
//
//go:embed migrations/*.sql
var Migrations embed.FS
