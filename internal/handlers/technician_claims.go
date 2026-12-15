package handlers

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	appmw "iag-mes/backend/internal/middleware"
	"iag-mes/backend/internal/store"
)

// Maintenance adds technicians by claiming someone HR already lists, from any
// department, and takes them off the team again. People are never typed or
// edited here: HR owns them.

const hrUnreachable = "MES cannot reach HR's people directory. Ask an administrator to set UPSTREAM_ERP on MES."

// TechnicianCandidates searches HR's working people for the "Add technician"
// box, marking who is already on the team.
func (a *API) TechnicianCandidates(c *gin.Context) {
	if a.HR == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": hrUnreachable})
		return
	}
	people, err := a.HR.SearchPeople(c.Request.Context(), c.Query("q"), "", 20)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "HR's people directory did not answer. Try again in a minute."})
		return
	}
	team, err := a.Store.ListTechnicians(c.Request.Context(), false)
	if err != nil {
		writeStoreError(c, err)
		return
	}
	onTeam := map[string]bool{}
	for _, t := range team {
		if t.HREmployeeNo != nil {
			onTeam[strings.ToLower(*t.HREmployeeNo)] = true
		}
	}
	items := make([]gin.H, 0, len(people))
	for _, m := range people {
		p := store.ParseHRPerson(m)
		items = append(items, gin.H{
			"employee_no":     p.EmployeeNo,
			"name":            strings.TrimSpace(p.FirstName + " " + p.LastName),
			"job_title":       p.JobTitle,
			"department_code": p.DepartmentCode,
			"employment_type": p.EmploymentType,
			"plant_code":      p.PlantCode,
			"on_team":         onTeam[strings.ToLower(p.EmployeeNo)],
		})
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// ClaimTechnician adds one HR employee to the maintenance team. The person is
// looked up in HR by number, so only a working employee HR lists can join.
func (a *API) ClaimTechnician(c *gin.Context) {
	var body struct {
		EmployeeNo string `json:"employee_no"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || strings.TrimSpace(body.EmployeeNo) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "employee_no is required"})
		return
	}
	if a.HR == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": hrUnreachable})
		return
	}
	people, err := a.HR.SearchPeople(c.Request.Context(), "", body.EmployeeNo, 1)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "HR's people directory did not answer. Try again in a minute."})
		return
	}
	if len(people) == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "HR has no working employee " + strings.TrimSpace(body.EmployeeNo) + "."})
		return
	}
	t, err := a.Store.ClaimTechnician(c.Request.Context(), store.ParseHRPerson(people[0]), appmw.ActorName(c))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, t)
}

// ReleaseTechnician takes someone off the maintenance team (inactive, never
// deleted, so their work orders keep the name).
func (a *API) ReleaseTechnician(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "unknown technician"})
		return
	}
	t, err := a.Store.ReleaseTechnician(c.Request.Context(), id, appmw.ActorName(c))
	if err != nil {
		writeStoreError(c, err)
		return
	}
	c.JSON(http.StatusOK, t)
}
