// Package streak records daily practice activity and maintains streak counters.
package streak

import (
	"context"

	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
)

// Recorder records "the student did something today".
type Recorder interface {
	Record(ctx context.Context, q db.Querier, userID string) error
}

// Pg is the Postgres Recorder.
type Pg struct{}

// Record must run inside the caller's transaction so the activity log and the
// streak update are atomic with the action that caused them. Calling it
// repeatedly on the same day is a no-op.
//
// The streak arithmetic happens in ONE SQL statement using DATE subtraction.
// The original computed day differences in JavaScript from `Date.now()`
// against a JS Date built from the DATE column, which is timezone- and
// rounding-sensitive and could reset or inflate a streak near midnight.
func (Pg) Record(ctx context.Context, q db.Querier, userID string) error {
	tag, err := q.Exec(ctx,
		`INSERT INTO student_activity_log (user_id, activity_date) VALUES ($1, CURRENT_DATE)
		 ON CONFLICT (user_id, activity_date) DO NOTHING`, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	_, err = q.Exec(ctx, `
		INSERT INTO student_streaks (user_id, current_streak, longest_streak, last_active_date)
		VALUES ($1, 1, 1, CURRENT_DATE)
		ON CONFLICT (user_id) DO UPDATE SET
		  current_streak = CASE WHEN student_streaks.last_active_date = CURRENT_DATE - 1
		                        THEN student_streaks.current_streak + 1 ELSE 1 END,
		  longest_streak = GREATEST(student_streaks.longest_streak,
		                        CASE WHEN student_streaks.last_active_date = CURRENT_DATE - 1
		                             THEN student_streaks.current_streak + 1 ELSE 1 END),
		  last_active_date = CURRENT_DATE`, userID)
	return err
}
