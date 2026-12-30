package handlers

import (
	"os"
	"strings"

	"github.com/alvor-technologies/iag-platform-go/settings"

	"iag-mes/backend/internal/config"
	"iag-mes/backend/internal/events"
	"iag-mes/backend/internal/store"
)

// hiddenSettings are variables this service reads that IAG Admin does not
// list: secrets it must never show and platform plumbing (ports, audiences,
// topics, migrations, the job runner's default plant) nobody should change
// from a settings page. settings_test.go fails when the service reads a
// variable that is in neither list.
var hiddenSettings = []string{
	"ENVIRONMENT", "SERVICE_NAME", "PORT", "LOG_LEVEL", "DATABASE_URL", "AUTO_MIGRATE",
	"AUTH_MODE", "JWT_ISSUER", "JWKS_URL", "AUDIENCE", "SERVICE_CLIENT_ID", "SERVICE_CLIENT_SECRET",
	"GATEWAY_API_PREFIX", "KAFKA_CLIENT_ID", "KAFKA_CONSUMER_GROUP", "KAFKA_PRODUCTION_TOPIC",
	"KAFKA_OPERATIONS_TOPIC", "KAFKA_SUPPLY_CHAIN_TOPIC", "KAFKA_QUALITY_TOPIC",
	"MES_SERVICE_CALLERS", "MES_JOBS_PLANT",
}

// SettingsRegistry describes Maintenance's settings for IAG Admin
// (GET /api/v1/admin/settings).
func SettingsRegistry(c *config.Config) *settings.Registry {
	return settings.New("iag-mes",
		// Approvals
		settings.Setting{
			Key: "APPROVAL_CHAINS_FROM_DB", Group: "Approvals", Kind: settings.Bool, Default: "false",
			Label:       "Use the approval chains set in IAG Admin",
			Description: "Approvals follow the chains admins edit in IAG Admin (who approves, in what order, above which amounts), each record keeping the chain version it started on. Off: the built-in rules apply. Turn on one service at a time after a rehearsal.",
			Critical:    true,
			Current:     func() any { return c.ApprovalChainsFromDB },
		},

		// Preventive maintenance
		settings.Setting{
			Key: "MES_PM_SYNC_INTERVAL", Group: "Preventive maintenance", Kind: settings.Duration, Default: "1h",
			Label:       "Create due preventive-maintenance work every",
			Description: "How often the service checks plans and creates work that has fallen due. 0 or off turns the check off; at least one minute otherwise.",
			Current:     func() any { return c.PMSyncInterval.String() },
		},
		settings.Setting{
			Key: "MES_TECHNICIAN_DEPARTMENTS", Group: "People", Kind: settings.List, Default: "MAINT",
			Label:       "HR departments whose people are technicians",
			Description: "Department codes. Technicians are read from HR's roster for these departments.",
			ConnectsTo:  "hr",
			Current:     func() any { return c.TechnicianDepartments },
		},

		// Machines
		settings.Setting{
			Key: "MACHINES_REQUIRE_FINANCE_ASSET", Group: "Machines", Kind: settings.Bool, Default: "false",
			Label:       "New machines must come from Finance's asset list",
			Description: "On: a machine is registered only by picking its fixed asset, one asset per machine. Off: a machine can still be typed in. Existing machines are not affected.",
			ConnectsTo:  "finance",
			Current:     func() any { return c.MachinesRequireFinanceAsset },
		},
		settings.Setting{
			Key: "MACHINES_FROM_STORES_DEPARTMENTS", Group: "Machines", Kind: settings.List, Default: "",
			Label:       "Departments that install machines",
			Description: "Department names as Stores writes them. A machine Stores hands to one of these is listed as a machine to install. Empty: the list is not used. A list saved in the Maintenance app's settings replaces it.",
			ConnectsTo:  "warehouse",
			Current:     func() any { return c.MachinesFromStoresDepartments },
		},

		// Units of measure
		settings.Setting{
			Key: "UNITS_REFRESH_INTERVAL", Group: "Units of measure", Kind: settings.Duration, Default: "15m",
			Label:       "Re-read Finance's units every",
			Description: "Only used when Finance is connected.",
			ConnectsTo:  "finance",
			Current:     func() any { return c.UnitsRefreshInterval.String() },
		},

		// Integrations
		settings.Setting{
			Key: "INTEGRATIONS_ENABLED", Group: "Integrations", Kind: settings.Bool, Default: "true",
			Label:       "Talk to other tools",
			Description: "Master switch for calls to Warehouse, Quality control, HR and Supply chain. Off: Maintenance works alone.",
			Current:     func() any { return c.IntegrationsEnabled },
		},
		settings.Setting{
			Key: "AUTO_WAREHOUSE_ON_RUN_COMPLETE", Group: "Integrations", Kind: settings.Bool, Default: "false",
			Label:       "Send materials and finished goods to Warehouse when a run completes",
			Description: "Takes raw materials out of stock and puts finished goods in when a run is marked complete.",
			Critical:    true,
			ConnectsTo:  "warehouse",
			Needs: []settings.Need{
				{Tool: "warehouse", Key: "INVENTORY_COSTING_ENABLED", Value: "true", Why: "stock movements need costing for Finance to value them"},
			},
			Current: func() any { return c.AutoWarehouseOnRunComplete },
		},
		settings.Setting{
			Key: "AUTO_QC_ON_RUN_COMPLETE", Group: "Integrations", Kind: settings.Bool, Default: "true",
			Label:      "Ask Quality control for a sample when a run completes",
			ConnectsTo: "quality",
			Current:    func() any { return c.AutoQCOnRunComplete },
		},
		settings.Setting{
			Key: "AUTO_VALIDATE_BATCH_SCM", Group: "Integrations", Kind: settings.Bool, Default: "false",
			Label:       "Check batches with Supply chain",
			Description: "Validate a run's input batch against the supply-chain (traceability) record.",
			ConnectsTo:  "traceability",
			Current:     func() any { return c.AutoValidateBatchWithSCM },
		},
		settings.Setting{
			Key: "EVENT_BUS_ENABLED", Group: "Integrations", Kind: settings.Bool, Default: "true",
			Label:       "Publish events",
			Description: "Announce maintenance and machine events on the event bus for other tools to follow.",
			Current:     func() any { return c.EventBusEnabled },
		},

		// Alerts
		settings.Setting{
			Key: "NOTIFY_MAINTENANCE", Group: "Alerts", Kind: settings.Choice, Default: "on",
			Choices:     []string{"on", "off"},
			Label:       "Send maintenance notices",
			Description: "Off: work-order assignments and condition alerts are not sent. Any value other than off keeps them on.",
			Current: func() any {
				if store.NoticesOn() {
					return "on"
				}
				return "off"
			},
		},
		settings.Setting{
			Key: "NOTIFY_CHANNEL", Group: "Alerts", Kind: settings.Text, Default: "email",
			Label:   "Send alerts by",
			Current: func() any { return events.NotifyChannel() },
		},
		settings.Setting{
			Key: "NOTIFY_DEFAULT_RECIPIENT", Group: "Alerts", Kind: settings.Text,
			Label:       "Send alerts to",
			Description: "Fallback recipient (the operations desk) when an alert names nobody. Unset: no fallback.",
			Current:     func() any { return events.DefaultNotifyRecipient() },
		},

		// Connections: addresses of the tools Maintenance calls.
		settings.Setting{Key: "UPSTREAM_WAREHOUSE", Group: "Connections", Kind: settings.Address, ConnectsTo: "warehouse",
			Label: "Warehouse address", Current: func() any { return c.UpstreamWarehouse }},
		settings.Setting{Key: "UPSTREAM_QUALITY_CONTROL", Group: "Connections", Kind: settings.Address, ConnectsTo: "quality",
			Label: "Quality control address", Current: func() any { return c.UpstreamQC }},
		settings.Setting{Key: "UPSTREAM_SUPPLY_CHAIN", Group: "Connections", Kind: settings.Address, ConnectsTo: "traceability",
			Label: "Supply chain address", Current: func() any { return c.UpstreamSCM }},
		settings.Setting{Key: "UPSTREAM_ERP", Group: "Connections", Kind: settings.Address, ConnectsTo: "hr",
			Label: "HR address", Description: "Technicians are read from HR's department roster. Unset: no roster pull.",
			Current: func() any { return c.UpstreamERP }},
		settings.Setting{Key: "UPSTREAM_FINANCE", Group: "Connections", Kind: settings.Address, ConnectsTo: "finance",
			Label: "Finance address", Description: "Units and the asset list machines are picked from. Unset: the built-in units are used and no asset can be picked.",
			Current: func() any { return c.UpstreamFinance }},
		settings.Setting{Key: "MACHINE_TELEMETRY_INGEST_URL", Group: "Connections", Kind: settings.Address,
			Label: "Machine data ingest address", Description: "Where machine relays are told to send readings. Unset: no address is given out.",
			Current: func() any {
				return strings.TrimRight(strings.TrimSpace(os.Getenv("MACHINE_TELEMETRY_INGEST_URL")), "/")
			}},
		settings.Setting{Key: "KAFKA_BROKERS", Group: "Connections", Kind: settings.Address,
			Label: "Event bus", Current: func() any { return c.KafkaBrokers }},
		settings.Setting{Key: "PUBLIC_API_URL", Group: "Connections", Kind: settings.Address,
			Label: "This service's public address", Current: func() any { return c.PublicAPIURL }},
		settings.Setting{Key: "CORS_ALLOWED_ORIGINS", Group: "Connections", Kind: settings.List,
			Label: "Web apps allowed to call Maintenance", Description: "ALLOWED_ORIGINS and other older names are read too.",
			Current: func() any { return c.CORSOrigins }},
	)
}
