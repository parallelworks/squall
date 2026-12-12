package arm

import (
	"cmp"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

const groupType = "Microsoft.Resources/resourceGroups"

func (g *group) render() map[string]any {
	m := map[string]any{
		"id": g.id, "name": g.name, "type": groupType, "location": g.location,
		"properties": map[string]any{"provisioningState": g.state},
	}
	if g.tags != nil {
		m["tags"] = g.tags
	}
	if g.managedBy != "" {
		m["managedBy"] = g.managedBy
	}
	return m
}

func (s *Server) getGroup(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.groups[groupKey(c)]
	if !ok {
		return nil, groupNotFound(c.val("rg"))
	}
	s.observe(g.pending)
	if g, ok = s.groups[groupKey(c)]; !ok {
		return nil, groupNotFound(c.val("rg"))
	}
	return ok200(g.render()), nil
}

func ok200(v any) *reply { return ok(encode(v)) }

// checkGroup answers a HEAD: 204 when the group exists, 404 when not.
func (s *Server) checkGroup(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g, ok := s.groups[groupKey(c)]; ok {
		s.observe(g.pending)
	}
	if _, ok := s.groups[groupKey(c)]; ok {
		return &reply{status: http.StatusNoContent}, nil
	}
	return &reply{status: http.StatusNotFound}, nil
}

func (s *Server) putGroup(c *call) (*reply, *apiError) {
	body, err := readObject(c.r)
	if err != nil {
		return nil, err
	}
	if err := checkMembers(body, "ResourceGroup", "", "id", "name", "type", "location", "managedBy", "tags", "properties"); err != nil {
		return nil, err
	}
	props, err := object(body, "properties")
	if err != nil {
		return nil, err
	}
	if err := checkMembers(props, "ResourceGroupProperties", "properties", "provisioningState"); err != nil {
		return nil, err
	}
	location := normalizeLocation(str(body, "location"))
	if location == "" {
		return nil, locationRequired()
	}
	tags, err := tagsOf(body)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	g, exists := s.groups[groupKey(c)]
	status := http.StatusOK
	if exists {
		if err := s.moveLock(g); err != nil {
			return nil, err
		}
	}
	switch {
	case exists && g.state == stateDeleting:
		return nil, groupBeingDeleted(g.name)
	case exists && g.location != location:
		return nil, newError(http.StatusConflict, "InvalidResourceGroupLocation",
			"Invalid resource group location '%s'. The Resource group already exists in location '%s'.", location, g.location)
	case !exists:
		g = &group{id: groupID(c), name: c.val("rg"), sub: c.val("sub"), location: location, state: stateSucceeded}
		s.groups[groupKey(c)] = g
		status = http.StatusCreated
	}
	g.tags, g.managedBy = tags, str(body, "managedBy")
	return &reply{status: status, body: encode(g.render())}, nil
}

func (s *Server) deleteGroup(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	gk := groupKey(c)
	g, ok := s.groups[gk]
	if !ok {
		return nil, groupNotFound(c.val("rg"))
	}
	if g.pending != nil {
		return accepted(c, g.pending, http.StatusOK, http.StatusAccepted, true, noBody), nil
	}
	if err := s.moveLock(g); err != nil {
		return nil, err
	}
	for _, res := range s.resources {
		if res.inGroup(gk) {
			s.finish(res.pending)
		}
	}
	op := s.begin(c, groupOps(c), http.StatusOK, func() *apiError {
		g.state, g.pending = stateSucceeded, nil
		if err := s.emptyGroup(g, gk); err != nil {
			return err
		}
		if s.groups[gk] == g {
			delete(s.groups, gk)
		}
		return nil
	})
	if op.status == opInProgress {
		g.state, g.pending = stateDeleting, op
	}
	return accepted(c, op, http.StatusOK, http.StatusAccepted, true, noBody), nil
}

// emptyGroup deletes what the group g, with key gk, holds, each resource once
// nothing still uses it, and fails with ResourceGroupDeletionBlocked when
// something outside the group keeps some in use. The caller holds s.mu.
func (s *Server) emptyGroup(g *group, gk string) *apiError {
	for removed := true; removed; {
		removed = false
		for _, res := range s.resources {
			if res.inGroup(gk) && s.checkUnused(res) == nil {
				s.remove(res)
				removed = true
			}
		}
	}
	var left []*resource
	for _, res := range s.resources {
		// Azure names the storage account its protection keeps, not what the account holds.
		if res.inGroup(gk) && s.storageParent(res) == nil {
			left = append(left, res)
		}
	}
	if len(left) == 0 {
		return nil
	}
	slices.SortFunc(left, func(a, b *resource) int { return cmp.Compare(key(a.id), key(b.id)) })
	names := make([]string, 0, len(left))
	details := make([]errorDetail, 0, len(left))
	for _, res := range left {
		names = append(names, res.kind.typ+"/"+res.name)
		inner := s.checkUnused(res)
		body := map[string]any{"error": map[string]any{"code": inner.Code, "message": inner.Message, "details": []any{}}}
		details = append(details, errorDetail{Target: res.id, Message: string(encode(body))})
	}
	e := newError(http.StatusConflict, "ResourceGroupDeletionBlocked",
		"Deletion of resource group '%s' failed as resources with identifiers '%s' could not be deleted. The provisioning state of the resource group will be rolled back. The tracking Id is '%s'. Please check audit logs for more details.",
		g.name, strings.Join(names, ","), s.newUUID())
	e.Details = details
	return e
}

func (s *Server) listGroups(c *call) (*reply, *apiError) {
	match, _, err := parseTagFilter(c.query("$filter"))
	if err != nil {
		return nil, err
	}
	top, err := parseTop(c)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prefix := key(c.val("sub")) + "/"
	observe := s.observer()
	for k, g := range s.groups {
		if strings.HasPrefix(k, prefix) {
			observe(g.pending)
		}
	}
	var out []*group
	for k, g := range s.groups {
		if strings.HasPrefix(k, prefix) && match(g.tags) {
			out = append(out, g)
		}
	}
	slices.SortFunc(out, func(a, b *group) int { return cmp.Compare(key(a.name), key(b.name)) })
	render := func(g *group) any { return g.render() }
	if top >= 0 {
		return ok(listBody(firstN(out, top), render)), nil
	}
	return page(c, out, func(g *group) string { return key(g.name) }, s.pageSize, opaqueTokens, render)
}

// parseTop reads the call's $top, or -1 when it has none.
func parseTop(c *call) (int, *apiError) {
	v := c.query("$top")
	if v == "" {
		return -1, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, badRequest("The value '%s' of the $top query parameter is not valid.", v)
	}
	return n, nil
}

// firstN returns the first top items, or all of them when top is negative.
func firstN[T any](items []T, top int) []T {
	if top >= 0 && len(items) > top {
		return items[:top]
	}
	return items
}

// listGroupResources lists the resources in a group as ARM tracks them: the
// types with a location, which leaves out proxy types such as subnets, record
// sets and blob containers.
func (s *Server) listGroupResources(c *call) (*reply, *apiError) {
	match, byValue, err := parseTagFilter(c.query("$filter"))
	if err != nil {
		return nil, err
	}
	top, err := parseTop(c)
	if err != nil {
		return nil, err
	}
	var created, provisioning bool
	if v := c.query("$expand"); v != "" {
		for part := range strings.SplitSeq(v, ",") {
			switch part = strings.TrimSpace(part); part {
			case "createdTime":
				created = true
			case "provisioningState":
				provisioning = true
			default:
				return nil, unsupported("the $expand '%s' is not supported; use createdTime, provisioningState or both", part)
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	gk := groupKey(c)
	observe := s.observer()
	if g, ok := s.groups[gk]; ok {
		observe(g.pending)
	}
	if err := s.readableGroup(c); err != nil {
		return nil, err
	}
	for _, res := range s.resources {
		if res.kind.located && res.inGroup(gk) {
			observe(res.pending)
		}
	}
	var out []*resource
	for _, res := range s.resources {
		if res.kind.located && res.inGroup(gk) && match(res.tags) {
			out = append(out, res)
		}
	}
	slices.SortFunc(out, func(a, b *resource) int { return cmp.Compare(key(a.id), key(b.id)) })
	render := func(res *resource) any {
		full := s.renderOne(res)
		m := genericView(full)
		m["name"] = genericName(res.id)
		if byValue {
			delete(m, "tags")
		}
		if created {
			m["createdTime"] = timestamp(res.created)
		}
		if provisioning {
			props, _ := full["properties"].(map[string]any)
			m["provisioningState"] = cmp.Or(str(props, "provisioningState"), res.state)
		}
		return m
	}
	if top >= 0 {
		return ok(listBody(firstN(out, top), render)), nil
	}
	return s.pageByID(c, out, render)
}

// genericView picks from a resource as its GET shows it the members ARM's
// generic resource list shows, other than its name.
func genericView(full map[string]any) map[string]any {
	m := map[string]any{}
	for _, name := range []string{"extendedLocation", "id", "identity", "kind", "location", "managedBy", "plan", "sku", "tags", "type"} {
		if v, ok := full[name]; ok {
			m[name] = v
		}
	}
	return m
}

// renderOne renders res as a GET of it answers, without $expand. The caller holds s.mu.
func (s *Server) renderOne(res *resource) map[string]any {
	switch res.kind {
	case nsgKind, nicKind, pipKind, peKind, vnetKind, natKind, lbKind, subnetKind:
		return s.renderNetwork(res)
	case zoneKind:
		return s.renderZone(res)
	case linkKind:
		return s.renderLink(res)
	case vmKind:
		return s.renderVM(res, "")
	case vmExtensionKind:
		return renderExtension(res)
	case vmssKind:
		return s.renderScaleSet(res)
	case diskKind, snapshotKind:
		return s.renderDisk(res)
	case galleryKind, galleryImageKind, galleryVersionKind:
		return renderGallery(res, false)
	case accountKind:
		return s.accountBody(res)
	case netappAccountKind, poolKind, volumeKind, netappSnapshotKind, backupVaultKind, netappBackupKind,
		backupPolicyKind, snapshotPolicyKind, volumeGroupKind, cacheKind:
		return s.renderNetApp(res)
	case amlfsKind:
		return renderAmlfs(res)
	case cognitiveAccountKind:
		return renderCognitiveAccount(res)
	case searchKind:
		return renderSearch(res)
	case vaultKind:
		return renderVault(res)
	case componentKind:
		return renderComponent(res)
	case workspaceKind:
		return renderWorkspace(res)
	case logWorkspaceKind:
		return renderLogWorkspace(res)
	}
	m, _ := envelope(res)
	return m
}

// genericName is the name ARM's generic resource APIs give the resource id: a
// nested one's names joined with slashes, such as vm/extension.
func genericName(id string) string {
	_, path, _ := strings.Cut(id, "/providers/")
	parts := strings.Split(path, "/")
	var names []string
	for i := 2; i < len(parts); i += 2 {
		names = append(names, parts[i])
	}
	return strings.Join(names, "/")
}

// parseTagFilter parses the resource group list filters ARM takes on tags,
// "tagName eq 'k'" and "tagName eq 'k' and tagValue eq 'v'", reporting
// whether it has the tagValue clause. Tag names match without regard to case,
// values exactly.
func parseTagFilter(filter string) (match func(map[string]string) bool, byValue bool, err *apiError) {
	if strings.TrimSpace(filter) == "" {
		return func(map[string]string) bool { return true }, false, nil
	}
	name, rest, err := filterClause(filter, "tagName")
	if err != nil {
		return nil, false, err
	}
	value, hasValue := "", false
	if rest = strings.TrimSpace(rest); rest != "" {
		after, ok := cutWord(rest, "and")
		if !ok {
			return nil, false, unsupportedFilter(filter)
		}
		if value, rest, err = filterClause(after, "tagValue"); err != nil {
			return nil, false, err
		}
		if strings.TrimSpace(rest) != "" {
			return nil, false, unsupportedFilter(filter)
		}
		hasValue = true
	}
	return func(tags map[string]string) bool {
		for k, v := range tags {
			if strings.EqualFold(k, name) && (!hasValue || v == value) {
				return true
			}
		}
		return false
	}, hasValue, nil
}

func unsupportedFilter(filter string) *apiError {
	return unsupported("the $filter '%s' is not supported; use tagName eq 'name', optionally followed by and tagValue eq 'value'", filter)
}

// filterClause parses "field eq 'quoted'" at the start of s, returning the
// unquoted value and what follows.
func filterClause(s, field string) (value, rest string, err *apiError) {
	after, ok := cutWord(s, field)
	if !ok {
		return "", "", unsupportedFilter(s)
	}
	if after, ok = cutWord(after, "eq"); !ok || !strings.HasPrefix(after, "'") {
		return "", "", unsupportedFilter(s)
	}
	var b strings.Builder
	for i := 1; i < len(after); i++ {
		if after[i] != '\'' {
			b.WriteByte(after[i])
			continue
		}
		if i+1 < len(after) && after[i+1] == '\'' {
			b.WriteByte('\'')
			i++
			continue
		}
		return b.String(), after[i+1:], nil
	}
	return "", "", badRequest("The $filter '%s' has an unterminated string.", s)
}

// cutWord cuts the keyword word, matched without regard to case, from the
// start of s, which must follow it with a space or a quote.
func cutWord(s, word string) (string, bool) {
	s = strings.TrimLeft(s, " ")
	if len(s) <= len(word) || !strings.EqualFold(s[:len(word)], word) || s[len(word)] != ' ' && s[len(word)] != '\'' {
		return "", false
	}
	return strings.TrimLeft(s[len(word):], " "), true
}

// ResourceGroup is a snapshot of a resource group.
type ResourceGroup struct {
	ID                string
	Name              string
	Location          string
	Tags              map[string]string
	ProvisioningState string
}

// ResourceGroups returns the resource groups the server holds, ordered by ID.
func (s *Server) ResourceGroups() []ResourceGroup {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ResourceGroup, 0, len(s.groups))
	for _, g := range s.groups {
		out = append(out, ResourceGroup{ID: g.id, Name: g.name, Location: g.location, Tags: maps.Clone(g.tags), ProvisioningState: g.state})
	}
	slices.SortFunc(out, func(a, b ResourceGroup) int { return cmp.Compare(a.ID, b.ID) })
	return out
}
