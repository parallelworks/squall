package compute

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	osapi "github.com/parallelworks/squall/internal/openstack"
	"github.com/parallelworks/squall/openstack/network"
)

const (
	timeLayout     = "2006-01-02T15:04:05Z"
	launchedLayout = "2006-01-02T15:04:05.000000"
	maxUserData    = 65535
	zone           = "nova"
	host           = "squall-compute-1"
)

// Instance is a server: a virtual machine the stand-in holds.
type Instance struct {
	ID        string
	Name      string
	ProjectID string
	UserID    string
	// Status is BUILD, ACTIVE, SHUTOFF or ERROR.
	Status  string
	VMState string
	// TaskState is the change in progress, such as deleting, or "".
	TaskState  string
	PowerState int
	FlavorID   string
	ImageID    string
	// Ports are the IDs of the server's ports on a network stand-in.
	Ports       []string
	UserData    []byte
	Metadata    map[string]string
	Tags        []string
	Description string
	AccessIPv4  string
	AccessIPv6  string
	ConfigDrive bool
	AdminPass   string
	// Fault is why a server is in ERROR, or nil.
	Fault      *Fault
	Created    time.Time
	Updated    time.Time
	LaunchedAt time.Time
}

// Fault is why a server ended in ERROR.
type Fault struct {
	Code    int
	Message string
	Created time.Time
}

type instance struct {
	Instance
	// made are the ports the server made, which deleting it deletes.
	made []string
	// fake are the addresses a server holds when there is no network
	// stand-in.
	fake []fakeAddress
	// hasDescription says whether a description was set, which Nova shows
	// as a string rather than null.
	hasDescription bool
	pending        *change
}

type fakeAddress struct {
	network string
	addr    netip.Addr
	mac     string
}

// change is a change in progress, finished by apply.
type change struct {
	left  int
	apply func()
}

func (i *instance) clone() Instance {
	out := i.Instance
	out.Ports = slices.Clone(i.Ports)
	out.UserData = slices.Clone(i.UserData)
	out.Metadata = maps.Clone(i.Metadata)
	out.Tags = slices.Clone(i.Tags)
	if i.Fault != nil {
		out.Fault = new(*i.Fault)
	}
	return out
}

// begin starts a change that apply finishes, now or after the reads
// WithSettleAfter sets. The caller holds s.mu.
func (s *Server) begin(inst *instance, apply func()) {
	if s.settleAfter == 0 {
		inst.pending = nil
		apply()
		return
	}
	inst.pending = &change{left: s.settleAfter, apply: apply}
}

// observe counts a read of inst, finishing its change once it has been read
// in progress enough times, and reports whether inst still exists. The
// caller holds s.mu.
func (s *Server) observe(inst *instance) bool {
	if p := inst.pending; p != nil && s.settleAfter > 0 {
		if p.left > 0 {
			p.left--
		} else {
			inst.pending = nil
			p.apply()
		}
	}
	_, ok := s.instances[inst.ID]
	return ok
}

// Settle finishes every change in progress.
func (s *Server) Settle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range slices.Sorted(maps.Keys(s.instances)) {
		if inst, ok := s.instances[id]; ok && inst.pending != nil {
			p := inst.pending
			inst.pending = nil
			p.apply()
		}
	}
}

// Instances returns every server, oldest first, as a get would show it now.
func (s *Server) Instances() []Instance {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Instance, 0, len(s.instances))
	for _, id := range slices.Sorted(maps.Keys(s.instances)) {
		out = append(out, s.instances[id].clone())
	}
	return out
}

type networkRequest struct {
	uuid, port string
	fixedIP    netip.Addr
}

type createRequest struct {
	name, imageRef, flavorRef string
	networks                  []networkRequest
	// networksGiven is false when the create named no networks.
	networksGiven  bool
	userData       []byte
	metadata       map[string]string
	tags           []string
	description    *string
	configDrive    bool
	adminPass      string
	accessIPv4     string
	accessIPv6     string
	attachNetworks bool
}

var unsupportedCreateFields = []string{
	"block_device_mapping", "block_device_mapping_v2", "personality", "return_reservation_id",
	"hostname", "trusted_image_certificates", "host", "hypervisor_hostname",
}

func quoted(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = "'" + n + "'"
	}
	return strings.Join(q, ", ")
}

func parseCreate(c *call) (createRequest, *apiError) {
	var req createRequest
	body, err := osapi.Object(c.r)
	if err != nil {
		return req, badRequest("%v", err)
	}
	if unknown := osapi.Unknown(body, "server", "os:scheduler_hints", "OS-SCH-HNT:scheduler_hints"); unknown != nil {
		return req, schemaError("root", "Additional properties are not allowed (%s was unexpected)", quoted(unknown))
	}
	if len(body) > 1 {
		return req, badRequest("squall: scheduler hints are not supported")
	}
	raw, ok := body["server"]
	if !ok {
		return req, schemaError("root", "'server' is a required property")
	}
	fields, err := osapi.Fields(raw)
	if err != nil {
		return req, schemaError("server", "%v", err)
	}
	allowed := []string{
		"name", "imageRef", "flavorRef", "networks", "user_data", "metadata", "security_groups", "availability_zone",
		"config_drive", "min_count", "max_count", "adminPass", "accessIPv4", "accessIPv6", "OS-DCF:diskConfig", "key_name",
		"block_device_mapping", "block_device_mapping_v2", "return_reservation_id",
	}
	for _, f := range []struct {
		name     string
		min, max int
	}{
		{"personality", 1, 56},
		{"description", 19, maxVersion},
		{"tags", 52, maxVersion},
		{"trusted_image_certificates", 63, maxVersion},
		{"host", 74, maxVersion},
		{"hypervisor_hostname", 74, maxVersion},
		{"hostname", 90, maxVersion},
	} {
		if c.minor >= f.min && c.minor <= f.max {
			allowed = append(allowed, f.name)
		}
	}
	if unknown := osapi.Unknown(fields, allowed...); unknown != nil {
		return req, schemaError("server", "Additional properties are not allowed (%s was unexpected)", quoted(unknown))
	}
	if _, ok := fields["key_name"]; ok {
		return req, badRequest("Invalid key_name provided.")
	}
	for _, name := range unsupportedCreateFields {
		if _, ok := fields[name]; ok {
			return req, badRequest("squall: %s is not supported", name)
		}
	}
	var in struct {
		Name             *string                 `json:"name"`
		ImageRef         *string                 `json:"imageRef"`
		FlavorRef        json.RawMessage         `json:"flavorRef"`
		Networks         json.RawMessage         `json:"networks"`
		UserData         *string                 `json:"user_data"`
		Metadata         map[string]string       `json:"metadata"`
		SecurityGroups   []struct{ Name string } `json:"security_groups"`
		AvailabilityZone *string                 `json:"availability_zone"`
		ConfigDrive      json.RawMessage         `json:"config_drive"`
		MinCount         json.RawMessage         `json:"min_count"`
		MaxCount         json.RawMessage         `json:"max_count"`
		AdminPass        *string                 `json:"adminPass"`
		AccessIPv4       *string                 `json:"accessIPv4"`
		AccessIPv6       *string                 `json:"accessIPv6"`
		DiskConfig       *string                 `json:"OS-DCF:diskConfig"`
		Description      *string                 `json:"description"`
		Tags             []string                `json:"tags"`
	}
	if err := osapi.Into(fields, &in); err != nil {
		return req, schemaError("server", "%v", err)
	}

	switch {
	case in.Name == nil:
		return req, schemaError("server", "'name' is a required property")
	case *in.Name == "" || len(*in.Name) > 255:
		return req, schemaError("name", "Value: %s. The name must be 1 to 255 characters long.", *in.Name)
	case strings.TrimSpace(*in.Name) != *in.Name:
		return req, schemaError("name", "Value: %s. The name must not begin or end with whitespace.", *in.Name)
	}
	req.name = *in.Name
	if in.FlavorRef == nil {
		return req, schemaError("server", "'flavorRef' is a required property")
	}
	if req.flavorRef = stringOrNumber(in.FlavorRef); req.flavorRef == "" {
		return req, schemaError("flavorRef", "Value: %s. It must be a non-empty string or an integer.", in.FlavorRef)
	}
	if in.ImageRef == nil || *in.ImageRef == "" {
		return req, badRequest("Block Device Mapping is Invalid: Boot sequence for the instance and image/block device mapping combination is not valid.")
	}
	req.imageRef = *in.ImageRef
	if err := parseNetworks(c, in.Networks, &req); err != nil {
		return req, err
	}
	if in.UserData != nil {
		if len(*in.UserData) > maxUserData {
			return req, badRequest("User data too large. User data must be no larger than %d bytes once base64 encoded. Your data is %d bytes", maxUserData, len(*in.UserData))
		}
		if req.userData, err = base64.StdEncoding.DecodeString(*in.UserData); err != nil {
			return req, badRequest("User data needs to be valid base 64.")
		}
	}
	if len(in.Metadata) > 128 {
		return req, forbidden("Quota exceeded for metadata_items: Requested %d, but already used 0 of 128 metadata_items", len(in.Metadata))
	}
	for k, v := range in.Metadata {
		if k == "" || len(k) > 255 || len(v) > 255 {
			return req, schemaError("metadata", "Value: %s. Keys must be 1 to 255 characters and values at most 255.", k)
		}
	}
	req.metadata = in.Metadata
	if len(in.Tags) > 50 {
		return req, schemaError("tags", "The number of tags exceeds the per-server limit 50")
	}
	for _, t := range in.Tags {
		if t == "" || len(t) > 60 || strings.ContainsAny(t, "/,") {
			return req, schemaError("tags", "Value: %s. Tags must be 1 to 60 characters with no '/' or ','.", t)
		}
	}
	req.tags = in.Tags
	for _, sg := range in.SecurityGroups {
		if sg.Name != "default" {
			return req, badRequest("Security group %s not found for project %s.", sg.Name, c.project)
		}
	}
	if az := in.AvailabilityZone; az != nil && *az != "" && *az != zone {
		return req, badRequest("The requested availability zone is not available")
	}
	if dc := in.DiskConfig; dc != nil && *dc != "AUTO" && *dc != "MANUAL" {
		return req, schemaError("OS-DCF:diskConfig", "Value: %s. It must be AUTO or MANUAL.", *dc)
	}
	if in.ConfigDrive != nil {
		var b bool
		var s string
		switch {
		case json.Unmarshal(in.ConfigDrive, &b) == nil:
			req.configDrive = b
		case json.Unmarshal(in.ConfigDrive, &s) == nil && (s == "" || strings.EqualFold(s, "true") || strings.EqualFold(s, "false")):
			req.configDrive = strings.EqualFold(s, "true")
		default:
			return req, schemaError("config_drive", "Value: %s. It must be a boolean.", in.ConfigDrive)
		}
	}
	for name, raw := range map[string]json.RawMessage{"min_count": in.MinCount, "max_count": in.MaxCount} {
		if raw == nil {
			continue
		}
		n, err := strconv.Atoi(stringOrNumber(raw))
		if err != nil || n < 1 {
			return req, schemaError(name, "Value: %s. It must be an integer of at least 1.", raw)
		}
		if n > 1 {
			return req, badRequest("squall: creating several servers at once is not supported")
		}
	}
	if in.Description != nil {
		if len(*in.Description) > 255 {
			return req, schemaError("description", "Value: %s. It must be at most 255 characters.", *in.Description)
		}
		req.description = in.Description
	}
	req.adminPass, req.accessIPv4, req.accessIPv6 = deref(in.AdminPass), deref(in.AccessIPv4), deref(in.AccessIPv6)
	return req, nil
}

func parseNetworks(c *call, raw json.RawMessage, req *createRequest) *apiError {
	if raw == nil {
		if c.minor >= 37 {
			return schemaError("server", "'networks' is a required property")
		}
		return nil
	}
	req.networksGiven = true
	var mode string
	if json.Unmarshal(raw, &mode) == nil {
		switch {
		case c.minor < 37:
			return schemaError("networks", "Value: %s. %s is not of type 'array'", mode, raw)
		case mode == "none":
			return nil
		case mode == "auto":
			return badRequest("squall: automatic network allocation is not supported")
		default:
			return schemaError("networks", "Value: %s. It must be auto, none or a list of networks.", mode)
		}
	}
	var list []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return schemaError("networks", "Value: %s. %v", raw, err)
	}
	for _, entry := range list {
		if unknown := osapi.Unknown(entry, "uuid", "port", "fixed_ip", "tag"); unknown != nil {
			return schemaError("networks", "Additional properties are not allowed (%s was unexpected)", quoted(unknown))
		}
		if _, ok := entry["tag"]; ok {
			return badRequest("squall: device tags are not supported")
		}
		var e struct {
			UUID    string `json:"uuid"`
			Port    string `json:"port"`
			FixedIP string `json:"fixed_ip"`
		}
		if err := osapi.Into(entry, &e); err != nil {
			return schemaError("networks", "%v", err)
		}
		n := networkRequest{uuid: e.UUID, port: e.Port}
		switch {
		case e.Port != "":
			if !isUUID(e.Port) {
				return schemaError("networks", "Value: %s. 'port' is not a 'uuid'", e.Port)
			}
			if e.FixedIP != "" {
				return badRequest("Specified Fixed IP '%s' cannot be used with port '%s': the two cannot be specified together.", e.FixedIP, e.Port)
			}
		case e.UUID == "":
			return badRequest("Bad network format: missing 'uuid'")
		case !isUUID(e.UUID):
			return badRequest("Bad networks format: network uuid is not in proper format (%s)", e.UUID)
		}
		if e.FixedIP != "" {
			ip, err := netip.ParseAddr(e.FixedIP)
			if err != nil {
				return badRequest("Invalid fixed IP address (%s)", e.FixedIP)
			}
			n.fixedIP = ip
		}
		req.networks = append(req.networks, n)
	}
	req.attachNetworks = len(req.networks) > 0
	return nil
}

func isUUID(s string) bool {
	h := strings.ReplaceAll(s, "-", "")
	_, err := hex.DecodeString(h)
	return err == nil && len(h) == 32
}

func stringOrNumber(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// lastSegment takes the ID from a reference that may be a URL ending in it.
func lastSegment(ref string) string {
	return path.Base(strings.TrimSuffix(ref, "/"))
}

func (s *Server) createServer(c *call) (int, any, *apiError) {
	req, err := parseCreate(c)
	if err != nil {
		return 0, nil, err
	}
	rules := []string{"os_compute_api:servers:create"}
	if req.attachNetworks {
		rules = append(rules, "os_compute_api:servers:create:attach_network")
	}
	if err := s.allowed(c, "servers", rules...); err != nil {
		return 0, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	flavor, ok := s.flavors[lastSegment(req.flavorRef)]
	if !ok {
		return 0, nil, badRequest("Flavor %s could not be found.", req.flavorRef)
	}
	image, ok := s.images[lastSegment(req.imageRef)]
	if !ok {
		return 0, nil, badRequest("Image %s could not be found.", req.imageRef)
	}
	if flavor.Disk > 0 && flavor.Disk < image.MinDisk {
		return 0, nil, badRequest("Flavor's disk is too small for requested image. Flavor disk is %d bytes, image is %d bytes.", flavor.Disk<<30, image.MinDisk<<30)
	}
	if flavor.RAM < image.MinRAM {
		return 0, nil, badRequest("Flavor's memory is too small for requested image.")
	}
	if err := s.resolveNetworks(c, &req); err != nil {
		return 0, nil, err
	}
	if err := s.checkQuota(c.project, flavor); err != nil {
		return 0, nil, err
	}

	now := s.now().UTC().Truncate(time.Second)
	id := s.newID(kindInstance)
	inst := &instance{
		ID: id, Name: req.name, ProjectID: c.project, UserID: c.user,
		Status: "BUILD", VMState: "building", TaskState: "spawning",
		FlavorID: flavor.ID, ImageID: image.ID, UserData: req.userData,
		Metadata: maps.Clone(req.metadata), Tags: slices.Clone(req.tags), Description: deref(req.description),
		AccessIPv4: req.accessIPv4, AccessIPv6: req.accessIPv6, ConfigDrive: req.configDrive,
		AdminPass: req.adminPass, Created: now, Updated: now, hasDescription: req.description != nil,
	}
	if inst.AdminPass == "" {
		sum := sha256.Sum256([]byte("adminPass\x00" + id))
		inst.AdminPass = base64.RawURLEncoding.EncodeToString(sum[:9])
	}
	s.instances[id] = inst
	fault := c.opFault
	if fault == nil {
		fault = s.attach(inst, req.networks)
	}
	s.begin(inst, func() {
		at := s.now().UTC()
		inst.TaskState, inst.Updated = "", at.Truncate(time.Second)
		if fault != nil {
			inst.Status, inst.VMState, inst.PowerState = "ERROR", "error", 0
			inst.Fault = &Fault{Code: fault.Status, Message: fault.Message, Created: at.Truncate(time.Second)}
			return
		}
		inst.Status, inst.VMState, inst.PowerState, inst.LaunchedAt = "ACTIVE", "active", 1, at
	})
	return http.StatusAccepted, map[string]any{"server": map[string]any{
		"id": id, "links": s.links(c.r, "servers", id), "OS-DCF:diskConfig": "MANUAL",
		"security_groups": []map[string]string{{"name": "default"}}, "adminPass": inst.AdminPass,
	}}, nil
}

// checkQuota fails a create of a server of flavor over project's quotas. The
// caller holds s.mu.
func (s *Server) checkQuota(project string, flavor Flavor) *apiError {
	used := map[string]int{}
	for _, inst := range s.instances {
		if inst.ProjectID == project {
			f := s.flavors[inst.FlavorID]
			used["instances"]++
			used["cores"] += f.VCPUs
			used["ram"] += f.RAM
		}
	}
	for _, q := range []struct {
		resource string
		want     int
	}{{"instances", 1}, {"cores", flavor.VCPUs}, {"ram", flavor.RAM}} {
		if limit := s.quotas[q.resource]; limit >= 0 && used[q.resource]+q.want > limit {
			return forbidden("Quota exceeded for %s: Requested %d, but already used %d of %d %s",
				q.resource, q.want, used[q.resource], limit, q.resource)
		}
	}
	return nil
}

// resolveNetworks checks the networks req names, or picks the project's only
// network when it names none, as Nova does before 2.37. The caller holds s.mu.
func (s *Server) resolveNetworks(c *call, req *createRequest) *apiError {
	if s.network == nil {
		return nil
	}
	if !req.networksGiven {
		var usable []string
		for _, n := range s.network.Networks() {
			if !n.External && (n.ProjectID == c.project || n.Shared) {
				usable = append(usable, n.ID)
			}
		}
		switch len(usable) {
		case 0:
		case 1:
			req.networks = []networkRequest{{uuid: usable[0]}}
		default:
			return conflict("Multiple possible networks found, use a Network ID to be more specific.")
		}
	}
	for _, n := range req.networks {
		err := s.network.CheckAttachment(network.Attachment{Project: c.project, NetworkID: n.uuid, PortID: n.port, FixedIP: n.fixedIP})
		switch {
		case err == nil:
		case errors.Is(err, network.ErrNetworkNotFound):
			return badRequest("Network %s could not be found.", n.uuid)
		case errors.Is(err, network.ErrNoSubnet):
			return badRequest("Network %s requires a subnet in order to boot instances on.", n.uuid)
		case errors.Is(err, network.ErrPortNotFound):
			return badRequest("Port %s could not be found.", n.port)
		case errors.Is(err, network.ErrPortInUse):
			return conflict("Port %s is still in use.", n.port)
		case errors.Is(err, network.ErrAddressInvalid):
			return badRequest("Fixed IP %s is not a valid ip address for network %s.", n.fixedIP, n.uuid)
		case errors.Is(err, network.ErrAddressInUse):
			return badRequest("Fixed IP address %s is already in use.", n.fixedIP)
		case errors.Is(err, network.ErrPortQuota):
			return forbidden("Maximum number of ports exceeded")
		default:
			return badRequest("%v", err)
		}
	}
	return nil
}

// attach makes or binds inst's ports, and returns the fault its build ends in
// when that fails. The caller holds s.mu.
func (s *Server) attach(inst *instance, nets []networkRequest) *apiError {
	if s.network == nil {
		for _, n := range nets {
			s.fakeAddrs++
			addr := n.fixedIP
			if !addr.IsValid() {
				addr = osapi.Addr4(10<<24 | s.fakeAddrs&(1<<24-1))
			}
			ref := n.uuid
			if ref == "" {
				ref = n.port
			}
			inst.fake = append(inst.fake, fakeAddress{ref, addr, osapi.MAC(s.fakeAddrs)})
		}
		return nil
	}
	for _, n := range nets {
		p, err := s.network.Attach(network.Attachment{
			Project: inst.ProjectID, NetworkID: n.uuid, PortID: n.port, FixedIP: n.fixedIP,
			DeviceID: inst.ID, DeviceOwner: "compute:" + zone,
		})
		if err != nil {
			s.detach(inst)
			return &apiError{Status: http.StatusInternalServerError, Message: fmt.Sprintf(
				"Build of instance %s aborted: Failed to allocate the network(s), not rescheduling.", inst.ID)}
		}
		inst.Ports = append(inst.Ports, p.ID)
		if n.port == "" {
			inst.made = append(inst.made, p.ID)
		}
	}
	return nil
}

// detach deletes the ports inst made and unbinds those it was given. The
// caller holds s.mu.
func (s *Server) detach(inst *instance) {
	for _, id := range inst.Ports {
		s.network.Detach(id, !slices.Contains(inst.made, id))
	}
	inst.Ports, inst.made = nil, nil
}

func (s *Server) links(r *http.Request, collection, id string) []osapi.Link {
	origin := osapi.Origin(r)
	return []osapi.Link{
		{Href: origin + "/v2.1/" + collection + "/" + id, Rel: "self"},
		{Href: origin + "/" + collection + "/" + id, Rel: "bookmark"},
	}
}

// lookup returns the server id of c's project after counting the read. The
// caller holds s.mu.
func (s *Server) lookup(c *call, id string) (*instance, *apiError) {
	inst, ok := s.instances[id]
	if !ok || inst.ProjectID != c.project || !s.observe(inst) {
		return nil, instanceNotFound(id)
	}
	return inst, nil
}

func (s *Server) getServer(c *call) (int, any, *apiError) {
	id := c.r.PathValue("id")
	if err := s.allowed(c, "servers/"+id, "os_compute_api:servers:show"); err != nil {
		return 0, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, err := s.lookup(c, id)
	if err != nil {
		return 0, nil, err
	}
	return http.StatusOK, map[string]any{"server": s.render(c, inst)}, nil
}

type address struct {
	Addr    string `json:"addr"`
	Version int    `json:"version"`
	Type    string `json:"OS-EXT-IPS:type"`
	MAC     string `json:"OS-EXT-IPS-MAC:mac_addr"`
}

// addresses returns inst's addresses by network name, as Nova shows them.
// The caller holds s.mu.
func (s *Server) addresses(inst *instance) map[string][]address {
	out := map[string][]address{}
	if inst.Status == "BUILD" {
		return out
	}
	for _, f := range inst.fake {
		out[f.network] = append(out[f.network], address{f.addr.String(), 4, "fixed", f.mac})
	}
	if s.network == nil || len(inst.Ports) == 0 {
		return out
	}
	ports, fips := s.network.DevicePorts(inst.ID)
	for _, p := range ports {
		label := p.NetworkID
		if n, ok := s.network.LookupNetwork(p.NetworkID); ok && n.Name != "" {
			label = n.Name
		}
		for _, ip := range p.FixedIPs {
			out[label] = append(out[label], address{ip.IPAddress.String(), 4, "fixed", p.MACAddress})
			for _, f := range fips {
				if f.PortID == p.ID && f.FixedIPAddress == ip.IPAddress {
					out[label] = append(out[label], address{f.FloatingIPAddress.String(), 4, "floating", p.MACAddress})
				}
			}
		}
	}
	return out
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// render is inst as Nova shows it at c's microversion. The caller holds s.mu.
func (s *Server) render(c *call, inst *instance) map[string]any {
	flavor := s.flavors[inst.FlavorID]
	hostID := ""
	if inst.Status != "BUILD" {
		sum := sha256.Sum224([]byte(inst.ProjectID + host))
		hostID = hex.EncodeToString(sum[:])
	}
	var launched any
	if !inst.LaunchedAt.IsZero() {
		launched = inst.LaunchedAt.Format(launchedLayout)
	}
	configDrive := ""
	if inst.ConfigDrive {
		configDrive = "True"
	}
	out := map[string]any{
		"id": inst.ID, "name": inst.Name, "status": inst.Status, "tenant_id": inst.ProjectID, "user_id": inst.UserID,
		"metadata": nonNilMap(inst.Metadata), "hostId": hostID,
		"image":   map[string]any{"id": inst.ImageID, "links": s.links(c.r, "images", inst.ImageID)[1:]},
		"created": inst.Created.Format(timeLayout), "updated": inst.Updated.Format(timeLayout),
		"addresses": s.addresses(inst), "accessIPv4": inst.AccessIPv4, "accessIPv6": inst.AccessIPv6,
		"links": s.links(c.r, "servers", inst.ID), "OS-DCF:diskConfig": "MANUAL", "progress": 0,
		"OS-EXT-AZ:availability_zone": zone, "config_drive": configDrive, "key_name": nil,
		"OS-SRV-USG:launched_at": launched, "OS-SRV-USG:terminated_at": nil,
		"OS-EXT-STS:task_state": nullString(inst.TaskState), "OS-EXT-STS:vm_state": inst.VMState,
		"OS-EXT-STS:power_state": inst.PowerState, "os-extended-volumes:volumes_attached": []any{},
		"security_groups": []map[string]string{{"name": "default"}},
	}
	if inst.Fault != nil {
		out["fault"] = map[string]any{"code": inst.Fault.Code, "message": inst.Fault.Message, "created": inst.Fault.Created.Format(timeLayout)}
	}
	if c.minor >= 47 {
		out["flavor"] = map[string]any{
			"vcpus": flavor.VCPUs, "ram": flavor.RAM, "disk": flavor.Disk, "ephemeral": flavor.Ephemeral,
			"swap": flavor.Swap, "original_name": flavor.Name, "extra_specs": nonNilMap(flavor.ExtraSpecs),
		}
	} else {
		out["flavor"] = map[string]any{"id": flavor.ID, "links": s.links(c.r, "flavors", flavor.ID)[1:]}
	}
	if c.minor >= 9 {
		out["locked"] = false
	}
	if c.minor >= 19 {
		out["description"] = nil
		if inst.hasDescription {
			out["description"] = inst.Description
		}
	}
	if c.minor >= 26 {
		out["tags"] = nonNil(inst.Tags)
	}
	if c.minor >= 73 {
		out["locked_reason"] = nil
	}
	if c.minor >= 96 {
		out["pinned_availability_zone"] = nil
	}
	return out
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

var serverFilters = []string{
	"name", "ip", "status", "image", "flavor", "availability_zone", "tags", "tags-any", "not-tags", "not-tags-any",
	"limit", "marker",
}

func (s *Server) listServers(c *call) (int, any, *apiError) {
	detail := strings.HasSuffix(c.r.URL.Path, "/detail")
	rule, resource := "os_compute_api:servers:index", "servers"
	if detail {
		rule, resource = "os_compute_api:servers:detail", "servers/detail"
	}
	if err := s.allowed(c, resource, rule); err != nil {
		return 0, nil, err
	}
	q := c.r.URL.Query()
	for name := range q {
		if !slices.Contains(serverFilters, name) {
			return 0, nil, badRequest("squall: the %s parameter is not supported", name)
		}
	}
	page, perr := osapi.ParsePage(q, maxLimit)
	if perr != nil {
		return 0, nil, badRequest("%v", perr)
	}
	var name, ip *regexp.Regexp
	for p, re := range map[string]**regexp.Regexp{"name": &name, "ip": &ip} {
		if v := q.Get(p); v != "" {
			var err error
			if *re, err = regexp.Compile(v); err != nil {
				return 0, nil, badRequest("Invalid %s filter %q: %v", p, v, err)
			}
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	var listed []*instance
	for _, id := range slices.Backward(slices.Sorted(maps.Keys(s.instances))) {
		if inst := s.instances[id]; inst.ProjectID == c.project && s.observe(inst) {
			listed = append(listed, inst)
		}
	}
	listed = slices.DeleteFunc(listed, func(inst *instance) bool { return !s.matches(inst, q, name, ip) })
	if page.Marker != "" {
		if !s.issued(page.Marker) {
			return 0, nil, badRequest("Marker %s could not be found.", page.Marker)
		}
		if i := slices.IndexFunc(listed, func(inst *instance) bool { return inst.ID < page.Marker }); i >= 0 {
			listed = listed[i:]
		} else {
			listed = nil
		}
		page.Marker = ""
	}
	cut, full, _ := osapi.Cut(listed, func(i *instance) string { return i.ID }, page)
	servers := make([]map[string]any, 0, len(cut))
	for _, inst := range cut {
		if detail {
			servers = append(servers, s.render(c, inst))
		} else {
			servers = append(servers, map[string]any{"id": inst.ID, "name": inst.Name, "links": s.links(c.r, "servers", inst.ID)})
		}
	}
	body := map[string]any{"servers": servers}
	if full {
		body["servers_links"] = osapi.NextLink(c.r, cut[len(cut)-1].ID)
	}
	return http.StatusOK, body, nil
}

// issued reports whether id names a server s made, even one since deleted, as
// Nova takes such a marker. The caller holds s.mu.
func (s *Server) issued(id string) bool {
	n, err := strconv.ParseUint(id[strings.LastIndexByte(id, '-')+1:], 16, 64)
	return err == nil && n >= 1 && n <= s.nextID && id == osapi.UUID(service, kindInstance, n)
}

// matches reports whether inst passes the list filters in q. The caller holds
// s.mu.
func (s *Server) matches(inst *instance, q map[string][]string, name, ip *regexp.Regexp) bool {
	first := func(k string) string {
		if v := q[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	if name != nil && !name.MatchString(inst.Name) {
		return false
	}
	if v := q["status"]; len(v) > 0 && !slices.ContainsFunc(v, func(st string) bool { return strings.EqualFold(st, inst.Status) }) {
		return false
	}
	if v := first("image"); v != "" && lastSegment(v) != inst.ImageID {
		return false
	}
	if v := first("flavor"); v != "" && lastSegment(v) != inst.FlavorID {
		return false
	}
	if v := first("availability_zone"); v != "" && v != zone {
		return false
	}
	has := func(t string) bool { return slices.Contains(inst.Tags, t) }
	if v := first("tags"); v != "" && !all(strings.Split(v, ","), has) {
		return false
	}
	if v := first("tags-any"); v != "" && !slices.ContainsFunc(strings.Split(v, ","), has) {
		return false
	}
	if v := first("not-tags"); v != "" && all(strings.Split(v, ","), has) {
		return false
	}
	if v := first("not-tags-any"); v != "" && slices.ContainsFunc(strings.Split(v, ","), has) {
		return false
	}
	if ip != nil {
		found := false
		for _, addrs := range s.addresses(inst) {
			for _, a := range addrs {
				found = found || ip.MatchString(a.Addr)
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func all(items []string, pred func(string) bool) bool {
	for _, it := range items {
		if !pred(it) {
			return false
		}
	}
	return true
}

func (s *Server) deleteServer(c *call) (int, any, *apiError) {
	id := c.r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, ok := s.instances[id]
	if !ok || inst.ProjectID != c.project {
		return 0, nil, instanceNotFound(id)
	}
	if err := s.allowed(c, "servers/"+id, "os_compute_api:servers:delete"); err != nil {
		return 0, nil, err
	}
	if c.opFault != nil {
		s.fail(inst, c.opFault)
		return http.StatusNoContent, nil, nil
	}
	if inst.TaskState == "deleting" && inst.pending != nil {
		return http.StatusNoContent, nil, nil
	}
	inst.TaskState = "deleting"
	s.begin(inst, func() {
		if s.network != nil {
			s.detach(inst)
		}
		delete(s.instances, id)
	})
	return http.StatusNoContent, nil, nil
}

// fail puts inst in ERROR with err as its fault. The caller holds s.mu.
func (s *Server) fail(inst *instance, err *apiError) {
	now := s.now().UTC().Truncate(time.Second)
	inst.pending = nil
	inst.Status, inst.VMState, inst.TaskState, inst.PowerState, inst.Updated = "ERROR", "error", "", 0, now
	inst.Fault = &Fault{Code: err.Status, Message: err.Message, Created: now}
}

func (s *Server) startServer(c *call) (int, any, *apiError) {
	return s.power(c, "start", "os_compute_api:servers:start", "stopped", "powering-on", "ACTIVE", "active", 1)
}

func (s *Server) stopServer(c *call) (int, any, *apiError) {
	return s.power(c, "stop", "os_compute_api:servers:stop", "active", "powering-off", "SHUTOFF", "stopped", 4)
}

// power starts or stops a server in vm state from, through task, to status,
// vm state to and power state.
func (s *Server) power(c *call, action, rule, from, task, status, to string, power int) (int, any, *apiError) {
	id := c.r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, ok := s.instances[id]
	if !ok || inst.ProjectID != c.project {
		return 0, nil, instanceNotFound(id)
	}
	if err := s.allowed(c, "servers/"+id+"/action", rule); err != nil {
		return 0, nil, err
	}
	if inst.VMState != from {
		return 0, nil, conflict("Cannot '%s' instance %s while it is in vm_state %s", action, id, inst.VMState)
	}
	if inst.TaskState != "" {
		return 0, nil, conflict("Cannot '%s' instance %s while it is in task_state %s", action, id, inst.TaskState)
	}
	if c.opFault != nil {
		return http.StatusAccepted, nil, nil
	}
	inst.TaskState = task
	s.begin(inst, func() {
		inst.Status, inst.VMState, inst.TaskState, inst.PowerState = status, to, "", power
		inst.Updated = s.now().UTC().Truncate(time.Second)
	})
	return http.StatusAccepted, nil, nil
}
