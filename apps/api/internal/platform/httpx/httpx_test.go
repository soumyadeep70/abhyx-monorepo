package httpx

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/jackc/pgx/v5/pgconn"
)

func do(h http.Handler, method, path string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(
		context.Background(),
		method,
		path,
		nil,
	)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestWriteErrorMapping(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		msg    string
	}{
		{"api error", apperr.Forbidden("nope"), 403, "nope"},
		{"validation", &apperr.ValidationError{FormErrors: []string{}, FieldErrors: map[string][]string{"email": {"bad"}}}, 400, "Validation failed"},
		{"unique", &pgconn.PgError{Code: "23505", Detail: "Key exists"}, 409, "Duplicate resource"},
		{"fk", &pgconn.PgError{Code: "23503"}, 409, "Referenced resource does not exist"},
		{"bad uuid", &pgconn.PgError{Code: "22P02"}, 400, "Malformed identifier or value"},
		{"check", &pgconn.PgError{Code: "23514"}, 400, "Value violates a database constraint"},
		{"unknown", errors.New("secret internals"), 500, "Internal server error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := HandlerFunc(func(http.ResponseWriter, *http.Request) error { return c.err })
			rec := do(h, "GET", "/x", nil)
			if rec.Code != c.status {
				t.Fatalf("status %d want %d", rec.Code, c.status)
			}
			var body struct {
				Error struct{ Message string }
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if body.Error.Message != c.msg {
				t.Fatalf("message %q want %q", body.Error.Message, c.msg)
			}
			if strings.Contains(rec.Body.String(), "secret internals") {
				t.Fatal("internal error text leaked")
			}
		})
	}
}

type reqBody struct {
	Name string `json:"name"`
	N    int    `json:"n"`
}

func (r *reqBody) Validate() error {
	if r.Name == "" {
		return &apperr.ValidationError{FormErrors: []string{}, FieldErrors: map[string][]string{"name": {"required"}}}
	}
	return nil
}

func TestDecodeJSON(t *testing.T) {
	decode := func(body, ct string) error {
		req := httptest.NewRequestWithContext(
			context.Background(),
			http.MethodPost,
			"/",
			strings.NewReader(body),
		)
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		var dst reqBody
		return DecodeJSON(httptest.NewRecorder(), req, &dst)
	}
	if err := decode(`{"name":"a"}`, "application/json"); err != nil {
		t.Fatal(err)
	}
	var ve *apperr.ValidationError
	if err := decode(``, "application/json"); !errors.As(err, &ve) {
		t.Fatalf("empty body should fail validation, got %v", err)
	}
	if err := decode(`{"name":`, "application/json"); err == nil || err.Error() != "Invalid JSON body" {
		t.Fatalf("malformed json should be a 400, got %v", err)
	}
	if err := decode(`{"name":"a","n":"x"}`, "application/json"); !errors.As(err, &ve) || ve.FieldErrors["n"] == nil {
		t.Fatalf("type mismatch should be a field error, got %v", err)
	}
	if err := decode(`{"name":"a"}`, "text/plain"); !errors.As(err, &ve) {
		t.Fatalf("non-json content type is ignored like express.json, then fails validation: %v", err)
	}
}

func TestRateLimiterFixedWindow(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewRateLimiter(RateLimitOptions{Limit: 2, Window: time.Minute, Now: func() time.Time { return now }})
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }), l.Middleware())
	for i, want := range []int{200, 200, 429} {
		if got := do(h, "GET", "/", nil).Code; got != want {
			t.Fatalf("request %d: %d want %d", i, got, want)
		}
	}
	rec := do(h, "GET", "/", nil)
	if rec.Header().Get("RateLimit-Remaining") != "0" || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("missing limit headers: %v", rec.Header())
	}
	now = now.Add(61 * time.Second)
	if got := do(h, "GET", "/", nil).Code; got != 200 {
		t.Fatalf("window should have reset, got %d", got)
	}
}

func TestClientIP(t *testing.T) {
	req := httptest.NewRequestWithContext(
		context.Background(),
		http.MethodGet,
		"/",
		nil,
	)
	req.RemoteAddr = "10.0.0.9:1234"
	req.Header.Set("X-Forwarded-For", "6.6.6.6, 203.0.113.7")
	if ip := ClientIP(req, 1); ip != "203.0.113.7" {
		t.Fatalf("1 trusted hop must use the right-most entry, got %s", ip)
	}
	if ip := ClientIP(req, 0); ip != "10.0.0.9" {
		t.Fatalf("0 hops must ignore XFF, got %s", ip)
	}
	if ip := ClientIP(req, 5); ip != "10.0.0.9" {
		t.Fatalf("spoofed/short chain falls back to socket, got %s", ip)
	}
}

func TestCORS(t *testing.T) {
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }), CORS([]string{"http://ok.test"}, false))
	if rec := do(h, "GET", "/", map[string]string{"Origin": "http://ok.test"}); rec.Header().Get("Access-Control-Allow-Origin") != "http://ok.test" || rec.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatal("allowed origin must be reflected with credentials")
	}
	if rec := do(h, "GET", "/", map[string]string{"Origin": "http://evil.test"}); rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("unlisted origin must get no CORS headers")
	}
	rec := do(h, "OPTIONS", "/", map[string]string{"Origin": "http://ok.test", "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "authorization"})
	if rec.Code != 204 || rec.Header().Get("Access-Control-Allow-Headers") != "authorization" {
		t.Fatalf("bad preflight: %d %v", rec.Code, rec.Header())
	}
}

func TestGzipAndTrailingSlash(t *testing.T) {
	big := strings.Repeat("a", 3000)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		JSON(w, 200, map[string]string{"p": r.URL.Path, "d": big})
	})
	h := Chain(inner, StripTrailingSlash(), Gzip())
	rec := do(h, "GET", "/companies/", map[string]string{"Accept-Encoding": "gzip"})
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatal("large JSON should be gzipped")
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(zr)
	if !strings.Contains(string(raw), `"p":"/companies"`) {
		t.Fatalf("trailing slash not stripped: %s", raw[:60])
	}
	if rec := do(h, "GET", "/x", nil); rec.Header().Get("Content-Encoding") != "" {
		t.Fatal("no gzip without Accept-Encoding")
	}
}

func TestRecover(t *testing.T) {
	h := Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }), Recover())
	if rec := do(h, "GET", "/", nil); rec.Code != 500 || !strings.Contains(rec.Body.String(), "Internal server error") {
		t.Fatalf("panic not converted: %d %s", rec.Code, rec.Body.String())
	}
}
