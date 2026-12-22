// Package dbtest provides a DB stand-in for unit tests of services whose
// repositories are faked: transactions simply run the callback.
package dbtest

import (
	"context"

	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
)

// Fake satisfies db.DB. Direct queries panic (a fake repository must be used).
type Fake struct{ db.Querier }

// WithTx runs fn without a real transaction.
func (Fake) WithTx(_ context.Context, fn func(tx db.Querier) error) error { return fn(nil) }
