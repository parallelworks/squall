package ec2

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
)

var (
	placementStrategies  = []string{"cluster", "spread", "partition"}
	placementGroupStates = []string{statePending, statusAvailable, stateDeleting, stateDeleted}
)

// PlacementGroup is a placement group.
type PlacementGroup struct {
	// Region is where the group is. The server sets it.
	Region    string
	GroupID   string
	GroupName string
	// Strategy is "cluster", "spread" or "partition".
	Strategy       string
	PartitionCount int
	SpreadLevel    string
	// State is "pending", "available", "deleting" or "deleted".
	State string
	Tags  map[string]string

	wait int
}

func (pg *PlacementGroup) clone() PlacementGroup {
	c := *pg
	c.Tags = maps.Clone(pg.Tags)
	return c
}

func (pg *PlacementGroup) transitional() bool {
	return pg.State == statePending || pg.State == stateDeleting
}

// settlePlacementGroup completes pg's creation or deletion. The caller holds s.mu.
func (s *Server) settlePlacementGroup(rs *regionState, pg *PlacementGroup) {
	switch pg.State {
	case statePending:
		pg.State = statusAvailable
	case stateDeleting:
		delete(rs.placementGroups, pg.GroupName)
	}
	pg.wait = 0
}

// advancePlacementGroup counts a describe of pg, settling it once enough have
// seen it pending or deleting. The caller holds s.mu.
func (s *Server) advancePlacementGroup(rs *regionState, pg *PlacementGroup) {
	if !pg.transitional() || s.settleAfter < 0 {
		return
	}
	if pg.wait > 0 {
		pg.wait--
		return
	}
	s.settlePlacementGroup(rs, pg)
}

type placementGroupXML struct {
	GroupName      string   `xml:"groupName"`
	GroupID        string   `xml:"groupId"`
	State          string   `xml:"state"`
	Strategy       string   `xml:"strategy"`
	PartitionCount int      `xml:"partitionCount,omitempty"`
	SpreadLevel    string   `xml:"spreadLevel,omitempty"`
	Tags           []tagXML `xml:"tagSet>item,omitempty"`
}

func (pg *PlacementGroup) xml() placementGroupXML {
	return placementGroupXML{
		GroupName: pg.GroupName, GroupID: pg.GroupID, State: pg.State, Strategy: pg.Strategy,
		PartitionCount: pg.PartitionCount, SpreadLevel: pg.SpreadLevel, Tags: tagSet(pg.Tags),
	}
}

func placementGroupFields(pg *PlacementGroup) func(string) ([]string, bool) {
	return func(name string) ([]string, bool) {
		switch name {
		case "group-name":
			return one(pg.GroupName), true
		case "spread-level":
			return one(pg.SpreadLevel), true
		case "state":
			return one(pg.State), true
		case "strategy":
			return one(pg.Strategy), true
		}
		return tagFilter(pg.Tags, name)
	}
}

func placementGroupUnknown(name string) *apiError {
	return clientError("InvalidPlacementGroup.Unknown", "The Placement Group '%s' is unknown.", name)
}

// findPlacementGroup returns the group named name, or else with id, in any
// state. The caller holds s.mu.
func (rs *regionState) findPlacementGroup(name, id string) (*PlacementGroup, *apiError) {
	if name != "" {
		if pg, ok := rs.placementGroups[name]; ok {
			return pg, nil
		}
		return nil, placementGroupUnknown(name)
	}
	if !validID("pg", id) {
		return nil, clientError("InvalidPlacementGroupId.Malformed", "Invalid id: %q (expecting \"pg-...\")", id)
	}
	for _, pg := range rs.placementGroups {
		if pg.GroupID == id {
			return pg, nil
		}
	}
	return nil, placementGroupUnknown(id)
}

// placementGroup returns the group named name, or else with id, unless it is
// deleted. The caller holds s.mu.
func (rs *regionState) placementGroup(name, id string) (*PlacementGroup, *apiError) {
	pg, err := rs.findPlacementGroup(name, id)
	if err != nil {
		return nil, err
	}
	if pg.State == stateDeleted {
		return nil, placementGroupUnknown(cmp.Or(name, id))
	}
	return pg, nil
}

type createPlacementGroupResponse struct {
	meta
	PlacementGroup placementGroupXML `xml:"placementGroup"`
}

func (s *Server) createPlacementGroup(c *call) (response, *apiError) {
	name, err := c.p.required("GroupName")
	if err != nil {
		return nil, err
	}
	strategy, err := c.p.required("Strategy")
	if err != nil {
		return nil, err
	}
	if !slices.Contains(placementStrategies, strategy) {
		return nil, invalidValue("Invalid value '%s' for strategy.", strategy)
	}
	partitions, err := c.p.int("PartitionCount")
	if err != nil {
		return nil, err
	}
	if partitions != 0 && (strategy != "partition" || partitions < 1 || partitions > 7) {
		return nil, invalidValue("Invalid value '%d' for partitionCount.", partitions)
	}
	spread := c.p.get("SpreadLevel")
	switch {
	case spread != "" && (strategy != "spread" || spread != "host" && spread != "rack"):
		return nil, invalidValue("Invalid value '%s' for spreadLevel.", spread)
	case spread == "" && strategy == "spread":
		spread = "rack"
	}
	tags, err := c.p.tags("placement-group")
	if err != nil {
		return nil, err
	}
	if err := c.p.done(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.region(c.region)
	if old, ok := rs.placementGroups[name]; ok && old.State != stateDeleted {
		return nil, clientError("InvalidPlacementGroup.Duplicate", "The Placement Group '%s' already exists.", name)
	}
	pg := &PlacementGroup{
		Region: c.region, GroupID: s.newID("pg"), GroupName: name, Strategy: strategy,
		PartitionCount: partitions, SpreadLevel: spread, State: statusAvailable, Tags: tags,
	}
	if s.settleAfter != 0 {
		pg.State, pg.wait = statePending, max(s.settleAfter, 0)
	}
	rs.placementGroups[name] = pg
	return &createPlacementGroupResponse{PlacementGroup: pg.xml()}, nil
}

type describePlacementGroupsResponse struct {
	meta
	PlacementGroups []placementGroupXML `xml:"placementGroupSet>item"`
}

func (s *Server) describePlacementGroups(c *call) (response, *apiError) {
	names, ids := c.p.list("GroupName"), c.p.list("GroupId")
	filters, err := c.p.filters(placementGroupFields(&PlacementGroup{}))
	if err != nil {
		return nil, err
	}
	if err := c.p.done(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	named := func() *apiError {
		for _, name := range names {
			if _, err := rs.findPlacementGroup(name, ""); err != nil {
				return err
			}
		}
		for _, id := range ids {
			if _, err := rs.findPlacementGroup("", id); err != nil {
				return err
			}
		}
		return nil
	}
	if err := named(); err != nil {
		return nil, err
	}
	var covered []*PlacementGroup
	for _, name := range slices.Sorted(maps.Keys(rs.placementGroups)) {
		pg := rs.placementGroups[name]
		if len(names)+len(ids) > 0 && !slices.Contains(names, name) && !slices.Contains(ids, pg.GroupID) {
			continue
		}
		s.advancePlacementGroup(rs, pg)
		if _, ok := rs.placementGroups[name]; ok {
			covered = append(covered, pg)
		}
	}
	if err := named(); err != nil {
		return nil, err
	}
	resp := &describePlacementGroupsResponse{}
	for _, pg := range covered {
		if matchFilters(filters, placementGroupFields(pg)) {
			resp.PlacementGroups = append(resp.PlacementGroups, pg.xml())
		}
	}
	return resp, nil
}

func (s *Server) deletePlacementGroup(c *call) (response, *apiError) {
	name, err := c.p.required("GroupName")
	if err != nil {
		return nil, err
	}
	if err := c.p.done(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	pg, err := rs.placementGroup(name, "")
	if err != nil {
		return nil, err
	}
	if pg.State == stateDeleting {
		return &returnResponse{Return: true}, nil
	}
	for _, inst := range rs.instances {
		if inst.PlacementGroupID == pg.GroupID && inst.State != stateTerminated {
			return nil, clientError("InvalidPlacementGroup.InUse", "The placement group '%s' is in use and may not be deleted.", name)
		}
	}
	pg.State, pg.wait = stateDeleting, max(s.settleAfter, 0)
	if s.settleAfter == 0 {
		s.settlePlacementGroup(rs, pg)
	}
	return &returnResponse{Return: true}, nil
}

// PlacementGroups returns every placement group the server holds, ordered
// by region and name.
func (s *Server) PlacementGroups() []PlacementGroup {
	return collect(s, func(rs *regionState) map[string]*PlacementGroup { return rs.placementGroups }, (*PlacementGroup).clone)
}

// PutPlacementGroup stores pg in region as if it had been created, replacing
// a group with the same name, and returns it as stored. It needs a GroupName
// and a Strategy, and fills in the GroupID and, for a spread group, the
// spread level "rack". Its State is "available" unless set: a "pending" or
// "deleting" group settles as one a call made would, and a "deleted" one
// stays listed, unusable, until a group of its name is created or put.
func (s *Server) PutPlacementGroup(region string, pg PlacementGroup) (PlacementGroup, error) {
	switch {
	case pg.GroupName == "":
		return PlacementGroup{}, errors.New("ec2: a placement group needs a name")
	case !slices.Contains(placementStrategies, pg.Strategy):
		return PlacementGroup{}, fmt.Errorf("ec2: invalid placement strategy %q", pg.Strategy)
	case pg.State != "" && !slices.Contains(placementGroupStates, pg.State):
		return PlacementGroup{}, fmt.Errorf("ec2: invalid placement group state %q", pg.State)
	case pg.GroupID != "" && !validID("pg", pg.GroupID):
		return PlacementGroup{}, fmt.Errorf("ec2: invalid placement group ID %q", pg.GroupID)
	}
	if err := validateTags(pg.Tags); err != nil {
		return PlacementGroup{}, err
	}
	pg.Region, pg.State, pg.Tags = region, cmp.Or(pg.State, statusAvailable), maps.Clone(pg.Tags)
	if pg.Strategy == "spread" && pg.SpreadLevel == "" {
		pg.SpreadLevel = "rack"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.region(region)
	if pg.GroupID == "" {
		pg.GroupID = s.newID("pg")
	}
	pg.wait = 0
	if pg.transitional() {
		pg.wait = max(s.settleAfter, 0)
	}
	stored := pg
	rs.placementGroups[pg.GroupName] = &stored
	return stored.clone(), nil
}
