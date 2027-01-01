package handlers

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"iag-mes/backend/internal/approvals"
	"iag-mes/backend/internal/auditlog"
	"iag-mes/backend/internal/config"
	"iag-mes/backend/internal/db"
	"iag-mes/backend/internal/events"
	"iag-mes/backend/internal/integrations"
	"iag-mes/backend/internal/store"

	"github.com/jackc/pgx/v5/pgxpool"
)

type API struct {
	// Chains runs the work-order approval and the supervisor's check on stored
	// chains. nil = the permission-gated verbs MES has always had.
	Chains *approvals.Gates
	Cfg    *config.Config
	Store  *store.Store
	Audit  *auditlog.Store
	Bus    *events.Bus
	Pool   *pgxpool.Pool
	Bridge *integrations.Bridge
	// HR is HR's people directory, for claiming technicians. Nil when
	// UPSTREAM_ERP is unset: the claim routes then answer 503.
	HR HRDirectory
	// Finance is Finance's asset list, which machines are registered from. Nil
	// when UPSTREAM_FINANCE is unset.
	Finance FinanceAssets
	// StoresDepartments is Stores' list of departments. Nil when
	// UPSTREAM_WAREHOUSE is unset.
	StoresDepartments StoresDepartments
}

// HRDirectory is the part of the HR client the technician claim routes use.
type HRDirectory interface {
	SearchPeople(ctx context.Context, q, employeeNo string, limit int) ([]map[string]any, error)
}

func (a *API) Health(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok", "service": a.Cfg.ServiceName})
}

func (a *API) Ready(c *gin.Context) {
	if err := db.Ping(c.Request.Context(), a.Pool); err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "degraded", "database": false})
		return
	}
	// event_bus_configured, not event_bus: Bus.Enabled() reports only
	// that brokers were configured, and is true for a producer that has
	// never reached a broker. Reporting it as "event_bus" made a service
	// with an unreachable broker look connected, which is how a
	// platform-wide Kafka outage went unnoticed behind green probes.
	c.JSON(http.StatusOK, gin.H{"status": "ready", "database": true, "event_bus_configured": a.Bus != nil && a.Bus.Enabled()})
}

// queryLimit reads a caller's page size, or zero to take the store's default.
//
// The list handlers passed a literal 50, so `?limit=` was accepted by the
// router, ignored by the handler, and a caller asking for more got fifty rows
// with nothing to say it had been capped. The store still clamps the result.
func queryLimit(c *gin.Context) int {
	n, err := strconv.Atoi(strings.TrimSpace(c.Query("limit")))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func queryOffset(c *gin.Context) int {
	n, _ := strconv.Atoi(strings.TrimSpace(c.Query("offset")))
	return n
}

func writeStoreError(c *gin.Context, err error) {
	// errors.Is, not ==: a sentinel wrapped with %w to say *why* the input was
	// refused used to miss all three of these and fall through to the 500
	// below. The persist layer retries a 5xx three times and then reports a
	// generic failure, so a message naming the wrong field never reached
	// anyone — the clearer the error, the more certainly it was lost.
	if errors.Is(err, store.ErrNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	if errors.Is(err, store.ErrConflict) {
		// As with bad input: the wrapped text says what is in the way ("2
		// acceptance tests failed", "waiting for approval"), and a bare
		// "conflict" left the person on the screen with nothing to act on.
		msg := "conflict"
		if err != store.ErrConflict {
			msg = strings.TrimPrefix(err.Error(), store.ErrConflict.Error()+": ")
		}
		c.JSON(http.StatusConflict, gin.H{"error": msg})
		return
	}
	if errors.Is(err, store.ErrBadInput) {
		// The wrapped text is the reason; a bare sentinel has none to give.
		msg := "invalid input"
		if err != store.ErrBadInput {
			msg = strings.TrimPrefix(err.Error(), store.ErrBadInput.Error()+": ")
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	// A value that must be one of a kind is taken. As a 500 it was retried and
	// shown as a fault, with the database's own words in the log.
	if msg, ok := store.DuplicateKey(err); ok {
		c.JSON(http.StatusConflict, gin.H{"error": msg})
		return
	}
	// A CHECK constraint refused a value. That is the caller's request being
	// wrong, not this service failing. Handlers validate the sets they know
	// about; this catches the rest, and keeps a client that retries 5xx from
	// retrying a request that can never succeed.
	if name, ok := store.IsCheckViolation(err); ok {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "a value in this request is outside the set its column allows",
			"hint":  "constraint: " + name,
		})
		return
	}
	c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
}
