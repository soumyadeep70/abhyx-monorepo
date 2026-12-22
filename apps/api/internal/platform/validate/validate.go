// Package validate is a tiny request-validation toolkit. It plays the role
// zod played in the original service: collect every problem, then return one
// ValidationError shaped like zod's flatten() so API clients see no change.
package validate

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
)

// Collector accumulates field errors.
type Collector struct {
	fields map[string][]string
	form   []string
}

func New() *Collector { return &Collector{fields: map[string][]string{}} }

// Add records a problem for a field.
func (c *Collector) Add(field, msg string) { c.fields[field] = append(c.fields[field], msg) }

// Form records a problem not tied to one field.
func (c *Collector) Form(msg string) { c.form = append(c.form, msg) }

// Err returns nil when nothing was recorded.
func (c *Collector) Err() error {
	if len(c.fields) == 0 && len(c.form) == 0 {
		return nil
	}
	form := c.form
	if form == nil {
		form = []string{}
	}
	return &apperr.ValidationError{FormErrors: form, FieldErrors: c.fields}
}

var uuidRe = regexp.MustCompile(`^(?i:[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`)

// IsUUID mirrors zod's strict uuid check.
func IsUUID(s string) bool { return uuidRe.MatchString(s) }

var domainLabel = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?$`)
var localRe = regexp.MustCompile(`^[A-Za-z0-9_'+\-.]*[A-Za-z0-9_+\-]$`)

// IsEmail applies the same shape rules as zod's email().
func IsEmail(s string) bool {
	at := strings.LastIndex(s, "@")
	if at <= 0 || at == len(s)-1 {
		return false
	}
	local, domain := s[:at], s[at+1:]
	if strings.HasPrefix(local, ".") || strings.Contains(local, "..") || !localRe.MatchString(local) {
		return false
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return false
	}
	for i, l := range labels {
		if l == "" || !domainLabel.MatchString(l) {
			return false
		}
		if i == len(labels)-1 && (len(l) < 2 || !regexp.MustCompile(`^[A-Za-z]+$`).MatchString(l)) {
			return false
		}
	}
	return true
}

// UUID checks a required uuid field.
func (c *Collector) UUID(field, v string) {
	if v == "" {
		c.Add(field, "Invalid input: expected string, received undefined")
		return
	}
	if !IsUUID(v) {
		c.Add(field, "Invalid UUID")
	}
}

// OptUUID checks an optional uuid field (nil/empty is fine).
func (c *Collector) OptUUID(field string, v *string) {
	if v != nil && !IsUUID(*v) {
		c.Add(field, "Invalid UUID")
	}
}

// UUIDs checks every element of a uuid list.
func (c *Collector) UUIDs(field string, vs []string) {
	for i, v := range vs {
		if !IsUUID(v) {
			c.Add(field+"."+strconv.Itoa(i), "Invalid UUID")
		}
	}
}

// StringLen checks a required string with a min/max rune length (max<=0: unbounded).
func (c *Collector) StringLen(field, v string, min, max int) {
	n := len([]rune(v))
	if n < min {
		if min == 1 {
			c.Add(field, "Too small: expected string to have >=1 characters")
		} else {
			c.Add(field, "Too small: expected string to have >="+strconv.Itoa(min)+" characters")
		}
	}
	if max > 0 && n > max {
		c.Add(field, "Too big: expected string to have <="+strconv.Itoa(max)+" characters")
	}
}

// IntRange checks lo <= v <= hi.
func (c *Collector) IntRange(field string, v, lo, hi int) {
	if v < lo {
		c.Add(field, "Too small: expected number to be >="+strconv.Itoa(lo))
	}
	if v > hi {
		c.Add(field, "Too big: expected number to be <="+strconv.Itoa(hi))
	}
}

// OneOf checks membership in an enum.
func (c *Collector) OneOf(field, v string, allowed ...string) {
	for _, a := range allowed {
		if v == a {
			return
		}
	}
	c.Add(field, "Invalid option: expected one of "+quoteJoin(allowed))
}

func quoteJoin(vs []string) string {
	q := make([]string, len(vs))
	for i, v := range vs {
		q[i] = strconv.Quote(v)
	}
	return strings.Join(q, "|")
}

// QueryInt parses an optional integer query param with a default, z.coerce style.
func (c *Collector) QueryInt(q url.Values, field string, def, lo, hi int) int {
	raw, present := q[field]
	if !present || len(raw) == 0 {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw[0]))
	if err != nil {
		c.Add(field, "Invalid input: expected number, received NaN")
		return def
	}
	c.IntRange(field, n, lo, hi)
	return n
}

// QueryEnum reads an optional enum query param; returns "" when absent.
func (c *Collector) QueryEnum(q url.Values, field string, allowed ...string) string {
	v := q.Get(field)
	if v == "" {
		return ""
	}
	c.OneOf(field, v, allowed...)
	return v
}

// QueryUUID reads an optional uuid query param; returns "" when absent.
func (c *Collector) QueryUUID(q url.Values, field string) string {
	v := q.Get(field)
	if v == "" {
		return ""
	}
	if !IsUUID(v) {
		c.Add(field, "Invalid UUID")
	}
	return v
}
