package arm

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
)

var peKind = &kind{
	typ: "Microsoft.Network/privateEndpoints", plural: "privateEndpoints", typeName: "PrivateEndpoint",
	top: []string{"extendedLocation"},
	props: []string{
		"applicationSecurityGroups", "customDnsConfigs", "customNetworkInterfaceName", "ipConfigurations", "ipVersionType",
		"manualPrivateLinkServiceConnections", "privateLinkServiceConnections", "subnet",
	},
	readOnly: []string{"networkInterfaces", "provisioningState", "resourceGuid"},
	located:  true, etag: weakETag, opName: "PrivateEndpoint",
}

// peState is what a private endpoint holds beyond its body.
type peState struct {
	// nic is the ID of the network interface Azure made for it.
	nic string
}

// privateLinkGroups are the group IDs, the sub-resources a private endpoint
// connects to, that the types the server holds offer through Private Link.
var privateLinkGroups = map[*kind][]string{
	accountKind: {
		"blob", "blob_secondary", "dfs", "dfs_secondary", "file", "queue", "queue_secondary", "table", "table_secondary", "web", "web_secondary",
	},
	cognitiveAccountKind: {"account"},
	searchKind:           {"searchService"},
	vaultKind:            {"vault"},
	workspaceKind:        {"amlworkspace"},
}

// linkTarget returns the resource a private link service connection names
// and its group IDs.
func linkTarget(conn map[string]any) (string, []any) {
	props, _ := conn["properties"].(map[string]any)
	groups, _ := props["groupIds"].([]any)
	return str(props, "privateLinkServiceId"), groups
}

// checkConnection checks that the private link service connection conn of
// the endpoint pe names a resource the server holds, of a type that offers
// Private Link, and one group ID that type offers. The caller holds s.mu.
func (s *Server) checkConnection(pe *resource, conn map[string]any) *apiError {
	target, groups := linkTarget(conn)
	if target == "" {
		return badRequest("Private link service connection %s of private endpoint %s must reference a private link service.", str(conn, "name"), pe.id)
	}
	res := s.settled(target)
	if res == nil {
		return invalidReference(target, pe.id)
	}
	offered, ok := privateLinkGroups[res.kind]
	if !ok {
		types := make([]string, 0, len(privateLinkGroups))
		for k := range privateLinkGroups {
			types = append(types, k.typ)
		}
		slices.Sort(types)
		return newError(http.StatusBadRequest, "InvalidPrivateLinkServiceIdType",
			"Private link service Id %s has an invalid resource type. Permitted type(s): %s.", target, strings.Join(types, ", "))
	}
	if len(groups) != 1 || !slices.ContainsFunc(offered, func(g string) bool { v, _ := groups[0].(string); return strings.EqualFold(g, v) }) {
		return newError(http.StatusBadRequest, "PrivateEndpointBadRequest",
			"Call to %s failed. Error message: The group ids %s are not valid. A private endpoint takes one of: %s.",
			res.kind.typ, encode(groups), strings.Join(offered, ", "))
	}
	return nil
}

// sameTarget reports whether two private link service connections name the
// same resource and group IDs.
func sameTarget(a, b map[string]any) bool {
	at, ag := linkTarget(a)
	bt, bg := linkTarget(b)
	return key(at) == key(bt) && strings.EqualFold(string(encode(ag)), string(encode(bg)))
}

// connections returns the private link service connections of the endpoint
// res, automatic and manual.
func connections(res *resource) []map[string]any {
	auto, _ := objects(res.props, "privateLinkServiceConnections")
	manual, _ := objects(res.props, "manualPrivateLinkServiceConnections")
	return slices.Concat(auto, manual)
}

// preparePE validates p as the new body of the private endpoint res, and
// returns how to apply it. A new one gets a network interface in its subnet,
// named customNetworkInterfaceName or as Azure names it, without the
// endpoint's tags, as Azure makes it. The caller holds s.mu.
func (s *Server) preparePE(res *resource, p *parsed) (func(), *apiError) {
	subnet := refID(p.props, "subnet")
	if subnet == "" {
		return nil, badRequest("Private endpoint %s must reference a subnet.", res.id)
	}
	auto, err := objects(p.props, "privateLinkServiceConnections")
	if err != nil {
		return nil, err
	}
	manual, err := objects(p.props, "manualPrivateLinkServiceConnections")
	if err != nil {
		return nil, err
	}
	conns := slices.Concat(auto, manual)
	if len(conns) != 1 {
		return nil, unsupported("a private endpoint needs exactly one private link service connection")
	}
	if res.pe == nil || !slices.ContainsFunc(connections(res), func(old map[string]any) bool { return sameTarget(old, conns[0]) }) {
		if err := s.checkConnection(res, conns[0]); err != nil {
			return nil, err
		}
	}
	if res.pe != nil {
		if key(subnet) != key(res.pe.subnet(s)) {
			return nil, changeNotAllowed("subnet")
		}
		return func() { s.update(res, p) }, nil
	}
	nicName := str(p.props, "customNetworkInterfaceName")
	if nicName == "" {
		nicName = res.name + ".nic." + res.guid
	}
	nicID := res.id[:strings.LastIndex(res.id, "/providers/")] + "/providers/" + nicKind.typ + "/" + nicName
	if s.resources[key(nicID)] != nil {
		return nil, unsupported("network interface %s already exists", nicID)
	}
	if err := s.checkFree([]string{subnet}, 0, ""); err != nil {
		return nil, err
	}
	return func() {
		nic := &resource{
			kind: nicKind, id: nicID, name: nicName, sub: res.sub, group: res.group, loc: res.loc,
			top: map[string]any{}, props: map[string]any{},
			state: stateSucceeded, created: s.now(), guid: s.newUUID(),
		}
		nic.modified = nic.created
		s.touch(nic)
		ic := &ipConfig{name: "privateEndpointIpConfig." + s.newUUID(), subnet: subnet, primary: true, props: map[string]any{}}
		ic.address = s.allocPrivate(subnet, nicID+"/ipConfigurations/"+ic.name)
		nic.nic = &nicState{configs: []*ipConfig{ic}, pe: res.id}
		s.resources[key(nicID)] = nic
		res.pe = &peState{nic: nicID}
		s.update(res, p)
	}, nil
}

// subnet returns the subnet of the endpoint's network interface. The caller holds s.mu.
func (pe *peState) subnet(s *Server) string {
	if nic := s.resources[key(pe.nic)]; nic != nil && nic.nic != nil && len(nic.nic.configs) > 0 {
		return nic.nic.configs[0].subnet
	}
	return ""
}

var disconnected = map[string]any{"status": "Disconnected", "description": "Connection has been disconnected", "actionsRequired": "None"}

// renderPE adds what Azure reports for a private endpoint: its network
// interface, and its connection approved when automatic, pending when manual
// and disconnected once its target is gone. The caller holds s.mu.
func (s *Server) renderPE(res *resource, props map[string]any) {
	if res.pe != nil {
		props["networkInterfaces"] = []any{ref(res.pe.nic)}
	}
	for member, state := range map[string]map[string]any{
		"privateLinkServiceConnections":       {"status": "Approved", "description": "Auto-Approved", "actionsRequired": "None"},
		"manualPrivateLinkServiceConnections": {"status": "Pending", "description": "Awaiting approval", "actionsRequired": "None"},
	} {
		conns, _ := objects(res.props, member)
		if conns == nil {
			continue
		}
		out := make([]any, 0, len(conns))
		for _, conn := range conns {
			c := maps.Clone(conn)
			cp, _ := conn["properties"].(map[string]any)
			cp = maps.Clone(cp)
			if cp == nil {
				cp = map[string]any{}
			}
			cp["privateLinkServiceConnectionState"] = state
			if target, _ := linkTarget(conn); s.resources[key(target)] == nil {
				cp["privateLinkServiceConnectionState"] = disconnected
			}
			cp["provisioningState"] = res.state
			c["id"], c["etag"], c["type"] = res.id+"/"+member+"/"+str(conn, "name"), res.etag, peKind.typ+"/"+member
			c["properties"] = cp
			out = append(out, c)
		}
		props[member] = out
	}
	if _, ok := props["customDnsConfigs"]; !ok {
		props["customDnsConfigs"] = []any{}
	}
}

// approvalAction stands for the action that approves a private endpoint's
// connection to the resource an ID names, which depends on the resource's type.
const approvalAction = "private endpoint connection approval"

// connectionApproval returns the privateEndpointConnectionsApproval action on
// the resource id names, such as
// Microsoft.Storage/storageAccounts/privateEndpointConnectionsApproval/action.
func connectionApproval(id string) string {
	_, rest, ok := strings.Cut(strings.ToLower(id), "/providers/")
	if !ok {
		return ""
	}
	// The original spelling of the namespace and types, for the message.
	rest = id[len(id)-len(rest):]
	parts := strings.Split(rest, "/")
	typ := []string{parts[0]}
	for i := 1; i < len(parts); i += 2 {
		typ = append(typ, parts[i])
	}
	return strings.Join(typ, "/") + "/privateEndpointConnectionsApproval/action"
}

// patchTags replaces the tags of the network resource of kind k, as the
// network resource providers' UpdateTags does.
func (s *Server) patchTags(k *kind) handler {
	return func(c *call) (*reply, *apiError) {
		body, err := readObject(c.r)
		if err != nil {
			return nil, err
		}
		if err := checkMembers(body, "TagsObject", "", "tags"); err != nil {
			return nil, err
		}
		tags, err := tagsOf(body)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := s.writableGroup(c); err != nil {
			return nil, err
		}
		res, err := s.claim(resourceID(c, k.typ, c.val("name")), "")
		if err != nil {
			return nil, err
		}
		if res == nil || res.kind != k {
			return nil, resourceNotFound(k.typ, c.val("name"), c.val("rg"))
		}
		res.tags = tags
		s.touch(res)
		res.modified = s.now()
		return &reply{status: http.StatusOK, body: encode(s.renderNetwork(res))}, nil
	}
}

// PrivateEndpoint is a snapshot of a private endpoint.
type PrivateEndpoint struct {
	ID string
	// NetworkInterface is the ID of the network interface Azure made for it,
	// and PrivateIPAddress its address in Subnet.
	NetworkInterface string
	Subnet           string
	PrivateIPAddress string
	// Target is the ID of the resource its connection is to, and GroupID the
	// sub-resource it connects to, such as file.
	Target, GroupID string
	// Status is its connection's: Approved, Pending, or Disconnected once its
	// target is gone.
	Status string
	Tags   map[string]string
}

// PrivateEndpoints returns the private endpoints the server holds, ordered by ID.
func (s *Server) PrivateEndpoints() []PrivateEndpoint {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []PrivateEndpoint
	for _, res := range s.resources {
		if res.pe == nil {
			continue
		}
		e := PrivateEndpoint{ID: res.id, NetworkInterface: res.pe.nic, Tags: maps.Clone(res.tags), Status: "Approved"}
		if nic := s.resources[key(res.pe.nic)]; nic != nil && nic.nic != nil && len(nic.nic.configs) > 0 {
			e.Subnet, e.PrivateIPAddress = nic.nic.configs[0].subnet, nic.nic.configs[0].address.String()
		}
		if manual, _ := objects(res.props, "manualPrivateLinkServiceConnections"); len(manual) > 0 {
			e.Status = "Pending"
		}
		if conns := connections(res); len(conns) > 0 {
			target, groups := linkTarget(conns[0])
			e.Target = target
			if len(groups) > 0 {
				e.GroupID = fmt.Sprint(groups[0])
			}
			if s.resources[key(target)] == nil {
				e.Status = "Disconnected"
			}
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b PrivateEndpoint) int { return cmp.Compare(a.ID, b.ID) })
	return out
}
