package handlers

import (
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"iag-mes/backend/internal/store"
)

// Machine IoT device registry — issues API keys for edge/machine-telemetry.
//
//	GET    /api/v1/iot/devices
//	POST   /api/v1/iot/devices
//	GET    /api/v1/iot/devices/:id
//	PATCH  /api/v1/iot/devices/:id
//	POST   /api/v1/iot/devices/:id/rotate-key
//	GET    /api/v1/iot/ingestion

type createIoTDeviceBody struct {
	Serial   string `json:"serial" binding:"required"`
	Label    string `json:"label"`
	AssetTag string `json:"assetTag"`
	// Pointer so omitted issueKey defaults to true (ingest needs a key).
	// Explicit false still creates a registry row without a key.
	IssueKey *bool `json:"issueKey"`
}

type updateIoTDeviceBody struct {
	Label    *string `json:"label"`
	AssetTag *string `json:"assetTag"`
	IsActive *bool   `json:"isActive"`
}

func (a *API) ListIoTDevices(c *gin.Context) {
	rows, err := a.Store.ListIoTDevices(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, rows)
}

func (a *API) CreateIoTDevice(c *gin.Context) {
	var body createIoTDeviceBody
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	issueKey := true
	if body.IssueKey != nil {
		issueKey = *body.IssueKey
	}
	created, err := a.Store.CreateIoTDevice(c.Request.Context(), store.CreateIoTDeviceInput{
		Serial:   body.Serial,
		Label:    body.Label,
		AssetTag: body.AssetTag,
		IssueKey: issueKey,
	})
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, store.ErrIoTUnknownAsset) {
			status = http.StatusBadRequest
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusCreated, created)
}

func (a *API) GetIoTDevice(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	d, err := a.Store.GetIoTDevice(c.Request.Context(), id)
	if errors.Is(err, store.ErrIoTDeviceNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, d)
}

func (a *API) PatchIoTDevice(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	var body updateIoTDeviceBody
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	d, err := a.Store.UpdateIoTDevice(c.Request.Context(), id, store.UpdateIoTDeviceInput{
		Label:    body.Label,
		AssetTag: body.AssetTag,
		IsActive: body.IsActive,
	})
	if errors.Is(err, store.ErrIoTDeviceNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, d)
}

func (a *API) RotateIoTDeviceKey(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return
	}
	key, err := a.Store.RotateIoTDeviceAPIKey(c.Request.Context(), id)
	if errors.Is(err, store.ErrIoTDeviceNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"apiKey": key})
}

// MachineTelemetryIngestionGuide tells operators where relays should POST.
// Mirrors Fleet's ingestion guide: never invent a reachable URL when none is
// configured — that programs devices against a hostname that resolves nowhere.
func (a *API) MachineTelemetryIngestionGuide(c *gin.Context) {
	ingestBase := strings.TrimRight(strings.TrimSpace(os.Getenv("MACHINE_TELEMETRY_INGEST_URL")), "/")
	configured := ingestBase != ""
	httpBlock := gin.H{"configured": configured}
	if !configured {
		httpBlock["error"] = "MACHINE_TELEMETRY_INGEST_URL is not set on this deployment — " +
			"no HTTP ingest address to give out. Set it to the base a device should " +
			"POST to: the API gateway's mes prefix when ingest sits behind the " +
			"gateway (the gateway already routes /api/v1/mes/api/iot/readings to it " +
			"and allows POST unauthenticated, so the device's own API key is what " +
			"authenticates), or the ingest service's own public origin when it is " +
			"exposed directly."
	}
	c.JSON(http.StatusOK, gin.H{
		"service": "machine-telemetry",
		"http": mergeMachineIngestHTTP(httpBlock, configured, ingestBase, gin.H{
			"method":      "POST",
			"contentType": "application/json",
			"authorization": gin.H{
				"scheme": "Bearer",
				"hint":   "Plaintext API key issued on device create or rotate-key; only the SHA-256 digest is stored.",
			},
			"maxBatch": 1000,
			"bodyShape": gin.H{
				"single":         "object or array of objects",
				"assetTag":       "optional when the device row has a default asset binding (required otherwise)",
				"requiredFields": []string{"state"},
				"optionalFields": []string{
					"ts", "spindleRpm", "feedRate", "temperatureC", "vibrationMmS",
					"pressureBar", "powerKw", "goodCount", "rejectCount", "cycleCount",
					"faultCode", "raw",
				},
			},
			"sample": []map[string]any{{
				"assetTag": "MCH-001", "ts": "2026-06-13T08:30:00Z",
				"state": "running", "goodCount": 980, "rejectCount": 20,
				"cycleCount": 1000, "temperatureC": 64.5,
			}},
		}),
		"mtp": gin.H{
			"tcpPort": 5037,
			"note":    "Binary Machine Telemetry Protocol — see edge/machine-telemetry README.",
		},
		"reads": gin.H{
			"latest":   "GET /api/v1/assets/:tag/machine-readings/latest",
			"track":    "GET /api/v1/assets/:tag/machine-readings?from=&to=&limit=&after=",
			"oeeDaily": "GET /api/v1/assets/:tag/machine-oee?from=&to=",
		},
		"note": "Register a device with issueKey=true, bind assetTag to a mes_assets.tag, then POST readings with the returned apiKey.",
	})
}

func mergeMachineIngestHTTP(head gin.H, configured bool, base string, body gin.H) gin.H {
	out := gin.H{}
	for k, v := range head {
		out[k] = v
	}
	for k, v := range body {
		out[k] = v
	}
	if configured {
		// /api/iot/readings is the path that also exists on the API gateway
		// (prefix /api/v1/mes/api/iot/readings). /v1/readings is ingest-direct only.
		out["url"] = base + "/api/iot/readings"
		out["directPath"] = base + "/v1/readings"
		out["directPathNote"] = "Served only by a directly-exposed ingest; " +
			"the API gateway does not route it. Use `url` unless you are " +
			"posting straight at the ingest service."
	}
	return out
}
