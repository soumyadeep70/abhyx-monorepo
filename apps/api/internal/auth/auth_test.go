package auth

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/abhyx/abhyx/apps/api/internal/platform/apperr"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db"
	"github.com/abhyx/abhyx/apps/api/internal/platform/db/dbtest"
	"github.com/abhyx/abhyx/apps/api/internal/platform/httpx"
)

type fakeRepo struct {
	users    map[string]*credential
	sessions map[string]*sessionWithUser
	extended int
	onboard  []string
}

func newFake() *fakeRepo {
	return &fakeRepo{users: map[string]*credential{}, sessions: map[string]*sessionWithUser{}}
}

func (f *fakeRepo) UserCredentialByEmail(_ context.Context, _ db.Querier, e string) (*credential, error) {
	return f.users[e], nil
}
func (f *fakeRepo) EmailExists(_ context.Context, _ db.Querier, e string) (bool, error) {
	_, ok := f.users[e]
	return ok, nil
}
func (f *fakeRepo) CreateUser(_ context.Context, _ db.Querier, in newUser) (*User, error) {
	u := User{ID: "u-" + in.Email, Email: in.Email, FullName: in.FullName, Role: RoleStudent, IsActive: true}
	f.users[in.Email] = &credential{User: u}
	return &u, nil
}
func (f *fakeRepo) CreateCredential(_ context.Context, _ db.Querier, id, h string) error {
	for _, c := range f.users {
		if c.ID == id {
			c.PasswordHash = &h
		}
	}
	return nil
}
func (f *fakeRepo) CreateSession(_ context.Context, _ db.Querier, uid, tok string, exp time.Time, _, _ string) error {
	for _, c := range f.users {
		if c.ID == uid {
			f.sessions[tok] = &sessionWithUser{SessionID: "s-" + tok, SessionToken: tok, SessionExpiresAt: exp, User: c.User}
		}
	}
	return nil
}
func (f *fakeRepo) SessionByToken(_ context.Context, _ db.Querier, t string) (*sessionWithUser, error) {
	return f.sessions[t], nil
}
func (f *fakeRepo) ExtendSession(_ context.Context, _ db.Querier, id string, exp time.Time) error {
	f.extended++
	for _, s := range f.sessions {
		if s.SessionID == id {
			s.SessionExpiresAt = exp
		}
	}
	return nil
}
func (f *fakeRepo) DeleteSessionByToken(_ context.Context, _ db.Querier, t string) error {
	delete(f.sessions, t)
	return nil
}
func (f *fakeRepo) DeleteSessionByID(_ context.Context, _ db.Querier, id string) error {
	for k, s := range f.sessions {
		if s.SessionID == id {
			delete(f.sessions, k)
		}
	}
	return nil
}
func (f *fakeRepo) AttachOnboarding(_ context.Context, _ db.Querier, _ string, tiers []string) error {
	f.onboard = tiers
	return nil
}

func svcWithClock(f *fakeRepo, now *time.Time) *Service {
	return newService(dbtest.Fake{}, f, slog.New(slog.NewTextHandler(io.Discard, nil)), Options{
		Secret: "0123456789abcdef0123456789abcdef", SessionTTL: 30 * 24 * time.Hour, UpdateAge: 24 * time.Hour,
		BcryptCost: 4, Now: func() time.Time { return *now },
	})
}

func TestRegisterLoginAndDuplicate(t *testing.T) {
	now := time.Now()
	f := newFake()
	s := svcWithClock(f, &now)
	res, err := s.Register(context.Background(), RegisterInput{Email: "A@Student.com", Password: "password123", FullName: "A", TargetTierIDs: []string{"t1"}}, ClientInfo{})
	if err != nil || res.Token == "" || res.User.Email != "a@student.com" || f.onboard[0] != "t1" {
		t.Fatalf("register: %+v %v", res, err)
	}
	_, err = s.Register(context.Background(), RegisterInput{Email: "a@student.com", Password: "password123", FullName: "A"}, ClientInfo{})
	if e, ok := apperr.As(err); !ok || e.Status != 409 {
		t.Fatalf("duplicate must be 409, got %v", err)
	}
	if _, err = s.Login(context.Background(), "A@student.com", "password123", ClientInfo{}); err != nil {
		t.Fatalf("login: %v", err)
	}
	for _, c := range []struct{ e, p string }{{"a@student.com", "wrong-pass"}, {"nobody@x.com", "password123"}} {
		_, err = s.Login(context.Background(), c.e, c.p, ClientInfo{})
		if e, ok := apperr.As(err); !ok || e.Status != 401 || e.Message != "Invalid email or password" {
			t.Fatalf("bad creds must be a uniform 401, got %v", err)
		}
	}
}

func TestInactiveUserCannotLogin(t *testing.T) {
	now := time.Now()
	f := newFake()
	s := svcWithClock(f, &now)
	_, _ = s.Register(context.Background(), RegisterInput{Email: "a@x.com", Password: "password123", FullName: "A"}, ClientInfo{})
	f.users["a@x.com"].IsActive = false
	if _, err := s.Login(context.Background(), "a@x.com", "password123", ClientInfo{}); err == nil {
		t.Fatal("inactive account must not get a session")
	}
}

func TestSessionSlidingExpiry(t *testing.T) {
	now := time.Now()
	f := newFake()
	s := svcWithClock(f, &now)
	res, _ := s.Register(context.Background(), RegisterInput{Email: "a@x.com", Password: "password123", FullName: "A"}, ClientInfo{})

	if sess, _ := s.Authenticate(context.Background(), res.Token); sess == nil || f.extended != 0 {
		t.Fatal("fresh session must validate without renewal")
	}
	now = now.Add(25 * time.Hour)
	if sess, _ := s.Authenticate(context.Background(), res.Token); sess == nil || f.extended != 1 {
		t.Fatalf("session older than updateAge must be extended (extended=%d)", f.extended)
	}
	now = now.Add(31 * 24 * time.Hour)
	if sess, _ := s.Authenticate(context.Background(), res.Token); sess != nil {
		t.Fatal("expired session must not authenticate")
	}
	if len(f.sessions) != 0 {
		t.Fatal("expired session row should be purged")
	}
}

func TestSignedTokens(t *testing.T) {
	sg := NewSigner("0123456789abcdef0123456789abcdef")
	signed := sg.Sign("abc123")
	if tok, ok := sg.Open(signed); !ok || tok != "abc123" {
		t.Fatal("valid signature must open")
	}
	if tok, ok := sg.Open("abc123"); !ok || tok != "abc123" {
		t.Fatal("unsigned bearer is accepted like the better-auth bearer plugin")
	}
	if _, ok := sg.Open("abc123.AAAA"); ok {
		t.Fatal("tampered signature must be rejected")
	}
}

func TestPasswordHashCompat(t *testing.T) {
	h, _ := HashPassword("pässword-", 4)
	if !VerifyPassword("pässword-", h) || VerifyPassword("other", h) {
		t.Fatal("hash/verify round trip failed")
	}
	long := string(make([]byte, 100))
	long = "x" + long
	h2, err := HashPassword(long, 4)
	if err != nil || !VerifyPassword(long, h2) {
		t.Fatalf("passwords >72 bytes must not error: %v", err)
	}
}

type stubAuth struct{ sess *ActiveSession }

func (s stubAuth) Authenticate(context.Context, string) (*ActiveSession, error) { return s.sess, nil }

func TestMiddleware(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := MustPrincipal(r.Context())
		_, _ = w.Write([]byte(p.ID))
	})
	call := func(a Authenticator, hdr string, mws ...httpx.Middleware) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(
			context.Background(),
			http.MethodGet,
			"/users/u1",
			nil,
		)
		req.SetPathValue("userId", "u1")
		if hdr != "" {
			req.Header.Set("Authorization", hdr)
		}
		rec := httptest.NewRecorder()
		httpx.Chain(ok, append([]httpx.Middleware{RequireAuth(a)}, mws...)...).ServeHTTP(rec, req)
		return rec
	}
	student := &ActiveSession{User: User{ID: "u1", Role: RoleStudent, IsActive: true}}
	if r := call(stubAuth{student}, ""); r.Code != 401 {
		t.Fatalf("no header: %d", r.Code)
	}
	if r := call(stubAuth{nil}, "Bearer x"); r.Code != 401 {
		t.Fatalf("unknown session: %d", r.Code)
	}
	if r := call(stubAuth{&ActiveSession{User: User{ID: "u1", IsActive: false}}}, "Bearer x"); r.Code != 401 {
		t.Fatalf("inactive: %d", r.Code)
	}
	if r := call(stubAuth{student}, "Bearer x", SelfOrAdmin("userId")); r.Code != 200 || r.Body.String() != "u1" {
		t.Fatalf("self: %d", r.Code)
	}
	other := &ActiveSession{User: User{ID: "u2", Role: RoleStudent, IsActive: true}}
	if r := call(stubAuth{other}, "Bearer x", SelfOrAdmin("userId")); r.Code != 403 {
		t.Fatalf("other student must be 403, got %d", r.Code)
	}
	admin := &ActiveSession{User: User{ID: "a", Role: RoleAdmin, IsActive: true}}
	if r := call(stubAuth{admin}, "Bearer x", SelfOrAdmin("userId")); r.Code != 200 {
		t.Fatalf("admin: %d", r.Code)
	}
	if r := call(stubAuth{student}, "Bearer x", RequireRole(RoleAdmin)); r.Code != 403 {
		t.Fatalf("role: %d", r.Code)
	}
}
