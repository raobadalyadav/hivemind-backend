// Package config loads backend configuration from environment variables.
// A dozen settings don't justify a config library; plain os.Getenv with
// defaults keeps this readable and dependency-free.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Production reports whether APP_ENV says this is a production deployment.
// Anything else (unset, dev, staging…) is treated as non-production.
func (c Config) Production() bool { return c.AppEnv == "production" || c.AppEnv == "prod" }

const (
	devJWTSecret   = "dev-secret-change-in-production"
	devMinIOSecret = "hivemind123"
)

// loadErrors collects env values that were set but unparsable, so Validate can
// refuse to start instead of silently using the default.
var loadErrors []string

type Config struct {
	AppEnv string // APP_ENV: production | staging | dev (default dev)

	// TLSCertFile/TLSKeyFile: serve gRPC over TLS directly. Leave empty when a load balancer terminates TLS.
	TLSCertFile string
	TLSKeyFile  string
	// RateLimitPerMinute caps each caller's gRPC calls per minute (0 disables); AuthRateLimitPerMinute is the
	// stricter cap for sign-in / refresh / recovery, keyed by client IP.
	RateLimitPerMinute     int
	AuthRateLimitPerMinute int
	// Who issues receipts (shown on them) and the GST rate that applies to the platform fee. Have an accountant
	// confirm the rate and registration before launch.
	SellerName, SellerGSTIN, SellerAddress string
	PlatformFeeGSTPercent                  int
	// Deep-link verification (served under /.well-known/) and the legal pages the API can host.
	AndroidPackage, AndroidCertSHA256, AppleTeamID, LegalDir string
	// MinAppVersion: app builds older than this (x.y.z) are told to update; MaintenanceMessage, when set, shows
	// a blocking "back soon" screen. Both are served at GET /v1/app-config so they can change without a release.
	MinAppVersion, MaintenanceMessage string
	// DBMaxConns bounds the Postgres pool (DB_MAX_CONNS).
	DBMaxConns int
	// WorkerHealthPort serves the worker's /healthz (0 = off).
	WorkerHealthPort int
	// MetricsToken protects GET /metrics (Prometheus); unset = the endpoint isn't served at all.
	MetricsToken string
	// SMS for SOS contacts (Twilio); unset = e-mail only.
	TwilioAccountSID, TwilioAuthToken, SMSFrom string
	// TrustProxyHeaders: read the client IP from X-Forwarded-For (only behind a proxy that sets it).
	TrustProxyHeaders bool
	// PassSecretSet: PASS_SECRET was provided explicitly (not derived from JWT_SECRET).
	PassSecretSet bool

	GRPCPort       string
	DatabaseURL    string
	RedisAddr      string
	NATSURL        string
	MinIOEndpoint  string
	MinIOAccessKey string
	MinIOSecretKey string
	MinIOBucket    string
	MinIOUseSSL    bool
	JWTSecret      string
	JWTTTL         time.Duration
	// GoogleClientID/AppleBundleID: empty disables that sign-in provider
	// (SignInWithGoogle/SignInWithApple return Unimplemented) rather than
	// failing server startup — matches how the payments gateway is stubbed:
	// optional external config, not a hard dependency for local dev.
	GoogleClientID string
	AppleBundleID  string
	// ResendAPIKey/FirebaseCredentialsPath: same optional-external-config
	// pattern — empty disables that delivery channel (email/push skipped
	// and logged, not an error) instead of failing server startup.
	ResendAPIKey            string
	EmailFromAddress        string
	FirebaseCredentialsPath string
	// CashfreeClientID/Secret: same optional-external-config pattern —
	// empty disables real payment-session creation (order still recorded,
	// no Cashfree call). WebhookPort is a separate plain net/http listener
	// (Cashfree webhooks are HTTP POSTs, not gRPC).
	CashfreeClientID     string
	CashfreeClientSecret string
	CashfreeSandbox      bool
	// Cashfree Payouts (host bank transfers) uses its own credentials; unset = payouts stay manual (admin panel).
	CashfreePayoutClientID, CashfreePayoutSecret string
	WebhookPort                                  string
	PassSecret                                   string
	// StaffTOTPKey seals staff authenticator secrets; PayoutEncKey seals hosts' bank details and PAN (both at rest).
	StaffTOTPKey, PayoutEncKey       string
	StaffTOTPKeySet, PayoutEncKeySet bool
	MediaPublicBaseURL               string // where phones reach GET /media/... (this API's HTTP port)
	PublicWebBaseURL                 string // https origin used in shareable links (posts, plans); the app opens them via app links
	MediaMaxImageMB                  int
	MediaMaxVideoMB                  int
	EmergencyNumber                  string // shown in the Safety Center and SOS response
}

func Load() Config {
	loadErrors = nil
	return Config{
		AppEnv:                 strings.ToLower(getEnv("APP_ENV", "dev")),
		TLSCertFile:            getEnv("TLS_CERT_FILE", ""),
		TLSKeyFile:             getEnv("TLS_KEY_FILE", ""),
		RateLimitPerMinute:     getEnvIntAllowZero("RATE_LIMIT_PER_MINUTE", 600),
		AuthRateLimitPerMinute: getEnvIntAllowZero("AUTH_RATE_LIMIT_PER_MINUTE", 20),
		SellerName:             getEnv("SELLER_NAME", "HiveMind"),
		SellerGSTIN:            getEnv("SELLER_GSTIN", ""),
		SellerAddress:          getEnv("SELLER_ADDRESS", ""),
		PlatformFeeGSTPercent:  getEnvIntAllowZero("PLATFORM_FEE_GST_PERCENT", 18),
		AndroidPackage:         getEnv("ANDROID_PACKAGE", "app.hivemind.hivemind"),
		AndroidCertSHA256:      getEnv("ANDROID_CERT_SHA256", ""),
		AppleTeamID:            getEnv("APPLE_TEAM_ID", ""),
		LegalDir:               getEnv("LEGAL_DIR", ""),
		MinAppVersion:          getEnv("MIN_APP_VERSION", ""),
		MaintenanceMessage:     getEnv("MAINTENANCE_MESSAGE", ""),
		DBMaxConns:             getEnvInt("DB_MAX_CONNS", 20),
		WorkerHealthPort:       getEnvIntAllowZero("WORKER_HEALTH_PORT", 8081),
		MetricsToken:           getEnv("METRICS_TOKEN", ""),
		TwilioAccountSID:       getEnv("TWILIO_ACCOUNT_SID", ""),
		TwilioAuthToken:        getEnv("TWILIO_AUTH_TOKEN", ""),
		SMSFrom:                getEnv("SMS_FROM", ""),
		TrustProxyHeaders:      getEnvBool("TRUST_PROXY_HEADERS", false),
		PassSecretSet:          os.Getenv("PASS_SECRET") != "",
		StaffTOTPKeySet:        os.Getenv("STAFF_TOTP_KEY") != "",
		PayoutEncKeySet:        os.Getenv("PAYOUT_ENC_KEY") != "",
		GRPCPort:               getEnv("GRPC_PORT", "50051"),
		DatabaseURL:            getEnv("DATABASE_URL", "postgres://hivemind:hivemind@localhost:5432/hivemind?sslmode=disable"),
		RedisAddr:              getEnv("REDIS_ADDR", "localhost:6379"),
		NATSURL:                getEnv("NATS_URL", "nats://localhost:4222"),
		MinIOEndpoint:          getEnv("MINIO_ENDPOINT", "localhost:9000"),
		MinIOAccessKey:         getEnv("MINIO_ACCESS_KEY", "hivemind"),
		MinIOSecretKey:         getEnv("MINIO_SECRET_KEY", "hivemind123"),
		MinIOBucket:            getEnv("MINIO_BUCKET", "hivemind-media"),
		MinIOUseSSL:            getEnvBool("MINIO_USE_SSL", false),
		JWTSecret:              getEnv("JWT_SECRET", devJWTSecret),
		JWTTTL:                 getEnvDuration("JWT_TTL", time.Hour),
		GoogleClientID:         getEnv("GOOGLE_CLIENT_ID", ""),
		AppleBundleID:          getEnv("APPLE_BUNDLE_ID", ""),

		ResendAPIKey:            getEnv("RESEND_API_KEY", ""),
		EmailFromAddress:        getEnv("EMAIL_FROM_ADDRESS", "noreply@hivemind.app"),
		FirebaseCredentialsPath: getEnv("FIREBASE_CREDENTIALS_PATH", ""),

		CashfreeClientID:       getEnv("CASHFREE_CLIENT_ID", ""),
		CashfreeClientSecret:   getEnv("CASHFREE_CLIENT_SECRET", ""),
		CashfreeSandbox:        getEnvBool("CASHFREE_SANDBOX", true),
		CashfreePayoutClientID: getEnv("CASHFREE_PAYOUT_CLIENT_ID", ""),
		CashfreePayoutSecret:   getEnv("CASHFREE_PAYOUT_SECRET", ""),
		WebhookPort:            getEnv("WEBHOOK_PORT", "8080"),
		// Domain-separated from JWT_SECRET so a leaked pass can never be
		// confused with (or used to forge) a session token.
		MediaPublicBaseURL: getEnv("MEDIA_PUBLIC_BASE_URL", "http://localhost:"+getEnv("WEBHOOK_PORT", "8080")),
		PublicWebBaseURL:   strings.TrimRight(getEnv("PUBLIC_WEB_BASE_URL", "https://hivemind.app"), "/"),
		MediaMaxImageMB:    getEnvInt("MEDIA_MAX_IMAGE_MB", 10),
		MediaMaxVideoMB:    getEnvInt("MEDIA_MAX_VIDEO_MB", 60),
		EmergencyNumber:    getEnv("EMERGENCY_NUMBER", "112"),
		PassSecret:         getEnv("PASS_SECRET", getEnv("JWT_SECRET", devJWTSecret)+":pass"),
		StaffTOTPKey:       getEnv("STAFF_TOTP_KEY", getEnv("JWT_SECRET", devJWTSecret)+":totp"),
		PayoutEncKey:       getEnv("PAYOUT_ENC_KEY", getEnv("JWT_SECRET", devJWTSecret)+":payout"),
	}
}

// getEnv trims surrounding whitespace: a stray trailing space (or a make-style "VALUE   # comment" line) in
// .env must not turn "600" into an unparsable "600   ".
func getEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func getEnvBool(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		loadErrors = append(loadErrors, fmt.Sprintf("%s=%q is not a boolean", key, v))
		return fallback
	}
	return b
}

func getEnvDuration(key string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		loadErrors = append(loadErrors, fmt.Sprintf("%s=%q is not a duration", key, v))
		return fallback
	}
	return d
}

func getEnvInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
		loadErrors = append(loadErrors, fmt.Sprintf("%s=%q is not a positive integer", key, v))
	}
	return fallback
}

// getEnvIntAllowZero is getEnvInt where 0 is meaningful (0 = disabled).
func getEnvIntAllowZero(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
		loadErrors = append(loadErrors, fmt.Sprintf("%s=%q is not a non-negative integer", key, v))
	}
	return fallback
}

// Validate refuses configurations that must never run: unparsable values anywhere, and — in
// production — any secret or endpoint still at its development default. Call it right after Load.
func (c Config) Validate() error {
	var problems []string
	problems = append(problems, loadErrors...)
	if c.Production() {
		if c.JWTSecret == devJWTSecret || len(c.JWTSecret) < 32 {
			problems = append(problems, "JWT_SECRET must be set to a random value of at least 32 characters")
		}
		if !c.PassSecretSet || c.PassSecret == c.JWTSecret+":pass" || len(c.PassSecret) < 32 {
			problems = append(problems, "PASS_SECRET must be set explicitly (32+ characters, different from JWT_SECRET)")
		}
		if !c.StaffTOTPKeySet || len(c.StaffTOTPKey) < 32 {
			problems = append(problems, "STAFF_TOTP_KEY must be set explicitly (32+ characters)")
		}
		if !c.PayoutEncKeySet || len(c.PayoutEncKey) < 32 || c.PayoutEncKey == c.StaffTOTPKey {
			problems = append(problems, "PAYOUT_ENC_KEY must be set explicitly (32+ characters, different from STAFF_TOTP_KEY)")
		}
		if strings.Contains(c.DatabaseURL, "hivemind:hivemind@") || strings.Contains(c.DatabaseURL, "sslmode=disable") {
			problems = append(problems, "DATABASE_URL still uses the development credentials or sslmode=disable")
		}
		if c.MinIOSecretKey == devMinIOSecret {
			problems = append(problems, "MINIO_SECRET_KEY is still the development default")
		}
		if !strings.HasPrefix(c.PublicWebBaseURL, "https://") {
			problems = append(problems, "PUBLIC_WEB_BASE_URL must be https")
		}
		if !strings.HasPrefix(c.MediaPublicBaseURL, "https://") {
			problems = append(problems, "MEDIA_PUBLIC_BASE_URL must be https")
		}
		if c.SellerGSTIN == "" {
			problems = append(problems, "SELLER_GSTIN must be set: receipts are issued in your name")
		}
		if c.CashfreeSandbox {
			problems = append(problems, "CASHFREE_SANDBOX must be false in production")
		}
		if (c.TLSCertFile == "") != (c.TLSKeyFile == "") {
			problems = append(problems, "TLS_CERT_FILE and TLS_KEY_FILE must be set together")
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return errors.New("invalid configuration:\n  - " + strings.Join(problems, "\n  - "))
}
