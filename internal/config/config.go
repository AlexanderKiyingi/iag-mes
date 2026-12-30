package config

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/alvor-technologies/iag-platform-go/corsenv"
	"github.com/alvor-technologies/iag-platform-go/runtimeenv"
	"github.com/joho/godotenv"
)

type Config struct {
	Environment string
	ServiceName string
	Port        string
	LogLevel    string

	DatabaseURL string
	AutoMigrate bool

	// ApprovalChainsFromDB moves the work-order approval and the supervisor's
	// check onto platform-go's chainstore: stored, versioned chains an admin can
	// edit, with a walk pinned to the version it started on. Off by default, and
	// then nothing changes. Migration 022 must be applied first.
	// APPROVAL_CHAINS_FROM_DB.
	ApprovalChainsFromDB bool

	AuthMode            string
	JWTIssuer           string
	JWKSURL             string
	Audience            string
	ServiceClientID     string
	ServiceClientSecret string
	AuthTokenURL        string
	CORSOrigins         []string
	GatewayAPIPrefix    string
	PublicAPIURL        string

	KafkaBrokers          []string
	KafkaClientID         string
	KafkaConsumerGroup    string
	KafkaProductionTopic  string
	KafkaOperationsTopic  string
	KafkaSupplyChainTopic string
	KafkaQualityTopic     string
	EventBusEnabled       bool

	UpstreamWarehouse string
	UpstreamQC        string
	UpstreamSCM       string
	// UpstreamERP is HR (iag-erp). MES pulls its technicians from HR's
	// /department-roster; empty disables the pull (events still apply).
	UpstreamERP string
	// UpstreamFinance is Finance's base URL (UPSTREAM_FINANCE). Set, the unit
	// catalogue follows Finance's units table; unset, the built-in list is used.
	UpstreamFinance      string
	UnitsRefreshInterval time.Duration
	// MachinesRequireFinanceAsset refuses a new machine that is not picked from
	// Finance's asset list (MACHINES_REQUIRE_FINANCE_ASSET).
	MachinesRequireFinanceAsset bool
	// MachinesFromStoresDepartments: a machine Stores hands to one of these is
	// listed as a machine to install. Empty means off.
	MachinesFromStoresDepartments []string
	// TechnicianDepartments are HR department codes whose people are MES
	// technicians (MES_TECHNICIAN_DEPARTMENTS, comma-separated; default MAINT).
	TechnicianDepartments []string

	IntegrationsEnabled bool
	// PMSyncInterval is how often the API server itself runs the
	// preventive-maintenance sync. Zero turns the in-process loop off.
	PMSyncInterval             time.Duration
	AutoWarehouseOnRunComplete bool
	AutoQCOnRunComplete        bool
	AutoValidateBatchWithSCM   bool
}

func Load() (*Config, error) {
	_ = godotenv.Load()

	env := strings.ToLower(strings.TrimSpace(getenv("ENVIRONMENT", "development")))
	authMode := strings.ToLower(strings.TrimSpace(getenv("AUTH_MODE", "jwt")))
	switch authMode {
	case "jwt":
	default:
		return nil, fmt.Errorf("AUTH_MODE must be jwt (got %q)", authMode)
	}

	c := &Config{
		Environment:           env,
		ServiceName:           getenv("SERVICE_NAME", "mes"),
		Port:                  getenv("PORT", "4003"),
		LogLevel:              getenv("LOG_LEVEL", "info"),
		DatabaseURL:           strings.TrimSpace(os.Getenv("DATABASE_URL")),
		ApprovalChainsFromDB:  strings.EqualFold(os.Getenv("APPROVAL_CHAINS_FROM_DB"), "true"),
		AutoMigrate:           getenv("AUTO_MIGRATE", "true") != "false",
		AuthMode:              authMode,
		JWTIssuer:             getenv("JWT_ISSUER", "http://localhost:3001"),
		JWKSURL:               getenv("JWKS_URL", "http://localhost:3001/.well-known/jwks.json"),
		Audience:              getenv("AUDIENCE", "iag.mes"),
		ServiceClientID:       getenv("SERVICE_CLIENT_ID", "iag-mes"),
		ServiceClientSecret:   os.Getenv("SERVICE_CLIENT_SECRET"),
		CORSOrigins:           splitCSV(corsenv.Allowlist("http://localhost:3000,http://localhost:8080")),
		GatewayAPIPrefix:      getenv("GATEWAY_API_PREFIX", "/api/v1/mes"),
		PublicAPIURL:          getenv("PUBLIC_API_URL", "http://localhost:8080"),
		KafkaBrokers:          splitCSV(getenv("KAFKA_BROKERS", "")),
		KafkaClientID:         getenv("KAFKA_CLIENT_ID", "iag-mes"),
		KafkaConsumerGroup:    getenv("KAFKA_CONSUMER_GROUP", "iag.mes"),
		KafkaProductionTopic:  getenv("KAFKA_PRODUCTION_TOPIC", "iag.production"),
		KafkaOperationsTopic:  getenv("KAFKA_OPERATIONS_TOPIC", "iag.operations"),
		KafkaSupplyChainTopic: getenv("KAFKA_SUPPLY_CHAIN_TOPIC", "iag.supply-chain"),
		KafkaQualityTopic:     getenv("KAFKA_QUALITY_TOPIC", "iag.quality"),
		EventBusEnabled:       strings.EqualFold(getenv("EVENT_BUS_ENABLED", "true"), "true"),

		UpstreamWarehouse:             strings.TrimSpace(os.Getenv("UPSTREAM_WAREHOUSE")),
		UpstreamQC:                    strings.TrimSpace(os.Getenv("UPSTREAM_QUALITY_CONTROL")),
		UpstreamSCM:                   strings.TrimSpace(os.Getenv("UPSTREAM_SUPPLY_CHAIN")),
		UpstreamERP:                   strings.TrimSpace(os.Getenv("UPSTREAM_ERP")),
		UpstreamFinance:               strings.TrimSpace(os.Getenv("UPSTREAM_FINANCE")),
		UnitsRefreshInterval:          unitsInterval(getenv("UNITS_REFRESH_INTERVAL", "15m")),
		MachinesRequireFinanceAsset:   strings.EqualFold(strings.TrimSpace(getenv("MACHINES_REQUIRE_FINANCE_ASSET", "false")), "true"),
		MachinesFromStoresDepartments: splitCodes(getenv("MACHINES_FROM_STORES_DEPARTMENTS", "")),
		TechnicianDepartments:         splitCodes(getenv("MES_TECHNICIAN_DEPARTMENTS", "MAINT")),

		IntegrationsEnabled:        strings.EqualFold(getenv("INTEGRATIONS_ENABLED", "true"), "true"),
		PMSyncInterval:             pmSyncInterval(getenv("MES_PM_SYNC_INTERVAL", "1h")),
		AutoWarehouseOnRunComplete: strings.EqualFold(getenv("AUTO_WAREHOUSE_ON_RUN_COMPLETE", "false"), "true"),
		AutoQCOnRunComplete:        strings.EqualFold(getenv("AUTO_QC_ON_RUN_COMPLETE", "true"), "true"),
		AutoValidateBatchWithSCM:   strings.EqualFold(getenv("AUTO_VALIDATE_BATCH_SCM", "false"), "true"),
	}

	if c.DatabaseURL == "" {
		return nil, fmt.Errorf("DATABASE_URL is required")
	}
	if c.AuthTokenURL == "" {
		c.AuthTokenURL = strings.TrimRight(c.JWTIssuer, "/") + "/oauth/token"
	}
	return c, c.Validate()
}

func (c Config) Validate() error {
	if c.DatabaseURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	if c.IsProduction() {
		if c.HasWildcardCORS() {
			return fmt.Errorf("set ALLOWED_ORIGINS in production (not *)")
		}
		if c.ServiceClientSecret == "" {
			return fmt.Errorf("SERVICE_CLIENT_SECRET is required in production")
		}
		if len(c.ServiceClientSecret) < 16 {
			return fmt.Errorf("SERVICE_CLIENT_SECRET must be at least 16 characters in production")
		}
		if c.AutoMigrate {
			return fmt.Errorf("AUTO_MIGRATE must be false in production (run migrations out of band)")
		}
	}
	return nil
}

func (c Config) IsProduction() bool {
	return c.Environment == "production" || c.Environment == "prod"
}

// StrictRBAC denies access when a verified token carries no permissions
// (fail-closed).
func (c Config) StrictRBAC() bool { return c.HardenedRuntime() }

// HardenedRuntime reports whether production safeguards apply.
//
// The decision lives in shared/platform-go/runtimeenv so there is one copy of
// it. It used to be inlined here, and in twelve other services, which is how
// two of them were missed when the fail-open bug was fixed.
func (c Config) HardenedRuntime() bool {
	return runtimeenv.Hardened(c.Environment)
}

func (c Config) HasWildcardCORS() bool {
	for _, o := range c.CORSOrigins {
		if strings.TrimSpace(o) == "*" {
			return true
		}
	}
	return false
}

func getenv(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// pmSyncInterval parses MES_PM_SYNC_INTERVAL. "0", "off" or "false" disable
// the loop; anything unparseable falls back to the hourly default rather than
// silently switching preventive maintenance off.
func pmSyncInterval(raw string) time.Duration {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "0", "off", "false", "disabled":
		return 0
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return time.Hour
	}
	if d < time.Minute {
		return time.Minute
	}
	return d
}

// splitCodes turns "MAINT, eng" into ["MAINT", "ENG"].
func splitCodes(v string) []string {
	var out []string
	for _, c := range strings.Split(v, ",") {
		if c = strings.ToUpper(strings.TrimSpace(c)); c != "" {
			out = append(out, c)
		}
	}
	return out
}

func unitsInterval(raw string) time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(raw)); err == nil && d > 0 {
		return d
	}
	return 15 * time.Minute
}
