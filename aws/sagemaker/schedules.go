package sagemaker

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

var (
	scheduleStatuses = []string{statusPending, statusFailed, "Scheduled", "Stopped"}
	monitoringTypes  = []string{"DataQuality", "ModelQuality", "ModelBias", "ModelExplainability"}
)

// MonitoringSchedule is a Model Monitor schedule. The API cannot create
// one; [Server.PutMonitoringSchedule] sets one up.
type MonitoringSchedule struct {
	// Region is where the schedule is. The server sets it.
	Region                 string
	MonitoringScheduleName string
	// MonitoringScheduleARN names the schedule in lower case, as SageMaker does.
	MonitoringScheduleARN string
	// Status is Scheduled unless set. Pending settles in Scheduled as lists
	// see it.
	Status                      string
	EndpointName                string
	MonitoringJobDefinitionName string
	// MonitoringType is DataQuality, ModelQuality, ModelBias,
	// ModelExplainability or empty.
	MonitoringType   string
	Tags             map[string]string
	CreationTime     time.Time
	LastModifiedTime time.Time

	seq  uint64
	wait int
}

func (m *MonitoringSchedule) clone() MonitoringSchedule {
	c := *m
	c.Tags = maps.Clone(m.Tags)
	return c
}

type listSchedulesInput struct {
	CreationTimeAfter           *epoch
	CreationTimeBefore          *epoch
	EndpointName                *string
	LastModifiedTimeAfter       *epoch
	LastModifiedTimeBefore      *epoch
	MaxResults                  *int32
	MonitoringJobDefinitionName *string
	MonitoringTypeEquals        *string
	NameContains                *string
	NextToken                   *string
	SortBy                      *string
	SortOrder                   *string
	StatusEquals                *string
}

type scheduleSummaryJSON struct {
	CreationTime                epoch
	EndpointName                string `json:",omitempty"`
	LastModifiedTime            epoch
	MonitoringJobDefinitionName string `json:",omitempty"`
	MonitoringScheduleArn       string
	MonitoringScheduleName      string
	MonitoringScheduleStatus    string
	MonitoringType              string `json:",omitempty"`
}

type listSchedulesOutput struct {
	MonitoringScheduleSummaries []scheduleSummaryJSON
	NextToken                   *string `json:",omitempty"`
}

type deleteScheduleInput struct {
	MonitoringScheduleName *string
}

// PutMonitoringSchedule stores m in region as if it had been created,
// replacing a schedule of the same name, or of a name that differs only in
// case, since the two would share an ARN. It returns m as stored.
func (s *Server) PutMonitoringSchedule(region string, m MonitoringSchedule) (MonitoringSchedule, error) {
	if !nameFormat.re.MatchString(m.MonitoringScheduleName) {
		return MonitoringSchedule{}, fmt.Errorf("sagemaker: monitoring schedule name %q is not valid", m.MonitoringScheduleName)
	}
	m.Status = cmp.Or(m.Status, "Scheduled")
	if !slices.Contains(scheduleStatuses, m.Status) {
		return MonitoringSchedule{}, fmt.Errorf("sagemaker: monitoring schedule status %q is not valid", m.Status)
	}
	if m.MonitoringType != "" && !slices.Contains(monitoringTypes, m.MonitoringType) {
		return MonitoringSchedule{}, fmt.Errorf("sagemaker: monitoring type %q is not valid", m.MonitoringType)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m.Region = region
	m.MonitoringScheduleARN = s.arn(region, "monitoring-schedule/"+strings.ToLower(m.MonitoringScheduleName))
	m.CreationTime = cmp.Or(m.CreationTime, now())
	m.LastModifiedTime = cmp.Or(m.LastModifiedTime, m.CreationTime)
	m.Tags = maps.Clone(m.Tags)
	m.seq, m.wait = s.next(), s.hold()
	s.region(region).schedules[strings.ToLower(m.MonitoringScheduleName)] = &m
	return m.clone(), nil
}

func (m *MonitoringSchedule) settle() {
	if m.Status == statusPending {
		m.Status, m.wait, m.LastModifiedTime = "Scheduled", 0, now()
	}
}

func (s *Server) listMonitoringSchedules(c *call, in *listSchedulesInput) (any, *apiError) {
	var v violations
	v.str(in.EndpointName, "endpointName", nameFormat, false)
	v.str(in.MonitoringJobDefinitionName, "monitoringJobDefinitionName", pattern(nameFormat.pattern, 1, 63), false)
	v.enum(in.MonitoringTypeEquals, "monitoringTypeEquals", monitoringTypes, false)
	v.str(in.NameContains, "nameContains", containsFormat, false)
	v.enum(in.StatusEquals, "statusEquals", scheduleStatuses, false)
	v.enum(in.SortBy, "sortBy", []string{"Name", "CreationTime", "Status"}, false)
	p, err := pagingOf(&v, pageInput{in.MaxResults, in.NextToken, in.SortOrder}, "Descending")
	if err := v.err(); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	created := timeRange{in.CreationTimeAfter, in.CreationTimeBefore}
	modified := timeRange{in.LastModifiedTimeAfter, in.LastModifiedTimeBefore}
	s.mu.Lock()
	defer s.mu.Unlock()
	var matched []*MonitoringSchedule
	for _, m := range s.lookupRegion(c.region).schedules {
		if !contains(m.MonitoringScheduleName, in.NameContains) || !created.holds(m.CreationTime) ||
			(in.EndpointName != nil && m.EndpointName != *in.EndpointName) ||
			(in.MonitoringJobDefinitionName != nil && m.MonitoringJobDefinitionName != *in.MonitoringJobDefinitionName) ||
			(in.MonitoringTypeEquals != nil && m.MonitoringType != *in.MonitoringTypeEquals) {
			continue
		}
		if m.Status == statusPending && s.due(&m.wait) {
			m.settle()
		}
		if modified.holds(m.LastModifiedTime) && (in.StatusEquals == nil || m.Status == *in.StatusEquals) {
			matched = append(matched, m)
		}
	}
	page, next := paginate(matched, func(m *MonitoringSchedule) sortKey {
		switch deref(in.SortBy) {
		case "Name":
			return sortKey{S: m.MonitoringScheduleName}
		case "Status":
			return sortKey{S: m.Status, Seq: m.seq}
		}
		return timeKey(m.CreationTime, m.seq)
	}, p)
	out := listSchedulesOutput{MonitoringScheduleSummaries: []scheduleSummaryJSON{}, NextToken: next}
	for _, m := range page {
		out.MonitoringScheduleSummaries = append(out.MonitoringScheduleSummaries, scheduleSummaryJSON{
			CreationTime: epoch(m.CreationTime), EndpointName: m.EndpointName, LastModifiedTime: epoch(m.LastModifiedTime),
			MonitoringJobDefinitionName: m.MonitoringJobDefinitionName, MonitoringScheduleArn: m.MonitoringScheduleARN,
			MonitoringScheduleName: m.MonitoringScheduleName, MonitoringScheduleStatus: m.Status, MonitoringType: m.MonitoringType,
		})
	}
	return out, nil
}

func (s *Server) deleteMonitoringSchedule(c *call, in *deleteScheduleInput) (any, *apiError) {
	var v violations
	v.str(in.MonitoringScheduleName, "monitoringScheduleName", nameFormat, true)
	if err := v.err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	key := strings.ToLower(*in.MonitoringScheduleName)
	if m, ok := rs.schedules[key]; !ok || m.MonitoringScheduleName != *in.MonitoringScheduleName {
		return nil, notFound("Monitoring schedule %s does not exist.", s.arn(c.region, "monitoring-schedule/"+key))
	}
	delete(rs.schedules, key)
	return struct{}{}, nil
}

// MonitoringSchedules returns every monitoring schedule the server holds,
// ordered by region and creation.
func (s *Server) MonitoringSchedules() []MonitoringSchedule {
	s.mu.Lock()
	defer s.mu.Unlock()
	return collect(s, func(rs *regionState) map[string]*MonitoringSchedule { return rs.schedules }, func(m *MonitoringSchedule) uint64 { return m.seq }, (*MonitoringSchedule).clone)
}
