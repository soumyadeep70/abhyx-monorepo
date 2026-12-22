// Package config loads and validates process configuration from the
// environment. It is the only place that reads os.Getenv.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the fully-validated, immutable runtime configuration.
type Config struct {
	Env         string // development | test | production
	Port        int
	APIBasePath string
	CORSOrigins []string

	DatabaseURL string
	DatabaseSSL bool
	DBPoolMax   int

	AuthSecret       string
	AuthURL          string
	SessionExpiresIn time.Duration
	SessionUpdateAge time.Duration
	BcryptCost       int
	TrustedProxyHops int

	AIBaseURL string
	AITimeout time.Duration
	AIAPIKey  string

	Judge0BaseURL      string
	Judge0APIKey       string
	Judge0APIHost      string
	Judge0PollInterval time.Duration
	Judge0PollAttempts int

	ReadinessCacheTTL time.Duration
	WeakTopicCacheTTL time.Duration
	RoadmapCacheTTL   time.Duration
	NightlyJobCron    string
	EnableCron        bool

	MaxResumeUploadBytes int64
	UploadDir            string

	LogLevel string
}

// IsProduction reports whether the service runs in production mode.
func (c Config) IsProduction() bool { return c.Env == "production" }

// Load reads configuration from the environment and returns every problem it
// finds at once (fail fast with a complete list rather than one error at a time).
func Load() (Config, error) { return load(os.Getenv) }

// AppEnv returns the runtime environment name (APP_ENV, falling back to the
// legacy NODE_ENV the previous implementation used), defaulting to "development".
func AppEnv() string { return appEnv(os.Getenv) }

func appEnv(get func(string) string) string {
	for _, k := range []string{"APP_ENV", "NODE_ENV"} {
		if v := unquote(get(k)); v != "" {
			return v
		}
	}
	return "development"
}

// unquote strips one pair of matching surrounding quotes. `docker --env-file`
// (unlike a shell or dotenv parser) keeps them as part of the value, which
// would otherwise break values such as NIGHTLY_JOB_CRON="0 2 * * *".
func unquote(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

func load(get func(string) string) (Config, error) {
	var errs []string
	get = func(inner func(string) string) func(string) string {
		return func(k string) string { return unquote(inner(k)) }
	}(get)
	str := func(key, def string) string {
		if v := get(key); v != "" {
			return v
		}
		return def
	}
	num := func(key string, def float64) float64 {
		v := get(key)
		if v == "" {
			return def
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s must be a number", key))
			return def
		}
		return f
	}
	boolean := func(key string) bool {
		v := get(key)
		return v == "true" || v == "1"
	}

	c := Config{
		Env:         appEnv(get),
		Port:        int(num("PORT", 8080)),
		APIBasePath: str("API_BASE_PATH", "/api/v1"),

		DatabaseURL: get("DATABASE_URL"),
		DatabaseSSL: boolean("DATABASE_SSL"),
		DBPoolMax:   int(num("DB_POOL_MAX", 10)),

		AuthSecret:       authSecret(get),
		SessionExpiresIn: time.Duration(num("SESSION_EXPIRES_IN_DAYS", 30) * float64(24*time.Hour)),
		SessionUpdateAge: time.Duration(num("SESSION_UPDATE_AGE_HOURS", 24) * float64(time.Hour)),
		BcryptCost:       int(num("BCRYPT_SALT_ROUNDS", 11)),
		TrustedProxyHops: int(num("TRUSTED_PROXY_HOPS", 1)),

		AIBaseURL: str("AI_SERVICE_BASE_URL", "http://localhost:9000"),
		AITimeout: time.Duration(num("AI_SERVICE_TIMEOUT_MS", 20000)) * time.Millisecond,
		AIAPIKey:  get("AI_SERVICE_API_KEY"),

		Judge0BaseURL:      str("JUDGE0_BASE_URL", "https://judge0-ce.p.rapidapi.com"),
		Judge0APIKey:       get("JUDGE0_API_KEY"),
		Judge0APIHost:      get("JUDGE0_API_HOST"),
		Judge0PollInterval: time.Duration(num("JUDGE0_POLL_INTERVAL_MS", 1000)) * time.Millisecond,
		Judge0PollAttempts: int(num("JUDGE0_POLL_MAX_ATTEMPTS", 15)),

		ReadinessCacheTTL: time.Duration(num("READINESS_CACHE_TTL_MINUTES", 60) * float64(time.Minute)),
		WeakTopicCacheTTL: time.Duration(num("WEAK_TOPIC_CACHE_TTL_HOURS", 24) * float64(time.Hour)),
		RoadmapCacheTTL:   time.Duration(num("ROADMAP_CACHE_TTL_HOURS", 24) * float64(time.Hour)),
		NightlyJobCron:    str("NIGHTLY_JOB_CRON", "0 2 * * *"),
		EnableCron:        boolean("ENABLE_CRON"),

		MaxResumeUploadBytes: int64(num("MAX_RESUME_UPLOAD_MB", 5) * 1024 * 1024),
		UploadDir:            str("UPLOAD_DIR", "uploads"),
		LogLevel:             get("LOG_LEVEL"),
	}

	switch c.Env {
	case "development", "test", "production":
	default:
		errs = append(errs, "APP_ENV must be one of development, test, production")
	}
	if c.DatabaseURL == "" {
		errs = append(errs, "DATABASE_URL is required")
	}
	if len(c.AuthSecret) < 32 {
		errs = append(errs, "AUTH_SECRET must be at least 32 chars")
	}
	if c.BcryptCost < 4 || c.BcryptCost > 31 {
		errs = append(errs, "BCRYPT_SALT_ROUNDS must be between 4 and 31")
	}

	for _, o := range strings.Split(str("CORS_ORIGINS", "*"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			c.CORSOrigins = append(c.CORSOrigins, o)
		}
	}

	if len(errs) > 0 {
		return Config{}, errors.New("invalid environment configuration: " + strings.Join(errs, "; "))
	}
	return c, nil
}

// AllowAnyOrigin reports whether CORS is configured as a wildcard.
func (c Config) AllowAnyOrigin() bool {
	for _, o := range c.CORSOrigins {
		if o == "*" {
			return true
		}
	}
	return false
}

// authSecret prefers AUTH_SECRET; BETTER_AUTH_SECRET is the deprecated name used
// before the project was renamed. The secret itself is unchanged, so signed
// tokens issued earlier stay valid.
func authSecret(get func(string) string) string {
	if v := get("AUTH_SECRET"); v != "" {
		return v
	}
	return get("BETTER_AUTH_SECRET")
}
