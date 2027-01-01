package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	appmw "iag-mes/backend/internal/middleware"
	"iag-mes/backend/internal/store"
)

// bindOptional reads a body if one was sent.
func bindOptional(c *gin.Context, into any) bool {
	if c.Request.ContentLength == 0 {
		return true
	}
	if err := c.ShouldBindJSON(into); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return false
	}
	return true
}

func answer(c *gin.Context, item any, err error) {
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

// ReceiveWorkOrder handles POST /work-orders/:num/receive. received_by names
// someone else when a planner enters it for them.
func (a *API) ReceiveWorkOrder(c *gin.Context) {
	var body struct {
		ReceivedBy string `json:"received_by"`
	}
	if !bindOptional(c, &body) {
		return
	}
	item, err := a.Store.ReceiveWorkOrder(c.Request.Context(), c.Param("num"), body.ReceivedBy, appmw.ActorName(c))
	answer(c, item, err)
}

// SaveJobCard handles PUT /work-orders/:num/job-card: what is filled in so far.
func (a *API) SaveJobCard(c *gin.Context) {
	var body store.JobCardInput
	if !bindOptional(c, &body) {
		return
	}
	item, err := a.Store.SaveJobCard(c.Request.Context(), c.Param("num"), body, appmw.ActorName(c))
	answer(c, item, err)
}

// SendJobCard handles POST /work-orders/:num/job-card/send: the results go
// back and the work order closes.
func (a *API) SendJobCard(c *gin.Context) {
	var body store.JobCardInput
	if !bindOptional(c, &body) {
		return
	}
	item, err := a.Store.SendJobCard(c.Request.Context(), c.Param("num"), body, appmw.ActorName(c))
	answer(c, item, err)
}

// SendBackJobCard handles POST /work-orders/:num/job-card/send-back.
func (a *API) SendBackJobCard(c *gin.Context) {
	var body struct {
		Reason string `json:"reason"`
	}
	if !bindOptional(c, &body) {
		return
	}
	item, err := a.Store.SendBackJobCard(c.Request.Context(), c.Param("num"), body.Reason, appmw.ActorName(c))
	answer(c, item, err)
}

// ListTeams handles GET /teams.
func (a *API) ListTeams(c *gin.Context) {
	items, err := a.Store.ListTeams(c.Request.Context())
	answer(c, gin.H{"items": items}, err)
}

// SaveTeam handles POST /teams and PATCH /teams/:id.
func (a *API) SaveTeam(c *gin.Context) {
	var id *uuid.UUID
	if c.Param("id") != "" {
		parsed, ok := pathUUID(c, "id")
		if !ok {
			return
		}
		id = &parsed
	}
	var body store.TeamInput
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	item, err := a.Store.SaveTeam(c.Request.Context(), id, body, appmw.ActorName(c))
	answer(c, item, err)
}

// ListRequestReasons handles GET /request-reasons.
func (a *API) ListRequestReasons(c *gin.Context) {
	items, err := a.Store.ListRequestReasons(c.Request.Context())
	answer(c, gin.H{"items": items}, err)
}

// SaveRequestReason handles POST /request-reasons and PATCH /request-reasons/:code.
func (a *API) SaveRequestReason(c *gin.Context) {
	var body store.RequestReasonInput
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	item, err := a.Store.SaveRequestReason(c.Request.Context(), c.Param("code"), body, appmw.ActorName(c))
	answer(c, item, err)
}
