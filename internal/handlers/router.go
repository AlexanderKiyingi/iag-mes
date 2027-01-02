package handlers

import (
	"net/http"
	"strings"

	"github.com/alvor-technologies/iag-platform-go/middleware"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"

	"iag-mes/backend/internal/auditlog"
	appmw "iag-mes/backend/internal/middleware"
)

type RouterDeps struct {
	API          *API
	Audit        *auditlog.Store
	PlatformAuth *appmw.PlatformAuth
	CORSOrigins  []string
	StrictRBAC   bool
}

func NewRouter(deps RouterDeps) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(otelgin.Middleware(deps.API.Cfg.ServiceName))
	r.Use(gin.Recovery())
	r.Use(middleware.RequestID())
	r.Use(securityHeaders())
	r.Use(corsMiddleware(deps.CORSOrigins))

	api := deps.API
	if deps.PlatformAuth != nil {
		r.Use(deps.PlatformAuth.AttachPrincipal())
	}
	r.Use(appmw.RequestAudit(deps.Audit))

	r.GET("/health", api.Health)
	r.GET("/healthz", api.Health)
	r.GET("/ready", api.Ready)

	v1 := r.Group("/api/v1")
	if deps.PlatformAuth != nil {
		v1.Use(deps.PlatformAuth.RequireAuth())
	}
	if deps.StrictRBAC {
		v1.Use(appmw.StrictRBAC())
	}
	{
		v1.GET("/platform/status", appmw.RequireStaff(), api.PlatformStatus)
		v1.GET("/bootstrap", appmw.RequirePermission("mes.view_overview"), api.Bootstrap)

		// The Maintenance app's activity log (024). Any signed-in person writes
		// their own rows and reads them; mes.admin.read sees everyone's.
		v1.GET("/activity", api.ListAppActivity)
		v1.POST("/activity", api.RecordAppActivity)

		// Service callers (iag-production plant validation / drift) use
		// RequireServiceOrPermission — S2S tokens do not carry mes.view_plant.
		v1.GET("/plants", appmw.RequireServiceOrPermission("mes.view_plant"), api.ListPlants)
		v1.POST("/plants", appmw.RequirePermission("mes.change_plant"), api.CreatePlant)
		v1.GET("/plants/:code", appmw.RequireServiceOrPermission("mes.view_plant"), api.GetPlant)
		// 014 — a factory had no edit path at all, so the three that already
		// existed could never be given an address or a pin on a map.
		v1.PATCH("/plants/:code", appmw.RequirePermission("mes.change_plant"), api.PatchPlant)
		v1.GET("/sections", appmw.RequirePermission("mes.view_plant"), api.ListSections)
		v1.POST("/plants/:code/sections", appmw.RequirePermission("mes.change_plant"), api.CreateSection)
		v1.PATCH("/plants/:code/sections/:section", appmw.RequirePermission("mes.change_plant"), api.PatchSection)
		v1.GET("/plants/:code/shifts", appmw.RequirePermission("mes.view_shift"), api.ListShiftDefinitions)

		// Lines (029). Maintenance sets them up (user, 2026-12-31), so changing
		// one takes the machine permission: change_plant is also held by people
		// who add shop floors from the Production app.
		v1.GET("/lines", appmw.RequireServiceOrPermission("mes.view_plant"), api.ListLines)
		v1.GET("/lines/:code", appmw.RequireServiceOrPermission("mes.view_plant"), api.GetLine)
		v1.POST("/lines", appmw.RequirePermission("mes.change_asset"), api.SaveLine)
		v1.PUT("/lines/:code", appmw.RequirePermission("mes.change_asset"), api.SaveLine)
		v1.DELETE("/lines/:code", appmw.RequirePermission("mes.change_asset"), api.DeleteLine)

		// Machine types (030), the list a machine's type is picked from.
		v1.GET("/machine-types", appmw.RequireServiceOrPermission("mes.view_plant"), api.ListMachineTypes)
		v1.POST("/machine-types", appmw.RequirePermission("mes.change_asset"), api.SaveMachineType)
		v1.PATCH("/machine-types/:name", appmw.RequirePermission("mes.change_asset"), api.SaveMachineType)

		v1.GET("/assets", appmw.RequirePermission("mes.view_asset"), api.ListAssets)
		v1.POST("/assets", appmw.RequirePermission("mes.change_asset"), api.CreateAsset)
		v1.GET("/assets/finance-options", appmw.RequirePermission("mes.change_asset"), api.FinanceAssetOptions)
		// Machines Stores has handed over, waiting for a shop floor.
		v1.GET("/assets/from-stores", appmw.RequirePermission("mes.view_asset"), api.StoreMachines)
		v1.POST("/assets/from-stores/:tag/dismiss", appmw.RequirePermission("mes.change_asset"), api.DismissStoreMachine)
		v1.GET("/settings/install-departments", appmw.RequirePermission("mes.view_asset"), api.GetInstallDepartments)
		v1.PUT("/settings/install-departments", appmw.RequirePermission("mes.change_asset"), api.SetInstallDepartments)
		v1.GET("/assets/:tag", appmw.RequirePermission("mes.view_asset"), api.GetAsset)
		v1.PATCH("/assets/:tag", appmw.RequirePermission("mes.change_asset"), api.PatchAsset)
		// Linking a machine that is already registered to its fixed asset:
		// Maintenance suggests, and only Finance confirms or refuses.
		v1.POST("/assets/:tag/finance-claim", appmw.RequirePermission("mes.change_asset"), api.SuggestFinanceAsset)
		v1.DELETE("/assets/:tag/finance-claim", appmw.RequirePermission("mes.change_asset"), api.WithdrawFinanceAsset)
		v1.GET("/finance-claims", appmw.RequireHolder(FinanceClaimPermissions...), api.FinanceClaims)
		v1.POST("/finance-claims/:id/confirm", appmw.RequireHolder(FinanceClaimPermissions...), api.ConfirmFinanceClaim)
		v1.POST("/finance-claims/:id/refuse", appmw.RequireHolder(FinanceClaimPermissions...), api.RefuseFinanceClaim)
		// A machine leaves the register only when a second person approves.
		v1.POST("/assets/:tag/removal", appmw.RequirePermission("mes.change_asset"), api.RequestMachineRemoval)
		v1.GET("/machine-removals", appmw.RequirePermission("mes.view_asset"), api.MachineRemovals)
		v1.POST("/machine-removals/:id/approve", appmw.RequireHolder(RemovalDecidePermission), api.decideRemoval(true))
		v1.POST("/machine-removals/:id/refuse", appmw.RequireHolder(RemovalDecidePermission), api.decideRemoval(false))
		v1.DELETE("/machine-removals/:id", appmw.RequirePermission("mes.change_asset"), api.WithdrawMachineRemoval)
		v1.DELETE("/assets/:tag", appmw.RequirePermission("mes.change_asset"), api.DeleteAsset)
		// Removing a shop floor with no machines, or a factory holding nothing.
		// The store has had DeleteSection and DeletePlant since #21; these are
		// the routes that reach them, which that PR lost in a rebase.
		v1.DELETE("/plants/:code/sections/:section", appmw.RequirePermission("mes.change_plant"), api.DeleteSection)
		// Only Finance deletes a factory: it is master data that production,
		// procurement, finance and the warehouse also hold by code. Every other
		// tool edits it or sets it inactive. The permission is Finance's, held
		// by finance-controller and finance-administrator (auth seed).
		v1.DELETE("/plants/:code", appmw.RequireHolder(PlantDeletePermission), api.DeletePlant)
		// Quality control copies instrument readings with its service login.
		v1.GET("/assets/:tag/telemetry", appmw.RequireServiceOrPermission("mes.view_telemetry"), api.ListTelemetry)
		v1.GET("/telemetry/history", appmw.RequireServiceOrPermission("mes.view_telemetry"), api.ListTelemetryHistory)
		v1.POST("/telemetry/ingest", appmw.RequirePermission("mes.change_asset"), api.IngestTelemetryBatch)
		v1.POST("/assets/:tag/telemetry", appmw.RequirePermission("mes.change_asset"), api.UpsertTelemetry)

		// Device-ingested hypertable reads (mes_machine_telemetry / OEE daily).
		// Register before :tag/telemetry siblings that share the assets prefix.
		v1.GET("/assets/:tag/machine-readings/latest", appmw.RequirePermission("mes.view_telemetry"), api.LatestMachineReading)
		v1.GET("/assets/:tag/machine-readings", appmw.RequirePermission("mes.view_telemetry"), api.TrackMachineReadings)
		v1.GET("/assets/:tag/machine-oee", appmw.RequirePermission("mes.view_telemetry"), api.ListMachineOEE)

		// Machine-telemetry device registry (edge/machine-telemetry). Keys issued
		// here authenticate POST /api/iot/readings on the ingest service.
		v1.GET("/iot/devices", appmw.RequirePermission("mes.manage_iot_device"), api.ListIoTDevices)
		v1.POST("/iot/devices", appmw.RequirePermission("mes.manage_iot_device"), api.CreateIoTDevice)
		v1.GET("/iot/devices/:id", appmw.RequirePermission("mes.manage_iot_device"), api.GetIoTDevice)
		v1.PATCH("/iot/devices/:id", appmw.RequirePermission("mes.manage_iot_device"), api.PatchIoTDevice)
		v1.POST("/iot/devices/:id/rotate-key", appmw.RequirePermission("mes.manage_iot_device"), api.RotateIoTDeviceKey)
		v1.GET("/iot/ingestion", appmw.RequirePermission("mes.manage_iot_device"), api.MachineTelemetryIngestionGuide)

		v1.GET("/work-orders", appmw.RequirePermission("mes.view_work_order"), api.ListWorkOrders)
		v1.POST("/work-orders", appmw.RequirePermission("mes.add_work_order"), api.CreateWorkOrder)
		v1.GET("/work-orders/:num", appmw.RequirePermission("mes.view_work_order"), api.GetWorkOrder)
		v1.PATCH("/work-orders/:num", appmw.RequirePermission("mes.change_work_order"), api.PatchWorkOrder)
		v1.POST("/work-orders/:num/start", appmw.RequirePermission("mes.change_work_order"), api.StartWorkOrder)
		// The job card: received by the team or person, filled in, and sent
		// back, which closes the work order (job_cards.go).
		v1.POST("/work-orders/:num/receive", appmw.RequirePermission("mes.change_work_order"), api.ReceiveWorkOrder)
		v1.PUT("/work-orders/:num/job-card", appmw.RequirePermission("mes.change_work_order"), api.SaveJobCard)
		v1.POST("/work-orders/:num/job-card/send", appmw.RequirePermission("mes.complete_work_order"), api.SendJobCard)
		v1.POST("/work-orders/:num/job-card/send-back", appmw.RequirePermission("mes.approve_work_order"), api.SendBackJobCard)
		v1.POST("/work-orders/:num/complete", appmw.RequirePermission("mes.complete_work_order"), api.CompleteWorkOrder)
		// Maintenance phase 2: checklists run step by step, sign-off, failure
		// codes and approval (internal/store/maintenance_phase2.go).
		v1.POST("/work-orders/:num/checklist", appmw.RequirePermission("mes.change_work_order"), api.RecordChecklist)
		v1.POST("/work-orders/:num/signoff/technician", appmw.RequirePermission("mes.change_work_order"), api.signoff("technician"))
		// Approving work and checking finished work are supervisor acts:
		// technicians hold complete_work_order, so it cannot stand in here.
		v1.POST("/work-orders/:num/signoff/supervisor", gateGuard(api.Chains, "mes.approve_work_order"), api.signoff("supervisor"))
		// Commissioning handover: installer, engineering, production
		// (internal/store/installation.go). A production user may sign for
		// production with mes.report_fault; the other two are maintenance's.
		v1.POST("/work-orders/:num/handover/:party", handoverPermission(), api.SignHandover)
		v1.POST("/work-orders/:num/failure", appmw.RequirePermission("mes.change_work_order"), api.SetFailure)
		v1.POST("/work-orders/:num/approve", gateGuard(api.Chains, "mes.approve_work_order"), api.decideApproval(true))
		v1.POST("/work-orders/:num/reject", gateGuard(api.Chains, "mes.approve_work_order"), api.decideApproval(false))
		v1.DELETE("/work-orders/:num", appmw.RequirePermission("mes.change_work_order"), api.DeleteWorkOrder)
		api.MountApprovalChains(v1)
		v1.GET("/failure-codes", appmw.RequirePermission("mes.view_work_order"), api.ListFailureCodes)
		// Faults reported from the floor. Anyone who may raise work, or a
		// production user given mes.report_fault, can report one.
		v1.GET("/fault-reports", appmw.RequireAnyPermission("mes.view_alert", "mes.view_work_order", "mes.report_fault"), api.ListFaultReports)
		v1.POST("/fault-reports", appmw.RequireAnyPermission("mes.report_fault", "mes.add_work_order", "mes.ack_alert"), api.CreateFaultReport)
		// Why a request is raised: read by everyone who reports, changed by
		// the supervisors who set up the teams.
		v1.GET("/request-reasons", appmw.RequireAnyPermission("mes.report_fault", "mes.add_work_order", "mes.ack_alert", "mes.view_work_order"), api.ListRequestReasons)
		v1.POST("/request-reasons", appmw.RequirePermission("mes.approve_work_order"), api.SaveRequestReason)
		v1.PATCH("/request-reasons/:code", appmw.RequirePermission("mes.approve_work_order"), api.SaveRequestReason)
		v1.POST("/fault-reports/:id/convert", appmw.RequirePermission("mes.add_work_order"), api.ConvertFaultReport)
		v1.POST("/fault-reports/:id/reject", appmw.RequirePermission("mes.ack_alert"), api.RejectFaultReport)
		// Only for a report raised by mistake: new or seen, no work order, no live stoppage.
		v1.DELETE("/fault-reports/:id", appmw.RequirePermission("mes.ack_alert"), api.DeleteFaultReport)
		// Ask procurement to buy a spare part (iag-procurement imports it).
		v1.POST("/purchase-requests", appmw.RequireAnyPermission("mes.change_work_order", "mes.add_work_order"), api.RequestPurchase)
		// Running-hours meters, for PM due by use.
		v1.POST("/assets/:tag/meter-readings", appmw.RequireAnyPermission("mes.change_asset", "mes.change_work_order"), api.RecordMeterReading)
		v1.GET("/pm-schedules/meter-status", appmw.RequirePermission("mes.view_work_order"), api.ListMeterStatus)

		v1.GET("/downtime-events", appmw.RequirePermission("mes.view_downtime"), api.ListDowntimeEvents)
		v1.POST("/downtime-events", appmw.RequirePermission("mes.add_downtime"), api.CreateDowntimeEvent)
		v1.POST("/downtime-events/:id/end", appmw.RequirePermission("mes.add_downtime"), api.EndDowntimeEvent)
		// 013 — a stop agreed before it happens: start it when it does, or
		// cancel it if it will not. Same permission as logging one: whoever
		// may record a stoppage may plan one.
		v1.POST("/downtime-events/:id/start", appmw.RequirePermission("mes.add_downtime"), api.StartDowntimeEvent)
		v1.POST("/downtime-events/:id/cancel", appmw.RequirePermission("mes.add_downtime"), api.CancelDowntimeEvent)
		v1.DELETE("/downtime-events/:id", appmw.RequirePermission("mes.add_downtime"), api.DeleteDowntimeEvent)

		v1.GET("/pm-templates", appmw.RequirePermission("mes.view_work_order"), api.ListPMTemplates)
		v1.POST("/pm-templates", appmw.RequirePermission("mes.add_work_order"), api.CreatePMTemplate)
		v1.PATCH("/pm-templates/:id", appmw.RequirePermission("mes.change_work_order"), api.PatchPMTemplate)
		v1.DELETE("/pm-templates/:id", appmw.RequirePermission("mes.change_work_order"), api.DeletePMTemplate)
		v1.GET("/pm-schedules", appmw.RequirePermission("mes.view_work_order"), api.ListPMSchedules)
		v1.POST("/pm-schedules", appmw.RequirePermission("mes.add_work_order"), api.CreatePMSchedule)
		v1.PATCH("/pm-schedules/:id", appmw.RequirePermission("mes.change_work_order"), api.PatchPMSchedule)
		v1.POST("/pm-schedules/:id/work-order", appmw.RequirePermission("mes.add_work_order"), api.RaiseServiceJob)
		v1.DELETE("/pm-schedules/:id", appmw.RequirePermission("mes.change_work_order"), api.DeletePMSchedule)
		// Who a work order can be assigned to. The handler and table existed;
		// nothing routed to them, so every technician field was free text.
		v1.GET("/technicians", appmw.RequirePermission("mes.view_work_order"), api.ListTechnicians)
		// Supervisors add people HR lists to the maintenance team and take
		// them off it; approve_work_order is the supervisor's permission.
		v1.GET("/teams", appmw.RequirePermission("mes.view_work_order"), api.ListTeams)
		v1.POST("/teams", appmw.RequirePermission("mes.approve_work_order"), api.SaveTeam)
		v1.PATCH("/teams/:id", appmw.RequirePermission("mes.approve_work_order"), api.SaveTeam)
		v1.GET("/technicians/candidates", appmw.RequirePermission("mes.approve_work_order"), api.TechnicianCandidates)
		v1.POST("/technicians/claim", appmw.RequirePermission("mes.approve_work_order"), api.ClaimTechnician)
		v1.POST("/technicians/:id/release", appmw.RequirePermission("mes.approve_work_order"), api.ReleaseTechnician)
		v1.GET("/maintenance/calendar", appmw.RequirePermission("mes.view_work_order"), api.MaintenanceCalendar)
		// Every preventive job due over a range — the annual calendar
		// (internal/store/forecast.go).
		v1.GET("/maintenance/forecast", appmw.RequirePermission("mes.view_work_order"), api.MaintenanceForecast)
		// Shutdowns (internal/store/shutdown.go): planning and running them
		// writes planned stops, so it takes the downtime permission; putting
		// jobs in takes the work-order one; production records its agreement
		// with the permission it reports faults with.
		v1.GET("/shutdowns", appmw.RequirePermission("mes.view_work_order"), api.ListShutdowns)
		v1.POST("/shutdowns", appmw.RequirePermission("mes.add_downtime"), api.CreateShutdown)
		v1.GET("/shutdowns/:code", appmw.RequirePermission("mes.view_work_order"), api.GetShutdown)
		v1.PATCH("/shutdowns/:code", appmw.RequirePermission("mes.add_downtime"), api.PatchShutdown)
		v1.POST("/shutdowns/:code/jobs", appmw.RequirePermission("mes.change_work_order"), api.SetShutdownJobs)
		v1.POST("/shutdowns/:code/agree", appmw.RequireAnyPermission("mes.report_fault", "mes.add_downtime"), api.AgreeShutdown)
		v1.POST("/shutdowns/:code/start", appmw.RequirePermission("mes.add_downtime"), shutdownStep(api.Store.StartShutdown))
		v1.POST("/shutdowns/:code/finish", appmw.RequirePermission("mes.add_downtime"), shutdownStep(api.Store.FinishShutdown))
		v1.POST("/shutdowns/:code/cancel", appmw.RequirePermission("mes.add_downtime"), shutdownStep(api.Store.CancelShutdown))

		v1.GET("/kpis/definitions", appmw.RequirePermission("mes.view_kpi"), api.ListKPIDefinitions)
		v1.GET("/kpis/snapshots", appmw.RequirePermission("mes.view_kpi"), api.ListKPISnapshots)
		v1.GET("/alert-rules", appmw.RequirePermission("mes.view_alert"), api.ListAlertRules)
		v1.GET("/alerts", appmw.RequirePermission("mes.view_alert"), api.ListAlerts)
		v1.POST("/alerts/:id/ack", appmw.RequirePermission("mes.ack_alert"), api.AckAlert)
		v1.POST("/alerts/:id/resolve", appmw.RequirePermission("mes.ack_alert"), api.ResolveAlert)
		v1.GET("/reports/summary", appmw.RequirePermission("mes.view_kpi"), api.ReportsSummary)
		v1.GET("/reports/library", appmw.RequirePermission("mes.view_kpi"), api.ReportsLibrary)
		v1.GET("/reports/daily-production", appmw.RequirePermission("mes.view_kpi"), api.DailyProductionReport)
		v1.GET("/reliability/summary", appmw.RequirePermission("mes.view_kpi"), api.ReliabilitySummary)
		v1.GET("/reliability/failure-causes", appmw.RequirePermission("mes.view_kpi"), api.FailureCauses)
		v1.GET("/shift-analysis", appmw.RequirePermission("mes.view_kpi"), api.ShiftAnalysis)

		v1.GET("/ai/recommendations", appmw.RequirePermission("mes.view_ai"), api.ListAIRecommendations)
		v1.POST("/ai/recommendations/:id/accept", appmw.RequirePermission("mes.change_ai"), api.AcceptAIRecommendation)
		v1.POST("/ai/recommendations/:id/dismiss", appmw.RequirePermission("mes.change_ai"), api.DismissAIRecommendation)

		v1.GET("/energy/summary", appmw.RequirePermission("mes.view_energy"), api.EnergySummary)
		v1.GET("/energy/readings", appmw.RequirePermission("mes.view_energy"), api.ListEnergyReadings)
		v1.POST("/energy/readings", appmw.RequirePermission("mes.add_energy"), api.RecordEnergyReading)
		v1.DELETE("/energy/readings/:id", appmw.RequirePermission("mes.add_energy"), api.DeleteEnergyReading)

		v1.GET("/integrations/status", appmw.RequirePermission("mes.view_overview"), api.IntegrationStatus)

		admin := v1.Group("/admin")
		{
			adminRead := admin.Group("")
			adminRead.Use(appmw.RequirePermission("mes.admin.read"))
			{
				adminRead.GET("/audit-logs", api.ListAPIAuditLogs)
				adminRead.GET("/monitoring/summary", api.MonitoringSummary)
				adminRead.GET("/monitoring/activity", api.MonitoringActivity)
				adminRead.GET("/config", api.AdminConfig)
				adminRead.GET("/settings", gin.WrapF(SettingsRegistry(api.Cfg).Handler()))
				adminRead.GET("/integrations/calls", api.ListIntegrationCalls)
			}

			adminWrite := admin.Group("")
			adminWrite.Use(appmw.RequireAnyPermission("mes.admin.write", "mes.sync_integrations"))
			{
				adminWrite.POST("/integrations/warehouse/consume", api.WarehouseConsume)
				adminWrite.POST("/integrations/warehouse/output", api.WarehouseOutput)
				adminWrite.POST("/integrations/qc/sample", api.SubmitQCSample)
				adminWrite.POST("/jobs/:job", api.AdminRunJob)
			}
		}
	}

	return r
}

func securityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "strict-origin-when-cross-origin")
		c.Next()
	}
}

func corsMiddleware(origins []string) gin.HandlerFunc {
	allowed := make(map[string]struct{}, len(origins))
	for _, o := range origins {
		allowed[strings.TrimSpace(o)] = struct{}{}
	}
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin != "" {
			if _, ok := allowed["*"]; ok {
				c.Header("Access-Control-Allow-Origin", "*")
			} else if _, ok := allowed[origin]; ok {
				c.Header("Access-Control-Allow-Origin", origin)
				c.Header("Vary", "Origin")
			}
		}
		if c.Request.Method == http.MethodOptions {
			c.Header("Access-Control-Allow-Methods", "GET,POST,PATCH,PUT,DELETE,OPTIONS")
			c.Header("Access-Control-Allow-Headers", "Authorization,Content-Type,X-Request-Id")
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}
