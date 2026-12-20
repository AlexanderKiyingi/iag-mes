package handlers

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

// Hypertable reads for device-ingested machine telemetry (mes_machine_telemetry /
// mes_machine_oee_daily). Distinct from the EAV /assets/:tag/telemetry endpoints.
//
//	GET /api/v1/assets/:tag/machine-readings/latest
//	GET /api/v1/assets/:tag/machine-readings
//	GET /api/v1/assets/:tag/machine-oee

const (
	maxMachineTrackRange = 7 * 24 * time.Hour
	maxMachineOEERange   = 365 * 24 * time.Hour
	maxMachineTrackRows  = 50000
)

// LatestMachineReading returns the newest hypertable sample for an asset.
func (a *API) LatestMachineReading(c *gin.Context) {
	tag := c.Param("tag")
	r, err := a.Store.LatestMachineReading(c.Request.Context(), tag)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if r == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "no machine telemetry"})
		return
	}
	c.JSON(http.StatusOK, r)
}

// TrackMachineReadings returns raw readings in a time window (cursor via after=).
func (a *API) TrackMachineReadings(c *gin.Context) {
	tag := c.Param("tag")
	from, to, err := parseMachineRange(c, maxMachineTrackRange)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	after, err := parseOptionalTime(c.Query("after"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	readings, err := a.Store.TrackMachineReadings(c.Request.Context(), tag, from, to, limit, after)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	resp := gin.H{
		"assetTag": tag,
		"from":     from,
		"to":       to,
		"readings": readings,
		"count":    len(readings),
	}
	if len(readings) > 0 {
		effective := limit
		if effective <= 0 {
			effective = 5000
		}
		if effective > maxMachineTrackRows {
			effective = maxMachineTrackRows
		}
		if len(readings) >= effective {
			resp["nextAfter"] = readings[len(readings)-1].TS
			resp["hasMore"] = true
		}
	}
	c.JSON(http.StatusOK, resp)
}

// ListMachineOEE returns daily OEE rollups for an asset.
func (a *API) ListMachineOEE(c *gin.Context) {
	tag := c.Param("tag")
	from, to, err := parseMachineRange(c, maxMachineOEERange)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	days, err := a.Store.ListMachineOEEDaily(c.Request.Context(), tag, from, to)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"assetTag": tag,
		"from":     from,
		"to":       to,
		"days":     days,
		"count":    len(days),
	})
}

func parseMachineRange(c *gin.Context, maxSpan time.Duration) (time.Time, time.Time, error) {
	now := time.Now().UTC()
	to := now
	from := now.Add(-24 * time.Hour)
	if v := c.Query("to"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid to: use RFC3339")
		}
		to = t.UTC()
	}
	if v := c.Query("from"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid from: use RFC3339")
		}
		from = t.UTC()
	}
	if !to.After(from) {
		return time.Time{}, time.Time{}, fmt.Errorf("to must be after from")
	}
	if to.Sub(from) > maxSpan {
		return time.Time{}, time.Time{}, fmt.Errorf("range exceeds maximum of %s", maxSpan)
	}
	return from, to, nil
}

func parseOptionalTime(v string) (*time.Time, error) {
	if v == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return nil, fmt.Errorf("invalid after: use RFC3339")
	}
	u := t.UTC()
	return &u, nil
}
