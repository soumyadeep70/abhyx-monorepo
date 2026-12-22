// Package question is the question bank: browsing for students and content
// management for admins.
package question

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/auth"
	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
	"github.com/abhyx/abhyx/apps/api/internal/platform/validate"
)

// ---------- read models ----------

type Summary struct {
	ID         string    `db:"id" json:"id"`
	Type       string    `db:"type" json:"type"`
	TopicID    string    `db:"topic_id" json:"topic_id"`
	TopicName  string    `db:"topic_name" json:"topic_name"`
	Difficulty string    `db:"difficulty" json:"difficulty"`
	Title      string    `db:"title" json:"title"`
	CreatedAt  time.Time `db:"created_at" json:"created_at"`
}

type Topic struct {
	ID            string  `db:"id" json:"id"`
	Name          string  `db:"name" json:"name"`
	Category      string  `db:"category" json:"category"`
	ParentTopicID *string `db:"parent_topic_id" json:"parent_topic_id"`
}

type base struct {
	ID         string    `db:"id" json:"id"`
	Type       string    `db:"type" json:"type"`
	TopicID    string    `db:"topic_id" json:"topic_id"`
	Difficulty string    `db:"difficulty" json:"difficulty"`
	Title      string    `db:"title" json:"title"`
	Prompt     string    `db:"prompt" json:"prompt"`
	IsActive   bool      `db:"is_active" json:"is_active"`
	CreatedAt  time.Time `db:"created_at" json:"created_at"`
	UpdatedAt  time.Time `db:"updated_at" json:"updated_at"`
	TopicName  string    `db:"topic_name" json:"topic_name"`
}

// AptitudeView is a question with its options; the answer key is admin-only.
type AptitudeView struct {
	base
	Options       json.RawMessage `json:"options"`
	CorrectAnswer json.RawMessage `json:"correct_answer,omitempty"`
}

// CodingView is a coding problem. Only the FIRST test case is exposed; the
// rest are the hidden judge set.
type CodingView struct {
	base
	FunctionSignature *string         `json:"function_signature"`
	StarterCode       json.RawMessage `json:"starter_code"`
	ConstraintsText   *string         `json:"constraints_text"`
	TimeLimitMS       int32           `json:"time_limit_ms"`
	MemoryLimitKB     int32           `json:"memory_limit_kb"`
	Judge0LanguageIDs []int32         `json:"judge0_language_ids"`
	SampleTestCases   json.RawMessage `json:"sample_test_cases"`
}

type aptDetail struct {
	Options       json.RawMessage `db:"options"`
	CorrectAnswer json.RawMessage `db:"correct_answer"`
}

type codeDetail struct {
	FunctionSignature *string         `db:"function_signature"`
	StarterCode       json.RawMessage `db:"starter_code"`
	TestCases         json.RawMessage `db:"test_cases"`
	ConstraintsText   *string         `db:"constraints_text"`
	TimeLimitMS       int32           `db:"time_limit_ms"`
	MemoryLimitKB     int32           `db:"memory_limit_kb"`
	Judge0LanguageIDs []int32         `db:"judge0_language_ids"`
}

// ---------- repository ----------

type ListFilter struct {
	Type, TopicID, Difficulty, CompanyID string
	Page, PageSize                       int
}

type Repository struct{}

func (Repository) List(ctx context.Context, q db.Querier, f ListFilter) ([]Summary, error) {
	conds := []string{"q.is_active"}
	var args []any
	add := func(sql string, v any) {
		args = append(args, v)
		conds = append(conds, fmt.Sprintf(sql, len(args)))
	}
	if f.Type != "" {
		add("q.type::text = $%d", f.Type)
	}
	if f.TopicID != "" {
		add("q.topic_id = $%d", f.TopicID)
	}
	if f.Difficulty != "" {
		add("q.difficulty::text = $%d", f.Difficulty)
	}
	join := ""
	if f.CompanyID != "" {
		args = append(args, f.CompanyID)
		join = fmt.Sprintf("JOIN question_companies qc ON qc.question_id = q.id AND qc.company_id = $%d", len(args))
	}
	args = append(args, f.PageSize, (f.Page-1)*f.PageSize)
	sql := fmt.Sprintf(`
		SELECT q.id, q.type::text AS type, q.topic_id, t.name AS topic_name, q.difficulty::text AS difficulty, q.title, q.created_at
		FROM questions q JOIN topics t ON t.id = q.topic_id %s
		WHERE %s ORDER BY q.created_at DESC, q.id LIMIT $%d OFFSET $%d`,
		join, strings.Join(conds, " AND "), len(args)-1, len(args))
	return db.Select[Summary](ctx, q, sql, args...)
}

func (Repository) Topics(ctx context.Context, q db.Querier) ([]Topic, error) {
	return db.Select[Topic](ctx, q, `SELECT id, name, category::text AS category, parent_topic_id FROM topics ORDER BY category, name`)
}

func (Repository) base(ctx context.Context, q db.Querier, id string) (*base, error) {
	return db.One[base](ctx, q, `
		SELECT q.id, q.type::text AS type, q.topic_id, q.difficulty::text AS difficulty, q.title, q.prompt, q.is_active,
		       q.created_at, q.updated_at, t.name AS topic_name
		FROM questions q JOIN topics t ON t.id = q.topic_id WHERE q.id = $1`, id)
}

// Get returns an *AptitudeView or *CodingView, or (nil, nil) if absent.
// Inactive questions are returned only when includeInactive is set (admins).
func (r Repository) Get(ctx context.Context, q db.Querier, id string, includeAnswer, includeInactive bool) (any, error) {
	b, err := r.base(ctx, q, id)
	if err != nil || b == nil || (!b.IsActive && !includeInactive) {
		return nil, err
	}
	if b.Type == "aptitude" {
		d, err := db.One[aptDetail](ctx, q, `SELECT options, correct_answer FROM aptitude_question_details WHERE question_id = $1`, id)
		if err != nil {
			return nil, err
		}
		v := &AptitudeView{base: *b, Options: json.RawMessage("[]")}
		if d != nil {
			v.Options = d.Options
			if includeAnswer {
				v.CorrectAnswer = d.CorrectAnswer
			}
		}
		return v, nil
	}
	d, err := db.One[codeDetail](ctx, q, `
		SELECT function_signature, starter_code, test_cases, constraints_text, time_limit_ms, memory_limit_kb, judge0_language_ids
		FROM coding_problem_details WHERE question_id = $1`, id)
	if err != nil {
		return nil, err
	}
	v := &CodingView{base: *b, StarterCode: json.RawMessage("null"), SampleTestCases: json.RawMessage("[]"), Judge0LanguageIDs: []int32{}}
	if d != nil {
		v.FunctionSignature, v.ConstraintsText = d.FunctionSignature, d.ConstraintsText
		v.TimeLimitMS, v.MemoryLimitKB = d.TimeLimitMS, d.MemoryLimitKB
		if d.StarterCode != nil {
			v.StarterCode = d.StarterCode
		}
		if d.Judge0LanguageIDs != nil {
			v.Judge0LanguageIDs = d.Judge0LanguageIDs
		}
		var cases []json.RawMessage
		if json.Unmarshal(d.TestCases, &cases) == nil && len(cases) > 0 {
			v.SampleTestCases, _ = json.Marshal(cases[:1])
		}
	}
	return v, nil
}

func (Repository) TopicCategory(ctx context.Context, q db.Querier, topicID string) (string, bool, error) {
	return db.Scalar[string](ctx, q, `SELECT category::text FROM topics WHERE id = $1`, topicID)
}

func (r Repository) CreateAptitude(ctx context.Context, tx db.Querier, in *CreateRequest) (string, error) {
	id, _, err := db.Scalar[string](ctx, tx,
		`INSERT INTO questions (type, topic_id, difficulty, title, prompt) VALUES ('aptitude',$1,$2::question_difficulty,$3,$4) RETURNING id::text`,
		in.TopicID, in.Difficulty, in.Title, in.Prompt)
	if err != nil {
		return "", err
	}
	opts, _ := json.Marshal(in.Options)
	if _, err = tx.Exec(ctx, `INSERT INTO aptitude_question_details (question_id, options, correct_answer) VALUES ($1,$2::jsonb,$3::jsonb)`,
		id, string(opts), string(in.CorrectAnswer)); err != nil {
		return "", err
	}
	return id, r.link(ctx, tx, id, in)
}

func (r Repository) CreateCoding(ctx context.Context, tx db.Querier, in *CreateRequest) (string, error) {
	id, _, err := db.Scalar[string](ctx, tx,
		`INSERT INTO questions (type, topic_id, difficulty, title, prompt) VALUES ('coding',$1,$2::question_difficulty,$3,$4) RETURNING id::text`,
		in.TopicID, in.Difficulty, in.Title, in.Prompt)
	if err != nil {
		return "", err
	}
	starter, _ := json.Marshal(in.StarterCode)
	cases, _ := json.Marshal(in.TestCases)
	if _, err = tx.Exec(ctx, `
		INSERT INTO coding_problem_details
		  (question_id, function_signature, starter_code, test_cases, constraints_text, time_limit_ms, memory_limit_kb, judge0_language_ids)
		VALUES ($1,$2,$3::jsonb,$4::jsonb,$5,$6,$7,$8)`,
		id, in.FunctionSignature, string(starter), string(cases), in.ConstraintsText, in.TimeLimitMS, in.MemoryLimitKB, in.Judge0LanguageIDs); err != nil {
		return "", err
	}
	return id, r.link(ctx, tx, id, in)
}

func (Repository) link(ctx context.Context, tx db.Querier, id string, in *CreateRequest) error {
	for _, t := range in.TagIDs {
		if _, err := tx.Exec(ctx, `INSERT INTO question_tags (question_id, tag_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, id, t); err != nil {
			return err
		}
	}
	for _, c := range in.CompanyIDs {
		if _, err := tx.Exec(ctx, `INSERT INTO question_companies (question_id, company_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, id, c); err != nil {
			return err
		}
	}
	return nil
}

// Deactivate reports whether a row existed.
func (Repository) Deactivate(ctx context.Context, q db.Querier, id string) (bool, error) {
	tag, err := q.Exec(ctx, `UPDATE questions SET is_active = FALSE WHERE id = $1`, id)
	return tag.RowsAffected() > 0, err
}

// ---------- requests ----------

type TestCase struct {
	Input    string `json:"input"`
	Expected string `json:"expected"`
}

// CreateRequest is the union of the aptitude and coding create payloads,
// discriminated by Type.
type CreateRequest struct {
	Type       string   `json:"type"`
	TopicID    string   `json:"topic_id"`
	Difficulty string   `json:"difficulty"`
	Title      string   `json:"title"`
	Prompt     string   `json:"prompt"`
	TagIDs     []string `json:"tag_ids"`
	CompanyIDs []string `json:"company_ids"`

	// aptitude
	Options       []string        `json:"options"`
	CorrectAnswer json.RawMessage `json:"correct_answer"`

	// coding
	FunctionSignature *string           `json:"function_signature"`
	StarterCode       map[string]string `json:"starter_code"`
	TestCases         []TestCase        `json:"test_cases"`
	ConstraintsText   *string           `json:"constraints_text"`
	TimeLimitMSIn     *int              `json:"time_limit_ms"`
	MemoryLimitKBIn   *int              `json:"memory_limit_kb"`
	Judge0LanguageIDs []int32           `json:"judge0_language_ids"`

	TimeLimitMS   int `json:"-"`
	MemoryLimitKB int `json:"-"`
}

func (c *CreateRequest) Validate() error {
	v := validate.New()
	v.OneOf("type", c.Type, "aptitude", "coding")
	v.UUID("topic_id", c.TopicID)
	v.OneOf("difficulty", c.Difficulty, "easy", "medium", "hard")
	v.StringLen("title", c.Title, 1, 0)
	v.StringLen("prompt", c.Prompt, 1, 0)
	v.UUIDs("tag_ids", c.TagIDs)
	v.UUIDs("company_ids", c.CompanyIDs)
	if c.TagIDs == nil {
		c.TagIDs = []string{}
	}
	if c.CompanyIDs == nil {
		c.CompanyIDs = []string{}
	}
	switch c.Type {
	case "aptitude":
		if len(c.Options) < 2 {
			v.Add("options", "Too small: expected array to have >=2 items")
		}
		var obj map[string]any
		if len(c.CorrectAnswer) == 0 || json.Unmarshal(c.CorrectAnswer, &obj) != nil || obj == nil {
			v.Add("correct_answer", "Invalid input: expected record")
		}
	case "coding":
		if len(c.TestCases) < 1 {
			v.Add("test_cases", "Too small: expected array to have >=1 items")
		}
		for i, tc := range c.TestCases {
			// Judge0 treats an empty expected output as "nothing to compare", so a case with
			// no expectation would "pass" any program.
			if strings.TrimSpace(tc.Expected) == "" {
				v.Add(fmt.Sprintf("test_cases.%d.expected", i), "Too small: expected string to have >=1 characters")
			}
		}
		c.TimeLimitMS, c.MemoryLimitKB = 2000, 131072
		if c.TimeLimitMSIn != nil {
			if *c.TimeLimitMSIn <= 0 {
				v.Add("time_limit_ms", "Too small: expected number to be >0")
			}
			c.TimeLimitMS = *c.TimeLimitMSIn
		}
		if c.MemoryLimitKBIn != nil {
			if *c.MemoryLimitKBIn <= 0 {
				v.Add("memory_limit_kb", "Too small: expected number to be >0")
			}
			c.MemoryLimitKB = *c.MemoryLimitKBIn
		}
		if c.Judge0LanguageIDs == nil {
			c.Judge0LanguageIDs = []int32{}
		}
		if c.StarterCode == nil {
			c.StarterCode = map[string]string{}
		}
	}
	return v.Err()
}

// ---------- service & handler ----------

type Service struct {
	db   db.DB
	repo Repository
}

func NewService(d db.DB) *Service { return &Service{db: d} }

// Get is exported for features that embed a question (adaptive next, coding problem).
func (s *Service) Get(ctx context.Context, id string, includeAnswer, includeInactive bool) (any, error) {
	return s.repo.Get(ctx, s.db, id, includeAnswer, includeInactive)
}

func (s *Service) Create(ctx context.Context, in *CreateRequest) (string, error) {
	cat, found, err := s.repo.TopicCategory(ctx, s.db, in.TopicID)
	if err != nil {
		return "", err
	}
	if !found {
		return "", apperr.Conflict("Referenced resource does not exist", "topic_id")
	}
	if cat != in.Type {
		return "", apperr.BadRequest(fmt.Sprintf("Question type (%s) must match the topic's category (%s)", in.Type, cat))
	}
	var id string
	err = s.db.WithTx(ctx, func(tx db.Querier) error {
		var err error
		if in.Type == "aptitude" {
			id, err = s.repo.CreateAptitude(ctx, tx, in)
		} else {
			id, err = s.repo.CreateCoding(ctx, tx, in)
		}
		return err
	})
	return id, err
}

type Handler struct{ svc *Service }

func NewHandler(s *Service) *Handler { return &Handler{s} }

func (h *Handler) List(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	v := validate.New()
	f := ListFilter{
		Type:       v.QueryEnum(q, "type", "aptitude", "coding"),
		TopicID:    v.QueryUUID(q, "topic_id"),
		Difficulty: v.QueryEnum(q, "difficulty", "easy", "medium", "hard"),
		CompanyID:  v.QueryUUID(q, "company_id"),
		Page:       v.QueryInt(q, "page", 1, 1, 1<<30),
		PageSize:   v.QueryInt(q, "page_size", 20, 1, 100),
	}
	if err := v.Err(); err != nil {
		return err
	}
	rows, err := h.svc.repo.List(r.Context(), h.svc.db, f)
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"questions": rows, "page": f.Page, "page_size": f.PageSize})
	return nil
}

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) error {
	admin := auth.MustPrincipal(r.Context()).Role == auth.RoleAdmin
	v, err := h.svc.Get(r.Context(), r.PathValue("questionId"), admin, admin)
	if err != nil {
		return err
	}
	if v == nil {
		return apperr.NotFound("Question not found")
	}
	httpx.OK(w, map[string]any{"question": v})
	return nil
}

func (h *Handler) Create(w http.ResponseWriter, r *http.Request) error {
	var req CreateRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	id, err := h.svc.Create(r.Context(), &req)
	if err != nil {
		return err
	}
	httpx.Created(w, map[string]any{"id": id})
	return nil
}

func (h *Handler) Deactivate(w http.ResponseWriter, r *http.Request) error {
	ok, err := h.svc.repo.Deactivate(r.Context(), h.svc.db, r.PathValue("questionId"))
	if err != nil {
		return err
	}
	if !ok {
		return apperr.NotFound("Question not found")
	}
	httpx.NoContent(w)
	return nil
}

func (h *Handler) Topics(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.svc.repo.Topics(r.Context(), h.svc.db)
	if err != nil {
		return err
	}
	httpx.OK(w, map[string]any{"topics": rows})
	return nil
}
