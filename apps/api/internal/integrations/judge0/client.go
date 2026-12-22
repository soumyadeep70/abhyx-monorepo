// Package judge0 is the Judge0 CE client. Submissions are created and then
// polled until a terminal status (no webhooks, so it deploys without a
// public callback URL).
package judge0

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
)

// Status is the platform's normalized verdict (matches the submission_status enum).
type Status string

const (
	Accepted     Status = "accepted"
	WrongAnswer  Status = "wrong_answer"
	TLE          Status = "tle"
	CompileError Status = "compile_error"
	RuntimeError Status = "runtime_error"
	Pending      Status = "pending"
)

// Severity orders statuses worst-first; used to pick one representative verdict.
var Severity = map[Status]int{CompileError: 0, RuntimeError: 1, TLE: 2, WrongAnswer: 3, Accepted: 4, Pending: 5}

// LanguageIDs maps platform language names to Judge0 CE ids.
var LanguageIDs = map[string]int{"python": 71, "javascript": 63, "java": 62, "cpp": 54, "sql": 82}

// MapStatus converts a Judge0 status id. Ids 13 (internal error) and 14
// (exec format error) are terminal failures of the run; the original mapped
// them to "pending", which let a submission be graded "accepted" with failing
// test cases.
func MapStatus(id int) Status {
	switch {
	case id == 3:
		return Accepted
	case id == 4:
		return WrongAnswer
	case id == 5:
		return TLE
	case id == 6:
		return CompileError
	case id >= 7 && id <= 14:
		return RuntimeError
	default:
		return Pending
	}
}

// IsTerminal reports whether Judge0 has finished with the submission.
func IsTerminal(id int) bool { return id >= 3 && id <= 14 }

// Result is one finished run.
type Result struct {
	StatusID int
	Status   Status
	Time     *float64 // seconds
	MemoryKB *int
}

// Runner is what the coding service depends on.
type Runner interface {
	Create(ctx context.Context, p CreateParams) (token string, err error)
	PollUntilDone(ctx context.Context, token string) (*Result, error)
}

type CreateParams struct {
	LanguageID     int
	SourceCode     string
	Stdin          string
	ExpectedOutput string
	TimeLimitSecs  float64
	MemoryLimitKB  int
}

// Client implements Runner over HTTP.
type Client struct {
	base         string
	headers      map[string]string
	http         *http.Client
	pollInterval time.Duration
	pollAttempts int
}

type Options struct {
	BaseURL      string
	APIKey       string
	APIHost      string // set only for RapidAPI
	PollInterval time.Duration
	PollAttempts int
}

func New(o Options) *Client {
	h := map[string]string{"Content-Type": "application/json"}
	if o.APIKey != "" {
		if o.APIHost != "" {
			h["X-RapidAPI-Key"], h["X-RapidAPI-Host"] = o.APIKey, o.APIHost
		} else {
			h["X-Auth-Token"] = o.APIKey
		}
	}
	return &Client{base: strings.TrimRight(o.BaseURL, "/"), headers: h, http: &http.Client{Timeout: 15 * time.Second},
		pollInterval: o.PollInterval, pollAttempts: o.PollAttempts}
}

func (c *Client) do(ctx context.Context, method, path string, body any) ([]byte, error) {
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rdr)
	if err != nil {
		return nil, err
	}
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, apperr.BadGateway("Judge0 request failed").WithCause(err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var up any
		if json.Unmarshal(raw, &up) != nil {
			up = string(raw)
		}
		return nil, apperr.BadGateway("Judge0 submission failed", map[string]any{"upstream": up})
	}
	return raw, nil
}

func (c *Client) Create(ctx context.Context, p CreateParams) (string, error) {
	payload := map[string]any{
		"language_id":    p.LanguageID,
		"source_code":    p.SourceCode,
		"stdin":          p.Stdin,
		"cpu_time_limit": p.TimeLimitSecs,
		"memory_limit":   p.MemoryLimitKB,
	}
	if p.ExpectedOutput != "" {
		payload["expected_output"] = p.ExpectedOutput
	}
	raw, err := c.do(ctx, http.MethodPost, "/submissions?base64_encoded=false&wait=false", payload)
	if err != nil {
		return "", err
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Token == "" {
		return "", apperr.BadGateway("Judge0 submission failed", "no token returned")
	}
	return out.Token, nil
}

func (c *Client) result(ctx context.Context, token string) (*Result, error) {
	q := url.Values{"base64_encoded": {"false"}, "fields": {"status,stdout,stderr,compile_output,time,memory"}}
	raw, err := c.do(ctx, http.MethodGet, "/submissions/"+url.PathEscape(token)+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var d struct {
		Status struct {
			ID int `json:"id"`
		} `json:"status"`
		Time   *string `json:"time"`
		Memory *int    `json:"memory"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, apperr.BadGateway("Judge0 returned malformed JSON").WithCause(err)
	}
	r := &Result{StatusID: d.Status.ID, Status: MapStatus(d.Status.ID), MemoryKB: d.Memory}
	if d.Time != nil {
		if f, err := strconv.ParseFloat(*d.Time, 64); err == nil {
			r.Time = &f
		}
	}
	return r, nil
}

// PollUntilDone polls until a terminal status, bounded by the configured attempts.
func (c *Client) PollUntilDone(ctx context.Context, token string) (*Result, error) {
	for i := 0; i < c.pollAttempts; i++ {
		r, err := c.result(ctx, token)
		if err != nil {
			return nil, err
		}
		if IsTerminal(r.StatusID) {
			return r, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(c.pollInterval):
		}
	}
	return nil, apperr.BadGateway("Judge0 submission timed out waiting for a result")
}
