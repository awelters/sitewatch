// Package config loads environment-driven settings. Fake provider mode is the default.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/joho/godotenv"
)

// Allowed values of SITEWATCH_PLANET_MODE.
const (
	PlanetModeFake = "fake"
	PlanetModeLive = "live"
)

// DotenvVar names the environment variable that explicitly enables loading a local .env file.
// Compose and deployments supply real environment variables and never set it.
const DotenvVar = "SITEWATCH_DOTENV"

// Config holds process settings read from the environment. Durations are seconds.
type Config struct {
	// Live mode must be requested explicitly; no command silently falls back to it.
	PlanetMode  string `env:"SITEWATCH_PLANET_MODE" envDefault:"fake"`
	DatabaseURL Secret `env:"SITEWATCH_DATABASE_URL" envDefault:"postgresql://sitewatch:sitewatch-dev-only@127.0.0.1:5432/sitewatch"`
	ArtifactDir string `env:"SITEWATCH_ARTIFACT_DIR" envDefault:"./runtime-data/artifacts"`
	APIAddr     string `env:"SITEWATCH_API_ADDR" envDefault:"127.0.0.1:8000"`
	LogLevel    string `env:"SITEWATCH_LOG_LEVEL" envDefault:"info"`

	DBPoolMaxSize           int     `env:"SITEWATCH_DB_POOL_MAX_SIZE" envDefault:"10"`
	DBConnectTimeoutSeconds float64 `env:"SITEWATCH_DB_CONNECT_TIMEOUT_SECONDS" envDefault:"5"`
	// DBCommandTimeoutSeconds becomes the server-side statement_timeout of every pooled connection.
	DBCommandTimeoutSeconds float64 `env:"SITEWATCH_DB_COMMAND_TIMEOUT_SECONDS" envDefault:"20"`
	// RequestTimeoutSeconds bounds one API request, including its database work.
	RequestTimeoutSeconds   float64 `env:"SITEWATCH_REQUEST_TIMEOUT_SECONDS" envDefault:"20"`
	ReadinessTimeoutSeconds float64 `env:"SITEWATCH_READINESS_TIMEOUT_SECONDS" envDefault:"2"`

	WorkerPollIntervalSeconds  float64 `env:"SITEWATCH_WORKER_POLL_INTERVAL_SECONDS" envDefault:"1"`
	WorkerLeaseSeconds         float64 `env:"SITEWATCH_WORKER_LEASE_SECONDS" envDefault:"60"`
	WorkerHeartbeatSeconds     float64 `env:"SITEWATCH_WORKER_HEARTBEAT_SECONDS" envDefault:"20"`
	WorkerSweepIntervalSeconds float64 `env:"SITEWATCH_WORKER_SWEEP_INTERVAL_SECONDS" envDefault:"10"`
	WorkerShutdownGraceSeconds float64 `env:"SITEWATCH_WORKER_SHUTDOWN_GRACE_SECONDS" envDefault:"25"`
	// WorkerRetryBackoffSeconds of 0 selects the mode default (1 s fake, exponential live).
	WorkerRetryBackoffSeconds  float64 `env:"SITEWATCH_WORKER_RETRY_BACKOFF_SECONDS"`
	JobMaxAttempts             int     `env:"SITEWATCH_JOB_MAX_ATTEMPTS" envDefault:"3"`
	OrphanSweepIntervalSeconds float64 `env:"SITEWATCH_ORPHAN_SWEEP_INTERVAL_SECONDS" envDefault:"3600"`
	OrphanSweepGraceSeconds    float64 `env:"SITEWATCH_ORPHAN_SWEEP_GRACE_SECONDS" envDefault:"3600"`

	// FixturesDir selects the fake provider fixtures; empty resolves the repository checkout, then
	// the container path.
	FixturesDir string `env:"SITEWATCH_FIXTURES_DIR"`

	// Live mode only: a JSON file {"client_id","client_secret"} outside the repository, read once at
	// start-up and never logged.
	PlanetCredentialsFile string `env:"SITEWATCH_PLANET_CREDENTIALS_FILE"`
	LiveRenderPixels      int    `env:"SITEWATCH_LIVE_RENDER_PIXELS" envDefault:"256"`
	LiveMaxSearchPages    int    `env:"SITEWATCH_LIVE_MAX_SEARCH_PAGES" envDefault:"10"`
}

// Secret hides its value from logs and formatted output.
type Secret string

func (Secret) String() string { return "[redacted]" }

// LogValue redacts the value in structured logs.
func (Secret) LogValue() slog.Value { return slog.StringValue("[redacted]") }

// Reveal returns the underlying value for use by the database driver only.
func (s Secret) Reveal() string { return string(s) }

// UnmarshalText lets the env parser populate a Secret.
func (s *Secret) UnmarshalText(b []byte) error {
	*s = Secret(b)
	return nil
}

// Seconds converts a seconds setting to a duration.
func Seconds(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }

// LoadDotenv loads the file named by SITEWATCH_DOTENV, if set. It never overrides variables that are
// already present. Development only.
func LoadDotenv() error {
	path := os.Getenv(DotenvVar)
	if path == "" {
		return nil
	}
	if err := godotenv.Load(path); err != nil {
		return fmt.Errorf("load %s: %w", DotenvVar, err)
	}
	return nil
}

// Load reads the process environment and validates it.
func Load() (Config, error) {
	var c Config
	if err := env.Parse(&c); err != nil {
		return Config{}, fmt.Errorf("parse environment: %w", err)
	}
	if err := c.validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

func (c Config) validate() error {
	if c.PlanetMode != PlanetModeFake && c.PlanetMode != PlanetModeLive {
		return fmt.Errorf("SITEWATCH_PLANET_MODE must be %q or %q", PlanetModeFake, PlanetModeLive)
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return errors.New("SITEWATCH_LOG_LEVEL must be debug, info, warn or error")
	}
	positive := map[string]float64{
		"SITEWATCH_DB_CONNECT_TIMEOUT_SECONDS":    c.DBConnectTimeoutSeconds,
		"SITEWATCH_DB_COMMAND_TIMEOUT_SECONDS":    c.DBCommandTimeoutSeconds,
		"SITEWATCH_REQUEST_TIMEOUT_SECONDS":       c.RequestTimeoutSeconds,
		"SITEWATCH_READINESS_TIMEOUT_SECONDS":     c.ReadinessTimeoutSeconds,
		"SITEWATCH_WORKER_POLL_INTERVAL_SECONDS":  c.WorkerPollIntervalSeconds,
		"SITEWATCH_WORKER_LEASE_SECONDS":          c.WorkerLeaseSeconds,
		"SITEWATCH_WORKER_HEARTBEAT_SECONDS":      c.WorkerHeartbeatSeconds,
		"SITEWATCH_WORKER_SWEEP_INTERVAL_SECONDS": c.WorkerSweepIntervalSeconds,
		"SITEWATCH_ORPHAN_SWEEP_INTERVAL_SECONDS": c.OrphanSweepIntervalSeconds,
		"SITEWATCH_ORPHAN_SWEEP_GRACE_SECONDS":    c.OrphanSweepGraceSeconds,
	}
	for name, v := range positive {
		if v <= 0 {
			return fmt.Errorf("%s must be greater than 0", name)
		}
	}
	if c.WorkerShutdownGraceSeconds < 0 || c.WorkerRetryBackoffSeconds < 0 {
		return errors.New("worker grace and back-off must not be negative")
	}
	if c.WorkerHeartbeatSeconds >= c.WorkerLeaseSeconds {
		return errors.New("SITEWATCH_WORKER_HEARTBEAT_SECONDS must be shorter than SITEWATCH_WORKER_LEASE_SECONDS")
	}
	if c.DBPoolMaxSize < 1 || c.DBPoolMaxSize > 100 {
		return errors.New("SITEWATCH_DB_POOL_MAX_SIZE must be 1 to 100")
	}
	if c.JobMaxAttempts < 1 || c.JobMaxAttempts > 20 {
		return errors.New("SITEWATCH_JOB_MAX_ATTEMPTS must be 1 to 20")
	}
	if c.LiveRenderPixels < 16 || c.LiveRenderPixels > 1024 {
		return errors.New("SITEWATCH_LIVE_RENDER_PIXELS must be 16 to 1024")
	}
	if c.LiveMaxSearchPages < 1 || c.LiveMaxSearchPages > 50 {
		return errors.New("SITEWATCH_LIVE_MAX_SEARCH_PAGES must be 1 to 50")
	}
	return nil
}
