package filestore

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Instance states, as the API names them.
const (
	StateCreating    = "CREATING"
	StateReady       = "READY"
	StateRepairing   = "REPAIRING"
	StateDeleting    = "DELETING"
	StateError       = "ERROR"
	StateRestoring   = "RESTORING"
	StateSuspended   = "SUSPENDED"
	StateSuspending  = "SUSPENDING"
	StateResuming    = "RESUMING"
	StateReverting   = "REVERTING"
	StatePromoting   = "PROMOTING"
	stateUnspecified = "STATE_UNSPECIFIED"
)

// Instance is a Filestore instance, in the API's JSON shape.
type Instance struct {
	// Name is the full resource name, projects/{project}/locations/{location}/instances/{id}.
	Name          string    `json:"name"`
	Description   string    `json:"description,omitzero"`
	State         string    `json:"state"`
	StatusMessage string    `json:"statusMessage,omitzero"`
	CreateTime    time.Time `json:"createTime"`
	// Tier is the service tier, such as "BASIC_HDD" or "ZONAL".
	Tier       string            `json:"tier"`
	Labels     map[string]string `json:"labels,omitempty"`
	FileShares []FileShareConfig `json:"fileShares,omitempty"`
	Networks   []NetworkConfig   `json:"networks,omitempty"`
	KmsKeyName string            `json:"kmsKeyName,omitzero"`
	Protocol   string            `json:"protocol,omitzero"`
}

func (in *Instance) clone() Instance {
	c := *in
	c.Labels = maps.Clone(in.Labels)
	c.FileShares = slices.Clone(in.FileShares)
	for i := range c.FileShares {
		opts := slices.Clone(c.FileShares[i].NfsExportOptions)
		for j := range opts {
			opts[j].IPRanges = slices.Clone(opts[j].IPRanges)
		}
		c.FileShares[i].NfsExportOptions = opts
	}
	c.Networks = slices.Clone(in.Networks)
	for i := range c.Networks {
		c.Networks[i].Modes = slices.Clone(c.Networks[i].Modes)
		c.Networks[i].IPAddresses = slices.Clone(c.Networks[i].IPAddresses)
	}
	return c
}

// wire encodes enums as numbers when the caller asks, as the client does with enum-encoding=int.
func (in *Instance) wire(intEnums bool) any {
	if !intEnums {
		return json.RawMessage(encoded(in))
	}
	return in.wireMap(true)
}

func (in *Instance) wireMap(intEnums bool) map[string]any {
	var out map[string]any
	if err := json.Unmarshal(encoded(in), &out); err != nil {
		panic("squall: encoding an instance: " + err.Error())
	}
	if intEnums {
		numberEnums(out)
	}
	return out
}

func encoded(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic("squall: encoding a resource: " + err.Error())
	}
	return b
}

type instance struct {
	Instance
	op *operation
}

var instanceIDPattern = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

func validInstanceID(id string) *apiError {
	if !instanceIDPattern.MatchString(id) {
		return invalid("Invalid instance_id %q: it must have 1 to 63 lowercase letters, digits and hyphens, start with a letter and end with a letter or digit.", id)
	}
	return nil
}

// check checks in as a create in project and location does, and fills its defaults; stored is as [checkNetwork] takes it.
func check(project, location string, in *Instance, stored bool) *apiError {
	if in.Tier == "" {
		return invalid("tier is required.")
	}
	rule, ok := tierRules[in.Tier]
	if !ok {
		return invalid("Invalid tier %q.", in.Tier)
	}
	if err := rule.checkLocation(in.Tier, location); err != nil {
		return err
	}
	if n := utf8.RuneCountInString(in.Description); n > maxDescription {
		return invalid("Invalid description: it has %d characters, more than %d.", n, maxDescription)
	}
	if err := checkLabels(in.Labels); err != nil {
		return err
	}
	in.Protocol = defaultTo(in.Protocol, "NFS_V3")
	if !slices.Contains(protocols[1:], in.Protocol) {
		return invalid("Invalid protocol %q.", in.Protocol)
	}
	flexible := in.Tier == "ZONAL" || in.Tier == "REGIONAL" || in.Tier == "ENTERPRISE"
	if in.Protocol != "NFS_V3" && !flexible {
		return invalid("Protocol %s needs a ZONAL, REGIONAL or ENTERPRISE instance, not %s.", in.Protocol, in.Tier)
	}
	if in.KmsKeyName != "" && rule.basic {
		return invalid("kms_key_name is not supported by a %s instance.", in.Tier)
	}
	if len(in.FileShares) != 1 {
		return invalid("An instance has exactly one file share, not %d.", len(in.FileShares))
	}
	if err := rule.checkShare(in.Tier, &in.FileShares[0]); err != nil {
		return err
	}
	if len(in.Networks) != 1 {
		return invalid("An instance has exactly one network, not %d.", len(in.Networks))
	}
	return rule.checkNetwork(&in.Networks[0], project, stored)
}

func instancePath(project, location, id string) string {
	return "projects/" + project + "/locations/" + location + "/instances/" + id
}

// lookup counts as a read of the change in progress, which may finish it.
func (s *Server) lookup(name string) (*instance, *apiError) {
	if inst, ok := s.instances[name]; ok {
		s.observe(inst.op)
	}
	inst, ok := s.instances[name]
	if !ok {
		return nil, notFound(name)
	}
	return inst, nil
}

// current finishes a change in progress first, as a new change on the instance does.
func (s *Server) current(name string) (*instance, *apiError) {
	if inst, ok := s.instances[name]; ok {
		s.finish(inst.op)
	}
	inst, ok := s.instances[name]
	if !ok {
		return nil, notFound(name)
	}
	return inst, nil
}

func (s *Server) change(inst *instance, parent, verb, state string, apply func() (*Instance, *apiError)) *operation {
	var op *operation
	complete := func() (*Instance, *apiError) {
		if inst.op == op {
			inst.op = nil
		}
		return apply()
	}
	op = s.startOperation(parent, verb, inst.Name, complete)
	if !op.done {
		inst.op, inst.State = op, state
	}
	return op
}

func (s *Server) createInstance(c *call, opFault *apiError) (any, *apiError) {
	project, location := c.PathValue("project"), c.PathValue("location")
	if location == "-" {
		return nil, invalid("Invalid parent %q: an instance is created in one location.", c.parent())
	}
	id := c.URL.Query().Get("instanceId")
	if id == "" {
		return nil, invalid("instance_id is required.")
	}
	if err := validInstanceID(id); err != nil {
		return nil, err
	}
	body, err := readBody(c.Request)
	if err != nil {
		return nil, err
	}
	var in instanceInput
	if err := decodeStrict(body, &in); err != nil {
		return nil, err
	}
	if field := in.unmodeled(); field != "" {
		return nil, invalid("squall: %s is not supported by the stand-in", field)
	}
	want := in.instance()
	if err := check(project, location, want, false); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	name := instancePath(project, location, id)
	if _, ok := s.instances[name]; ok {
		return nil, alreadyExists(name)
	}
	want.Name, want.State, want.CreateTime = name, StateCreating, s.now().UTC()
	if len(want.Labels) == 0 {
		want.Labels = nil
	}
	inst := &instance{Instance: want.clone()}
	apply := func() (*Instance, *apiError) {
		inst.State = StateReady
		for i := range inst.Networks {
			inst.Networks[i].IPAddresses = addresses(inst.Networks[i].ReservedIPRange)
		}
		return new(inst.clone()), nil
	}
	if opFault != nil {
		apply = func() (*Instance, *apiError) {
			inst.State, inst.StatusMessage = StateError, opFault.Message
			return nil, opFault
		}
	} else if failure := s.connect(project, &inst.Instance); failure != nil {
		apply = func() (*Instance, *apiError) {
			s.release(inst)
			return nil, failure
		}
	}
	s.instances[name] = inst
	return s.change(inst, c.parent(), "create", StateCreating, apply).wire(c.intEnums), nil
}

func (s *Server) getInstance(c *call, _ *apiError) (any, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, err := s.lookup(c.resource)
	if err != nil {
		return nil, err
	}
	return inst.wire(c.intEnums), nil
}

func (s *Server) listInstances(c *call, _ *apiError) (any, *apiError) {
	q := c.URL.Query()
	if f := q.Get("filter"); strings.TrimSpace(f) != "" {
		return nil, invalid("squall: filter %q is not supported; list without one and match the instances yourself", f)
	}
	desc := false
	switch strings.Join(strings.Fields(q.Get("orderBy")), " ") {
	case "", "name", "name asc":
	case "name desc":
		desc = true
	default:
		return nil, invalid("Invalid order_by %q: it must be name or name desc.", q.Get("orderBy"))
	}
	prefix := c.parent() + "/instances/"
	if c.PathValue("location") == "-" {
		prefix = "projects/" + c.PathValue("project") + "/locations/"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	names := slices.Sorted(maps.Keys(s.instances))
	if desc {
		slices.Reverse(names)
	}
	names = slices.DeleteFunc(names, func(name string) bool { return !strings.HasPrefix(name, prefix) })
	page, next, err := pageOf(c, names, func(name string) string { return name }, desc)
	if err != nil {
		return nil, err
	}
	out := struct {
		Instances     []any  `json:"instances,omitzero"`
		NextPageToken string `json:"nextPageToken,omitzero"`
	}{NextPageToken: next}
	// Only returned instances count as read, and a read that finishes a delete drops one.
	for _, name := range page {
		if inst, err := s.lookup(name); err == nil {
			out.Instances = append(out.Instances, inst.wire(c.intEnums))
		}
	}
	return out, nil
}

func (s *Server) deleteInstance(c *call, opFault *apiError) (any, *apiError) {
	if v := c.URL.Query().Get("force"); v != "" && v != "true" && v != "false" {
		return nil, invalid("Invalid value for force: %q", v)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, err := s.current(c.resource)
	if err != nil {
		return nil, err
	}
	prior := inst.State
	op := s.change(inst, c.parent(), "delete", StateDeleting, func() (*Instance, *apiError) {
		if opFault != nil {
			inst.State = prior
			return nil, opFault
		}
		s.release(inst)
		return nil, nil
	})
	return op.wire(c.intEnums), nil
}

// Instances returns every instance the server holds, ordered by name.
func (s *Server) Instances() []Instance {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Instance, 0, len(s.instances))
	for _, name := range slices.Sorted(maps.Keys(s.instances)) {
		out = append(out, s.instances[name].clone())
	}
	return out
}

// LookupInstance returns the instance id in project and location.
func (s *Server) LookupInstance(project, location, id string) (Instance, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, ok := s.instances[instancePath(project, location, id)]
	if !ok {
		return Instance{}, false
	}
	return inst.clone(), true
}

// PutInstance stores in as if created, checked as a create is, with its
// State (READY by default) and the fields the server fills. A network's
// reservedIpRange, if set, is the CIDR block the instance holds, whatever its
// connect mode; without one the instance takes a free block. It neither looks
// networks up nor peers them in the servers [WithCompute] and
// [WithServiceNetworking] name.
func (s *Server) PutInstance(project, location, id string, in Instance) (Instance, error) {
	if err := validInstanceID(id); err != nil {
		return Instance{}, errors.New(err.Message)
	}
	in = in.clone()
	if err := check(project, location, &in, true); err != nil {
		return Instance{}, errors.New(err.Message)
	}
	if in.State == "" {
		in.State = StateReady
	}
	if in.State == stateUnspecified || !slices.Contains(states, in.State) {
		return Instance{}, fmt.Errorf("squall: unknown instance state %q", in.State)
	}
	if len(in.Labels) == 0 {
		in.Labels = nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	in.Name = instancePath(project, location, id)
	if old, ok := s.instances[in.Name]; ok {
		s.finish(old.op)
	}
	nc := &in.Networks[0]
	n, _ := parseNetwork(project, nc.Network)
	pools := []netip.Prefix{defaultPool}
	if nc.ReservedIPRange != "" {
		pools = []netip.Prefix{netip.MustParsePrefix(nc.ReservedIPRange)}
	}
	block, ok := allocate(pools, tierRules[in.Tier].bits, s.blocksOn(n, in.Name))
	if !ok {
		return Instance{}, fmt.Errorf("squall: the instance's block of addresses overlaps another's, or none is free, on network %s", n.path())
	}
	if old, ok := s.instances[in.Name]; ok {
		s.release(old)
	}
	if in.CreateTime.IsZero() {
		in.CreateTime = s.now().UTC()
	}
	nc.ReservedIPRange = block.String()
	if in.State != StateCreating && len(nc.IPAddresses) == 0 {
		nc.IPAddresses = addresses(nc.ReservedIPRange)
	}
	s.instances[in.Name] = &instance{Instance: in}
	return in.clone(), nil
}
