// Package skillmap stores per-topic strong/weak/improving classifications
// (student_skill_map) written by the weak-topic analysis and read by the
// adaptive picker and roadmap generator.
package skillmap

import (
	"context"

	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
)

type Status string

const (
	Strong    Status = "strong"
	Weak      Status = "weak"
	Improving Status = "improving"
)

// Repository is stateless; pass the Querier per call.
type Repository struct{}

func (Repository) Upsert(ctx context.Context, q db.Querier, userID, topicID string, s Status) error {
	_, err := q.Exec(ctx,
		`INSERT INTO student_skill_map (user_id, topic_id, status, last_analyzed) VALUES ($1,$2,$3::skill_status, now())
		 ON CONFLICT (user_id, topic_id) DO UPDATE SET status = EXCLUDED.status, last_analyzed = now()`,
		userID, topicID, string(s))
	return err
}

// TopicIDs lists a user's topics with the given status within a category.
func (Repository) TopicIDs(ctx context.Context, q db.Querier, userID string, s Status, category string) ([]string, error) {
	return db.Strings(ctx, q,
		`SELECT ssm.topic_id::text FROM student_skill_map ssm JOIN topics t ON t.id = ssm.topic_id
		 WHERE ssm.user_id = $1 AND ssm.status = $2::skill_status AND t.category::text = $3`,
		userID, string(s), category)
}

// WeakTopicNames lists the names of every weak topic (any category).
func (Repository) WeakTopicNames(ctx context.Context, q db.Querier, userID string) ([]string, error) {
	return db.Strings(ctx, q,
		`SELECT t.name FROM student_skill_map ssm JOIN topics t ON t.id = ssm.topic_id
		 WHERE ssm.user_id = $1 AND ssm.status = 'weak' ORDER BY t.name`, userID)
}
