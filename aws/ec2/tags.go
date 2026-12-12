package ec2

import (
	"maps"
	"slices"
	"strings"
)

// tagsOf returns where the resource with id keeps its tags. The caller holds s.mu.
func (rs *regionState) tagsOf(id string) (*map[string]string, *apiError) {
	prefix, _, _ := strings.Cut(id, "-")
	if strings.HasPrefix(id, "tgw-attach-") {
		prefix = "tgw-attach"
	}
	switch prefix {
	case "vpc":
		return tagsIn(rs.vpcs, id, vpcNotFound, func(v *VPC) *map[string]string { return &v.Tags })
	case "subnet":
		return tagsIn(rs.subnets, id, subnetNotFound, func(v *Subnet) *map[string]string { return &v.Tags })
	case "igw":
		return tagsIn(rs.internetGateways, id, internetGatewayNotFound, func(v *InternetGateway) *map[string]string { return &v.Tags })
	case "nat":
		return tagsIn(rs.natGateways, id, natGatewayNotFound, func(v *NATGateway) *map[string]string { return &v.Tags })
	case "rtb":
		return tagsIn(rs.routeTables, id, routeTableNotFound, func(v *RouteTable) *map[string]string { return &v.Tags })
	case "sg":
		return tagsIn(rs.securityGroups, id, securityGroupNotFound, func(v *SecurityGroup) *map[string]string { return &v.Tags })
	case "dopt":
		return tagsIn(rs.dhcpOptions, id, dhcpOptionsNotFound, func(v *DHCPOptions) *map[string]string { return &v.Tags })
	case "tgw":
		return tagsIn(rs.transitGateways, id, transitGatewayNotFound, func(v *TransitGateway) *map[string]string { return &v.Tags })
	case "tgw-attach":
		return tagsIn(rs.transitGatewayAttachments, id, attachmentNotFound, func(v *TransitGatewayAttachment) *map[string]string { return &v.Tags })
	case "i":
		inst, err := rs.instance(id)
		if err != nil {
			return nil, err
		}
		return &inst.Tags, nil
	case "vol":
		vol, err := rs.volume(id)
		if err != nil {
			return nil, err
		}
		return &vol.Tags, nil
	case "snap":
		snap, err := rs.snapshot(id)
		if err != nil {
			return nil, err
		}
		return &snap.Tags, nil
	case "ami":
		img, err := rs.image(id)
		if err != nil {
			return nil, err
		}
		return &img.Tags, nil
	case "pg":
		pg, err := rs.placementGroup("", id)
		if err != nil {
			return nil, err
		}
		return &pg.Tags, nil
	case "eni":
		ni, ok := rs.interfaces[id]
		if !ok {
			return nil, interfaceNotFound(id)
		}
		return &ni.Tags, nil
	case "eipalloc":
		a, ok := rs.addresses[id]
		if !ok {
			return nil, allocationNotFound(id)
		}
		return &a.Tags, nil
	}
	return nil, clientError("InvalidID", "The ID '%s' is not valid", id)
}

func tagsIn[V any](held map[string]V, id string, notFound func(string) *apiError, tags func(V) *map[string]string) (*map[string]string, *apiError) {
	v, ok := held[id]
	if !ok {
		return nil, notFound(id)
	}
	return tags(v), nil
}

func (s *Server) createTags(c *call) (response, *apiError) {
	ids := c.p.list("ResourceId")
	if len(ids) == 0 {
		return nil, missing("ResourceId")
	}
	tags := map[string]string{}
	for _, n := range c.p.indexes("Tag") {
		tags[c.p.get("Tag."+n+".Key")] = c.p.get("Tag." + n + ".Value")
	}
	if len(tags) == 0 {
		return nil, missing("Tag")
	}
	if err := validateTags(tags); err != nil {
		return nil, err
	}
	if err := c.p.done(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.retag(c.region, ids, func(have map[string]string) map[string]string {
		out := maps.Clone(have)
		if out == nil {
			out = map[string]string{}
		}
		maps.Copy(out, tags)
		return out
	})
}

func (s *Server) deleteTags(c *call) (response, *apiError) {
	ids := c.p.list("ResourceId")
	if len(ids) == 0 {
		return nil, missing("ResourceId")
	}
	type match struct {
		value   string
		byValue bool
	}
	remove := map[string]match{}
	for _, n := range c.p.indexes("Tag") {
		key := "Tag." + n
		k := c.p.get(key + ".Key")
		if reserved(k) {
			return nil, reservedTagKey()
		}
		remove[k] = match{c.p.get(key + ".Value"), c.p.values.Has(key + ".Value")}
	}
	if err := c.p.done(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.retag(c.region, ids, func(have map[string]string) map[string]string {
		out := maps.Clone(have)
		if len(remove) == 0 {
			maps.DeleteFunc(out, func(k, _ string) bool { return !reserved(k) })
			return out
		}
		for k, m := range remove {
			if v, ok := out[k]; ok && (!m.byValue || v == m.value) {
				delete(out, k)
			}
		}
		return out
	})
}

// retag replaces the tags of every resource with ids with what change makes
// of them, changing none unless all exist and stay within the tag limit. The
// caller holds s.mu.
func (s *Server) retag(region string, ids []string, change func(map[string]string) map[string]string) (response, *apiError) {
	rs := s.lookupRegion(region)
	targets := make([]*map[string]string, 0, len(ids))
	changed := make([]map[string]string, 0, len(ids))
	for _, id := range ids {
		tags, err := rs.tagsOf(id)
		if err != nil {
			return nil, err
		}
		next := change(*tags)
		if err := validateTags(userTags(next)); err != nil {
			return nil, err
		}
		targets, changed = append(targets, tags), append(changed, next)
	}
	for i, tags := range targets {
		*tags = changed[i]
	}
	return &returnResponse{Return: true}, nil
}

// taggedResource is a resource that takes tags, with its type as
// DescribeTags names it.
type taggedResource struct {
	id, resourceType string
	tags             map[string]string
}

// taggedResources returns every resource in the region that takes tags. A
// deleted volume no longer does. The caller holds s.mu.
func (rs *regionState) taggedResources() []taggedResource {
	var out []taggedResource
	add := func(resourceType, id string, tags map[string]string) {
		out = append(out, taggedResource{id, resourceType, tags})
	}
	for id, v := range rs.instances {
		add("instance", id, v.Tags)
	}
	for id, v := range rs.volumes {
		if v.State != stateDeleted {
			add("volume", id, v.Tags)
		}
	}
	for id, v := range rs.snapshots {
		add("snapshot", id, v.Tags)
	}
	for id, v := range rs.images {
		add("image", id, v.Tags)
	}
	for _, v := range rs.placementGroups {
		if v.State != stateDeleted {
			add("placement-group", v.GroupID, v.Tags)
		}
	}
	for id, v := range rs.interfaces {
		add("network-interface", id, v.Tags)
	}
	for id, v := range rs.addresses {
		add("elastic-ip", id, v.Tags)
	}
	for id, v := range rs.vpcs {
		add("vpc", id, v.Tags)
	}
	for id, v := range rs.subnets {
		add("subnet", id, v.Tags)
	}
	for id, v := range rs.internetGateways {
		add("internet-gateway", id, v.Tags)
	}
	for id, v := range rs.natGateways {
		add("natgateway", id, v.Tags)
	}
	for id, v := range rs.routeTables {
		add("route-table", id, v.Tags)
	}
	for id, v := range rs.securityGroups {
		add("security-group", id, v.Tags)
	}
	for id, v := range rs.dhcpOptions {
		add("dhcp-options", id, v.Tags)
	}
	for id, v := range rs.transitGateways {
		add("transit-gateway", id, v.Tags)
	}
	for id, v := range rs.transitGatewayAttachments {
		add("transit-gateway-attachment", id, v.Tags)
	}
	return out
}

type tagDescriptionXML struct {
	ResourceID   string `xml:"resourceId"`
	ResourceType string `xml:"resourceType"`
	Key          string `xml:"key"`
	Value        string `xml:"value"`
}

// token orders tag descriptions and is the NextToken that continues after one.
func (d tagDescriptionXML) token() string { return d.ResourceID + "/" + d.Key }

// tagDescriptionFields returns the values of DescribeTags filters for r's tag
// key. A tag:<key> filter matches every tag of a resource that has that tag.
func tagDescriptionFields(r taggedResource, key string) func(string) ([]string, bool) {
	return func(name string) ([]string, bool) {
		switch name {
		case "key":
			return []string{key}, true
		case "value":
			return []string{r.tags[key]}, true
		case "resource-id":
			return []string{r.id}, true
		case "resource-type":
			return []string{r.resourceType}, true
		}
		if k, ok := strings.CutPrefix(name, "tag:"); ok {
			if v, ok := r.tags[k]; ok {
				return []string{v}, true
			}
			return nil, true
		}
		return nil, false
	}
}

type describeTagsResponse struct {
	meta
	Tags      []tagDescriptionXML `xml:"tagSet>item"`
	NextToken string              `xml:"nextToken,omitempty"`
}

func (s *Server) describeTags(c *call) (response, *apiError) {
	filters, err := c.p.filters(tagDescriptionFields(taggedResource{}, ""))
	if err != nil {
		return nil, err
	}
	limit, after, err := c.p.page("Tags", false, maxResults, "")
	if err != nil {
		return nil, err
	}
	if err := c.p.done(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var matched []tagDescriptionXML
	for _, r := range s.lookupRegion(c.region).taggedResources() {
		for k, v := range r.tags {
			if matchFilters(filters, tagDescriptionFields(r, k)) {
				matched = append(matched, tagDescriptionXML{r.id, r.resourceType, k, v})
			}
		}
	}
	slices.SortFunc(matched, func(a, b tagDescriptionXML) int { return strings.Compare(a.token(), b.token()) })
	page, next := paginate(matched, tagDescriptionXML.token, after, limit)
	return &describeTagsResponse{Tags: page, NextToken: next}, nil
}
