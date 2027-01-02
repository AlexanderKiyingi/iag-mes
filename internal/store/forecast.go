package store

// The maintenance forecast: every preventive job due over a range of dates,
// for the annual calendar and for shutdown and parts planning. Each job
// carries its template's parts, which the parts forecast adds up.
//
// Nothing is stored. Each schedule is projected forward from its next due
// date:
//   - by days: one interval at a time;
//   - by running hours: at the machine's recent rate of use (the meter
//     readings of the last 30 days), so those dates are estimates;
//   - a template with both is due at whichever comes first, as the PM job
//     raises it.
//
// After the first occurrence the projection assumes each job is done on the
// day it falls due. A template with attrs.fixed_dates keeps its calendar
// whenever the job is actually done (advanceSchedule), so its
// dates hold; one without drifts by however late each job is finished.
//
// A service a bigger one takes in is left out on the days it is done in that
// one's job, which carries its parts and hours (services_together.go).

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// MaxForecastDays bounds a forecast: a year and a little, so a calendar year
// can be asked for from any day in it.
const MaxForecastDays = 400

// maxOccurrences bounds one schedule's projection, so a one-day interval over
// a year is still a sane answer.
const maxOccurrences = 400

const meterRateWindow = 30 * 24 * time.Hour

type ForecastItem struct {
	ScheduleID   uuid.UUID `json:"schedule_id"`
	TemplateID   uuid.UUID `json:"template_id"`
	TemplateCode string    `json:"template_code"`
	TemplateName string    `json:"template_name"`
	AssetTag     string    `json:"asset_tag"`
	AssetName    string    `json:"asset_name"`
	PlantCode    string    `json:"plant_code"`
	SectionCode  string    `json:"section_code"`
	DueOn        string    `json:"due_on"`
	// Basis is what made it due: days or hours.
	Basis string `json:"basis"`
	// Estimated marks a date projected from running hours.
	Estimated bool `json:"estimated"`
	// Overdue marks a job already past its due date at the start of the
	// range; it is shown on its due date so it is not lost.
	Overdue bool `json:"overdue"`
	// Occurrence counts from 0, the schedule's next job.
	Occurrence int `json:"occurrence"`
	// WorkOrder is the open job already raised for this occurrence.
	WorkOrder      string   `json:"work_order,omitempty"`
	EstimatedHours *float64 `json:"estimated_hours,omitempty"`
	CrewSize       *float64 `json:"crew_size,omitempty"`
	FixedDates     bool     `json:"fixed_dates"`
	// Parts the job uses, from its template (planned_parts.go).
	Parts []PlannedPart `json:"parts"`
}

// ForecastGap is a schedule that could not be fully projected, and why.
type ForecastGap struct {
	ScheduleID   uuid.UUID `json:"schedule_id"`
	AssetTag     string    `json:"asset_tag"`
	TemplateCode string    `json:"template_code"`
	Reason       string    `json:"reason"`
}

type Forecast struct {
	From  string         `json:"from"`
	To    string         `json:"to"`
	Items []ForecastItem `json:"items"`
	Gaps  []ForecastGap  `json:"gaps"`
}

// projection is one projected due date.
type projection struct {
	At      time.Time
	Basis   string
	Overdue bool
}

// projectSchedule lists the due dates of one schedule from next onwards, up
// to and including `to`, dropping those before `from` except an overdue
// first one. intervalDays ≤ 0 means by hours only; hoursPerInterval is the
// days one running-hours interval lasts at the current rate (≤ 0 means not by
// hours), and hoursFirst the date the current hours interval runs out.
func projectSchedule(next time.Time, intervalDays int, fixed bool, hoursFirst time.Time, daysPerHoursInterval float64,
	now, from, to time.Time) []projection {
	out, _ := projectTogether(next, intervalDays, fixed, hoursFirst, daysPerHoursInterval, nil, now, from, to)
	return out
}

// biggerJob is a date a bigger service takes this one in, and how long this
// one waits for it.
type biggerJob struct {
	At   time.Time
	Join time.Duration
}

// projectTogether is projectSchedule for a service that bigger ones take in:
// `bigger`, in date order, are their jobs. It is done in those instead of on
// its own date, so they are not in the list. The second result is every date
// of its own, before `from` as well.
func projectTogether(next time.Time, intervalDays int, fixed bool, hoursFirst time.Time, daysPerHoursInterval float64,
	bigger []biggerJob, now, from, to time.Time) ([]projection, []time.Time) {
	byDays := intervalDays > 0
	byHours := daysPerHoursInterval > 0
	if !byDays && !byHours {
		return nil, nil
	}
	out := []projection{}
	all := []time.Time{}
	dayDue := next
	hourDue := hoursFirst
	first := true
	for i := 0; i < maxOccurrences; i++ {
		var at time.Time
		basis := "days"
		switch {
		case byDays && byHours:
			at = dayDue
			if hourDue.Before(dayDue) {
				at, basis = hourDue, "hours"
			}
		case byDays:
			at = dayDue
		default:
			at, basis = hourDue, "hours"
		}
		waits := at
		if waits.Before(now) {
			waits = now
		}
		if len(bigger) > 0 && !bigger[0].At.After(waits.Add(bigger[0].Join)) {
			done := bigger[0].At
			if done.Before(now) {
				done = now
			}
			bigger = bigger[1:]
			if byDays {
				dayDue = nextAfterBigger(dayDue, intervalDays, fixed, done)
			}
			if byHours {
				hourDue = done.Add(time.Duration(daysPerHoursInterval * 24 * float64(time.Hour)))
			}
			first = false
			continue
		}
		if at.After(to) {
			break
		}
		overdue := first && at.Before(now)
		first = false
		all = append(all, at)
		if !at.Before(from) || overdue {
			out = append(out, projection{At: at, Basis: basis, Overdue: overdue})
		}
		// The next job is counted from this one. An overdue job is assumed
		// done today.
		done := at
		if overdue {
			done = now
		}
		if byDays {
			if fixed && basis == "days" {
				dayDue = dayDue.AddDate(0, 0, intervalDays)
				for !dayDue.After(done) {
					dayDue = dayDue.AddDate(0, 0, intervalDays)
				}
			} else {
				dayDue = done.AddDate(0, 0, intervalDays)
			}
		}
		if byHours {
			hourDue = done.Add(time.Duration(daysPerHoursInterval * 24 * float64(time.Hour)))
		}
	}
	return out, all
}

// meterRate is a machine's running hours per day over the last 30 days, from
// the first and last readings in that window. ok is false without two
// readings a day apart, or when the meter went backwards (a reset).
func (s *Store) meterRate(ctx context.Context, tag string, now time.Time) (rate float64, ok bool, err error) {
	var first, last *TelemetryPoint
	rows, err := s.pool.Query(ctx, `
		(SELECT COALESCE(value_normalised, value), recorded_at FROM mes_telemetry_timeseries
		  WHERE asset_tag = $1 AND metric = $2 AND recorded_at >= $3 AND recorded_at <= $4
		  ORDER BY recorded_at ASC, id ASC LIMIT 1)
		UNION ALL
		(SELECT COALESCE(value_normalised, value), recorded_at FROM mes_telemetry_timeseries
		  WHERE asset_tag = $1 AND metric = $2 AND recorded_at >= $3 AND recorded_at <= $4
		  ORDER BY recorded_at DESC, id DESC LIMIT 1)`, tag, MeterMetric, now.Add(-meterRateWindow), now)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var p TelemetryPoint
		if err := rows.Scan(&p.Value, &p.RecordedAt); err != nil {
			return 0, false, err
		}
		if first == nil {
			first = &p
		} else {
			last = &p
		}
	}
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	if first == nil || last == nil {
		return 0, false, nil
	}
	days := last.RecordedAt.Sub(first.RecordedAt).Hours() / 24
	used := last.Value - first.Value
	if days < 1 || used <= 0 {
		return 0, false, nil
	}
	return used / days, true, nil
}

func templateFloat(t PMTemplate, key string) *float64 {
	v := numberAttr(t.Attrs[key])
	if v == nil || *v <= 0 {
		return nil
	}
	return v
}

// FixedDates says whether a template keeps its calendar when a job is done
// late.
func FixedDates(t PMTemplate) bool {
	v, _ := t.Attrs["fixed_dates"].(bool)
	return v
}

// MaintenanceForecast projects every preventive schedule over [from, to],
// optionally for one factory. Retired machines are left out.
func (s *Store) MaintenanceForecast(ctx context.Context, from, to time.Time, plant string) (*Forecast, error) {
	from = time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)
	to = time.Date(to.Year(), to.Month(), to.Day(), 23, 59, 59, 0, time.UTC)
	if to.Before(from) {
		return nil, fmt.Errorf("%w: the range ends before it starts", ErrBadInput)
	}
	if to.Sub(from) > MaxForecastDays*24*time.Hour {
		return nil, fmt.Errorf("%w: a forecast covers at most %d days", ErrBadInput, MaxForecastDays)
	}
	now := time.Now().UTC()
	schedules, err := s.ListPMSchedules(ctx, "")
	if err != nil {
		return nil, err
	}
	templates, err := s.ListPMTemplates(ctx)
	if err != nil {
		return nil, err
	}
	tplByID := map[uuid.UUID]PMTemplate{}
	for _, t := range templates {
		tplByID[t.ID] = t
	}
	assets, err := s.ListAssets(ctx, AssetFilter{PlantCode: strings.TrimSpace(plant)})
	if err != nil {
		return nil, err
	}
	assetByTag := map[string]Asset{}
	for _, a := range assets {
		assetByTag[a.Tag] = a
	}
	openWO := map[uuid.UUID]string{}
	rows, err := s.pool.Query(ctx, `
		SELECT pm_schedule_id, num FROM mes_work_orders
		WHERE pm_schedule_id IS NOT NULL AND status NOT IN ('completed', 'cancelled')
		ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id uuid.UUID
		var num string
		if err := rows.Scan(&id, &num); err != nil {
			rows.Close()
			return nil, err
		}
		openWO[id] = num
	}
	rows.Close()

	out := &Forecast{From: from.Format("2006-01-02"), To: to.Format("2006-01-02"), Items: []ForecastItem{}, Gaps: []ForecastGap{}}
	rates := map[string]*float64{}
	// Bigger services first: the smaller ones they take in follow their dates.
	all := byCode(templates)
	inner := map[uuid.UUID][]PMTemplate{}
	for _, t := range templates {
		inner[t.ID] = all.takenIn(t)
	}
	sort.SliceStable(schedules, func(i, j int) bool {
		return len(inner[schedules[i].TemplateID]) > len(inner[schedules[j].TemplateID])
	})
	paused := map[string]bool{}
	for _, sch := range schedules {
		if sch.PausedAt != nil {
			paused[sch.AssetTag+"|"+sch.TemplateID.String()] = true
		}
	}
	bigger := map[string][]biggerJob{}
	for _, sch := range schedules {
		tpl, ok := tplByID[sch.TemplateID]
		if !ok || sch.PausedAt != nil || IsCommissioningTemplate(tpl) {
			continue
		}
		asset, ok := assetByTag[sch.AssetTag]
		if !ok || asset.Status == "retired" {
			continue
		}
		gap := func(reason string) {
			out.Gaps = append(out.Gaps, ForecastGap{ScheduleID: sch.ID, AssetTag: sch.AssetTag, TemplateCode: tpl.Code, Reason: reason})
		}
		var hoursFirst time.Time
		var daysPerInterval float64
		if interval := intervalHoursOf(tpl); interval > 0 {
			if _, seen := rates[sch.AssetTag]; !seen {
				rate, ok, err := s.meterRate(ctx, sch.AssetTag, now)
				if err != nil {
					return nil, err
				}
				if ok {
					rates[sch.AssetTag] = &rate
				} else {
					rates[sch.AssetTag] = nil
				}
			}
			status, err := s.MeterStatusFor(ctx, sch, tpl)
			if err != nil {
				return nil, err
			}
			switch rate := rates[sch.AssetTag]; {
			case rate == nil:
				gap("running hours not forecast — fewer than two meter readings a day apart in the last 30 days")
			case status == nil || status.UsedHours == nil || status.ReadAt == nil:
				gap("running hours not forecast — no reading to count from")
			default:
				left := interval - *status.UsedHours
				if left < 0 {
					left = 0
				}
				hoursFirst = status.ReadAt.Add(time.Duration(left / *rate * 24 * float64(time.Hour)))
				daysPerInterval = interval / *rate
			}
		}
		key := func(id uuid.UUID) string { return sch.AssetTag + "|" + id.String() }
		jobs := bigger[key(tpl.ID)]
		sort.Slice(jobs, func(i, j int) bool { return jobs[i].At.Before(jobs[j].At) })
		dates, each := projectTogether(sch.NextDueAt.UTC(), tpl.IntervalDays, FixedDates(tpl), hoursFirst, daysPerInterval, jobs, now, from, to)
		does := []PMTemplate{}
		for _, t := range inner[tpl.ID] {
			if paused[key(t.ID)] {
				continue
			}
			does = append(does, t)
			for _, at := range each {
				bigger[key(t.ID)] = append(bigger[key(t.ID)], biggerJob{at, joinTime(tpl)})
			}
		}
		tpl = withIncluded(tpl, does)
		parts := TemplateParts(tpl)
		for i, p := range dates {
			item := ForecastItem{
				ScheduleID:     sch.ID,
				TemplateID:     tpl.ID,
				TemplateCode:   tpl.Code,
				TemplateName:   tpl.Name,
				AssetTag:       asset.Tag,
				AssetName:      asset.Name,
				PlantCode:      asset.PlantCode,
				SectionCode:    asset.SectionCode,
				DueOn:          p.At.Format("2006-01-02"),
				Basis:          p.Basis,
				Estimated:      p.Basis == "hours",
				Overdue:        p.Overdue,
				Occurrence:     i,
				EstimatedHours: templateFloat(tpl, "estimated_hours"),
				CrewSize:       templateFloat(tpl, "crew_size"),
				FixedDates:     FixedDates(tpl),
				Parts:          parts,
			}
			if i == 0 {
				item.WorkOrder = openWO[sch.ID]
			}
			out.Items = append(out.Items, item)
		}
	}
	sort.SliceStable(out.Items, func(i, j int) bool {
		a, b := out.Items[i], out.Items[j]
		if a.DueOn != b.DueOn {
			return a.DueOn < b.DueOn
		}
		return a.AssetTag < b.AssetTag
	})
	return out, nil
}
