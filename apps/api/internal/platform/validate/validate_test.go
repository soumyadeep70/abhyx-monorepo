package validate

import (
	"errors"
	"net/url"
	"testing"

	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
)

func TestIsUUID(t *testing.T) {
	good := []string{"3f2504e0-4f89-41d3-9a0c-0305e82c3301", "00000000-0000-0000-0000-000000000000"}
	bad := []string{"", "abc", "3f2504e0-4f89-01d3-9a0c-0305e82c3301", "3f2504e04f8941d39a0c0305e82c3301", "u1"}
	for _, g := range good {
		if !IsUUID(g) {
			t.Errorf("%q should be a uuid", g)
		}
	}
	for _, b := range bad {
		if IsUUID(b) {
			t.Errorf("%q should not be a uuid", b)
		}
	}
}

func TestIsEmail(t *testing.T) {
	good := []string{"a@b.co", "first.last+tag@sub.example.com", "o'neil@x.io"}
	bad := []string{"", "plain", "a@b", "a@b.c", ".a@b.co", "a..b@b.co", "a@-b.co", "@b.co", "a@b.co."}
	for _, g := range good {
		if !IsEmail(g) {
			t.Errorf("%q should be valid", g)
		}
	}
	for _, b := range bad {
		if IsEmail(b) {
			t.Errorf("%q should be invalid", b)
		}
	}
}

func TestCollectorShapeMatchesZodFlatten(t *testing.T) {
	c := New()
	c.UUID("question_id", "nope")
	c.StringLen("name", "", 1, 10)
	err := c.Err()
	var ve *apperr.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want ValidationError, got %T", err)
	}
	if ve.FormErrors == nil || len(ve.FieldErrors["question_id"]) != 1 || len(ve.FieldErrors["name"]) != 1 {
		t.Fatalf("unexpected: %+v", ve)
	}
	if New().Err() != nil {
		t.Fatal("empty collector must return nil error")
	}
}

func TestQueryHelpers(t *testing.T) {
	c := New()
	q := url.Values{"page": {"0"}, "page_size": {"20"}, "type": {"video"}}
	if got := c.QueryInt(q, "page_size", 20, 1, 100); got != 20 {
		t.Fatal(got)
	}
	c.QueryInt(q, "page", 1, 1, 1<<30)
	c.QueryEnum(q, "type", "aptitude", "coding")
	err := c.Err()
	var ve *apperr.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want ValidationError, got %T", err)
	}
	if len(ve.FieldErrors["page"]) == 0 || len(ve.FieldErrors["type"]) == 0 {
		t.Fatalf("expected page and type errors: %+v", ve)
	}
}
