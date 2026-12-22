// Package dbfiles embeds the SQL migrations and seed data so the binary (and
// the Docker image) is fully self-contained.
package dbfiles

import "embed"

// Migrations holds the numbered, forward-only schema files.
//
//go:embed migrations/*.sql
var Migrations embed.FS

// Seeds holds idempotent reference/question data.
//
//go:embed seeds/*.sql
var Seeds embed.FS
