package arm

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
)

// moveKinds are the types the server moves between resource groups.
var moveKinds = []*kind{diskKind, snapshotKind, pipKind, accountKind}

func (s *Server) registerMoveRoutes() {
	const action = "Microsoft.Resources/subscriptions/resourceGroups/"
	s.add("POST", rg+"/validateMoveResources", action+"validateMoveResources/action", true, s.moveResources(false))
	s.add("POST", rg+"/moveResources", action+"moveResources/action", true, s.moveResources(true))
}

func resourcesBeingMoved(name string) *apiError {
	return newError(http.StatusConflict, "ResourcesBeingMoved", "The resource group '%s' is being updated and cannot perform this operation.", name)
}

// moveLock turns away a change to the group g while a move holds it, counting
// the call as a read of the move. The caller holds s.mu.
func (s *Server) moveLock(g *group) *apiError {
	if g.moving != nil {
		s.observe(g.moving)
	}
	if g.moving != nil {
		return resourcesBeingMoved(g.name)
	}
	return nil
}

// moveRequest reads the resources and target group a move or its validation names.
func moveRequest(c *call) ([]string, string, *apiError) {
	body, err := readObject(c.r)
	if err != nil {
		return nil, "", err
	}
	if err := checkMembers(body, "ResourcesMoveInfo", "", "resources", "targetResourceGroup"); err != nil {
		return nil, "", err
	}
	raw, _ := body["resources"].([]any)
	if len(raw) == 0 {
		return nil, "", badRequest("The move resources request must name the resources to move.")
	}
	var ids []string
	for i, v := range raw {
		id, ok := v.(string)
		if !ok || id == "" {
			return nil, "", invalidContent(fmt.Sprintf("resources[%d]", i), fmt.Errorf("expected a resource ID, not %v", v))
		}
		if !slices.ContainsFunc(ids, func(o string) bool { return strings.EqualFold(o, id) }) {
			ids = append(ids, id)
		}
	}
	target, _ := body["targetResourceGroup"].(string)
	if target == "" {
		return nil, "", badRequest("The move resources request must name the target resource group.")
	}
	return ids, target, nil
}

// idSegments splits a resource ID into its segments, or returns nil when it
// is not /subscriptions/{sub}/resourceGroups/{group}/providers/{namespace}
// followed by one or more types and names.
func idSegments(id string) []string {
	segs := strings.Split(strings.Trim(id, "/"), "/")
	if len(segs) < 8 || len(segs)%2 != 0 || !strings.EqualFold(segs[0], "subscriptions") ||
		!strings.EqualFold(segs[2], "resourceGroups") || !strings.EqualFold(segs[4], "providers") || slices.Contains(segs, "") {
		return nil
	}
	return segs
}

// topLevel returns the ID of the top-level resource id names or is under, or "".
func topLevel(id string) string {
	if segs := idSegments(id); segs != nil {
		return "/" + strings.Join(segs[:8], "/")
	}
	return ""
}

// movedID is the ID the resource id takes in the group dst. It works on the
// ID's segments, as lower-casing some runes changes their length in bytes.
func movedID(id string, dst *group) string {
	parts := strings.SplitN(strings.TrimPrefix(id, "/"), "/", 5)
	if len(parts) < 5 {
		return id
	}
	return dst.id + "/" + parts[4]
}

// moveResources moves resources between groups, or with move false
// validates that they can be moved. It checks the request at once, as ARM
// does, and the resources' dependencies when its operation runs, holding
// both groups while a move runs.
func (s *Server) moveResources(move bool) handler {
	return func(c *call) (*reply, *apiError) {
		ids, target, err := moveRequest(c)
		if err != nil {
			return nil, err
		}
		tsegs := strings.Split(strings.Trim(target, "/"), "/")
		if len(tsegs) != 4 || !strings.EqualFold(tsegs[0], "subscriptions") || !strings.EqualFold(tsegs[2], "resourceGroups") || slices.Contains(tsegs, "") {
			return nil, badRequest("The target resource group '%s' is not a resource group ID.", target)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		src, ok := s.groups[groupKey(c)]
		if !ok {
			return nil, groupNotFound(c.val("rg"))
		}
		dst, ok := s.groups[key(tsegs[1]+"/"+tsegs[3])]
		if !ok {
			e := groupNotFound(tsegs[3])
			e.Status = http.StatusBadRequest
			return nil, e
		}
		if dst == src {
			return nil, badRequest("The source and target resource groups of a move must differ.")
		}
		for _, g := range []*group{src, dst} {
			if g.state == stateDeleting {
				return nil, groupBeingDeleted(g.name)
			}
			if err := s.moveLock(g); err != nil {
				return nil, err
			}
		}
		moving := make([]moveItem, 0, len(ids))
		for _, id := range ids {
			res, err := s.moveCandidate(c, id)
			if err != nil {
				return nil, err
			}
			moving = append(moving, moveItem{id, res})
		}
		var op *operation
		op = s.begin(c, groupOps(c), http.StatusNoContent, func() *apiError {
			for _, g := range []*group{src, dst} {
				if g.moving == op {
					g.moving = nil
				}
			}
			// A validation does not hold the groups, so either may have gone while it ran.
			for _, g := range []*group{src, dst} {
				if s.groups[key(g.sub+"/"+g.name)] != g {
					e := groupNotFound(g.name)
					e.Status = http.StatusBadRequest
					return e
				}
				if g.state == stateDeleting {
					return groupBeingDeleted(g.name)
				}
			}
			if err := s.checkMove(c.val("sub"), moving, src, dst); err != nil {
				return err
			}
			if move {
				for _, m := range moving {
					s.moveTo(m.res, dst)
				}
			}
			return nil
		})
		if move && op.status == opInProgress {
			src.moving, dst.moving = op, op
		}
		return accepted(c, op, http.StatusNoContent, http.StatusAccepted, true, noBody), nil
	}
}

// moveItem is a resource a move names, and the resource the server held
// under that ID when the call was made, or nil.
type moveItem struct {
	id  string
	res *resource
}

// moveCandidate returns the resource id names in the call's group, for a
// move, after finishing any change to it in progress, or nil when there is
// none, which the move's operation reports. The caller holds s.mu.
func (s *Server) moveCandidate(c *call, id string) (*resource, *apiError) {
	segs := idSegments(id)
	if segs == nil {
		return nil, badRequest("The resource ID '%s' is not valid.", id)
	}
	if !strings.EqualFold(segs[1], c.val("sub")) || !strings.EqualFold(segs[3], c.val("rg")) {
		return nil, badRequest("The resource '%s' is not in the source resource group '%s'.", id, c.val("rg"))
	}
	if len(segs) > 8 {
		return nil, newError(http.StatusBadRequest, "ResourceNotTopLevel",
			"Identifier '%s' is not a top level resource. Please include only the top-level resource for this child resource in the move request. A child resource would be moved along with its associated top-level resource.", id)
	}
	res := s.settled(id)
	if res == nil || !strings.EqualFold(res.kind.typ, segs[5]+"/"+segs[6]) {
		return nil, nil
	}
	if !slices.Contains(moveKinds, res.kind) {
		types := make([]string, 0, len(moveKinds))
		for _, k := range moveKinds {
			types = append(types, k.typ)
		}
		return nil, unsupported("moving resources of type %s is not supported; the server moves %s", res.kind.typ, strings.Join(types, ", "))
	}
	return res, nil
}

// checkMove fails a move of the resources moving from src to dst with the
// error a validation that finds a problem ends in: resources not in src,
// names dst already holds, or dependencies that neither move with them nor
// are in dst. The caller holds s.mu.
func (s *Server) checkMove(sub string, moving []moveItem, src, dst *group) *apiError {
	fail := func(details ...errorDetail) *apiError {
		e := newError(http.StatusConflict, "ResourceMoveProviderValidationFailed",
			"Resource move validation failed. Please see details. Diagnostic information: timestamp '%s', subscription id '%s', tracking id '%s', request correlation id '%s'.",
			s.now().UTC().Format("20060102T150405Z"), sub, s.newUUID(), s.newUUID())
		e.Details = details
		return e
	}
	srcKey, dstKey := key(src.sub+"/"+src.name), key(dst.sub+"/"+dst.name)
	var gone []errorDetail
	for _, m := range moving {
		if m.res == nil || s.resources[key(m.res.id)] != m.res || !m.res.inGroup(srcKey) {
			gone = append(gone, errorDetail{Message: m.id})
		}
	}
	if len(gone) > 0 {
		return fail(errorDetail{
			Code: "MoveResourcesNotFound", Details: gone,
			Message: "The move resources request contains resources that cannot be found. Please check details for these resource IDs.",
		})
	}
	var details []errorDetail
	in := map[string]bool{}
	for _, m := range moving {
		in[key(m.res.id)] = true
		if id := movedID(m.res.id, dst); s.resources[key(id)] != nil {
			details = append(details, errorDetail{Code: "Conflict", Target: id, Message: fmt.Sprintf("A resource with the ID '%s' already exists in the target resource group.", id)})
		}
	}
	var types []string
	missing := map[string][]string{}
	for _, m := range moving {
		typ := m.res.kind.typ
		for _, dep := range s.moveClosure(m.res, dstKey) {
			if in[key(dep.id)] || dep.inGroup(dstKey) || slices.Contains(missing[typ], dep.id) {
				continue
			}
			if missing[typ] == nil {
				types = append(types, typ)
			}
			missing[typ] = append(missing[typ], dep.id)
		}
	}
	for _, typ := range types {
		ids := missing[typ]
		slices.SortFunc(ids, func(a, b string) int { return strings.Compare(key(a), key(b)) })
		var each []errorDetail
		for _, id := range ids {
			each = append(each, errorDetail{Message: id})
		}
		details = append(details, errorDetail{
			Code: "MissingMoveDependentResources", Target: typ, Details: each,
			Message: "The move resources request does not contain all the dependent resources. Please check details for missing resource Ids.",
		})
	}
	if len(details) > 0 {
		return fail(details...)
	}
	return nil
}

// moveClosure returns the resources that must move with res, or already be
// in the group with key dstKey: those it depends on and those that depend on
// it, and theirs in turn, up to those already in that group. The caller holds s.mu.
func (s *Server) moveClosure(res *resource, dstKey string) []*resource {
	seen := map[string]bool{key(res.id): true}
	queue := []*resource{res}
	var out []*resource
	for len(queue) > 0 {
		r := queue[0]
		queue = queue[1:]
		for _, id := range s.moveNeeds(r) {
			dep := s.resources[key(topLevel(id))]
			if dep == nil || seen[key(dep.id)] {
				continue
			}
			seen[key(dep.id)] = true
			out = append(out, dep)
			if !dep.inGroup(dstKey) {
				queue = append(queue, dep)
			}
		}
	}
	return out
}

// moveNeeds returns the IDs of the resources, or of what is in them, that
// moving r takes along: a disk's VM; a VM's interfaces and disks; an
// interface's VM, private endpoint, security group, public IP addresses,
// load balancers and virtual networks; a public IP address's user; a private
// endpoint's interface; what a virtual network holds addresses for, and its
// subnets' NAT gateways and security groups; and what uses a security group
// or NAT gateway. The caller holds s.mu.
func (s *Server) moveNeeds(r *resource) []string {
	var out []string
	switch {
	case r.disk != nil:
		out = append(out, r.disk.vm)
	case r.vm != nil:
		for _, n := range r.vm.nics {
			out = append(out, n.id)
		}
		for _, d := range s.resources {
			if d.disk != nil && key(d.disk.vm) == key(r.id) {
				out = append(out, d.id)
			}
		}
	case r.nic != nil:
		out = append(out, r.nic.vm, r.nic.pe, r.nic.nsg)
		for _, ic := range r.nic.configs {
			out = append(out, ic.pip, ic.subnet)
			out = append(out, ic.pools...)
		}
	case r.pip != nil:
		out = append(out, s.pipUser(r.id))
	case r.pe != nil:
		out = append(out, r.pe.nic)
	case r.vnet != nil:
		for _, sn := range s.subnetsOf(r) {
			out = append(out, slices.Collect(maps.Values(s.privateIPs[key(sn.id)]))...)
			if sn.subnet != nil {
				out = append(out, sn.subnet.nat, sn.subnet.nsg)
			}
		}
	case r.kind == nsgKind:
		out = append(out, s.nsgUsers(r.id)...)
		out = append(out, s.subnetsUsing(r.id, subnetNSG)...)
	case r.kind == natKind:
		out = append(out, natPIPs(r)...)
		out = append(out, s.subnetsUsing(r.id, subnetNAT)...)
	}
	return out
}

// moveTo moves res, and what it holds, into the group dst, and points what
// refers to it at its new ID. The caller holds s.mu.
func (s *Server) moveTo(res *resource, dst *group) {
	from, to := res.id, movedID(res.id, dst)
	var moved []*resource
	for k, r := range s.resources {
		if k == key(from) || strings.HasPrefix(k, key(from)+"/") {
			delete(s.resources, k)
			moved = append(moved, r)
		}
	}
	for _, r := range moved {
		rebase(r, from, to, dst)
		s.resources[key(r.id)] = r
	}
	if res.account != nil {
		for _, d := range slices.Concat(res.account.deleted, res.account.deletedShares) {
			rebase(d.res, from, to, dst)
		}
	}
	s.rewriteRefs(from, to)
}

// rebase gives r, which is from or under it, its ID under to in the group dst,
// with its share snapshots.
func rebase(r *resource, from, to string, dst *group) {
	r.id = rebaseID(r.id, from, to)
	r.sub, r.group = dst.sub, dst.name
	for _, sn := range r.shareSnapshots {
		rebase(sn.res, from, to, dst)
	}
}

// rebaseID returns id with the resource ID from, or its prefix up to a
// slash, replaced by to, matching segments without regard to case.
func rebaseID(id, from, to string) string {
	if !strings.HasPrefix(id, "/") {
		return id
	}
	ids, froms := strings.Split(id, "/"), strings.Split(from, "/")
	if len(ids) < len(froms) {
		return id
	}
	for i, f := range froms {
		if !strings.EqualFold(ids[i], f) {
			return id
		}
	}
	if len(ids) == len(froms) {
		return to
	}
	return to + "/" + strings.Join(ids[len(froms):], "/")
}

// rewriteRefs points the references to the resource from, and what it holds,
// at to: those in the bodies the server records, scale set VMs' data disks
// and Cost Management exports included, groups' managedBy, and the disks,
// snapshots, image versions, interfaces and load balancers made from or
// using it. The caller holds s.mu.
func (s *Server) rewriteRefs(from, to string) {
	re := func(id string) string { return rebaseID(id, from, to) }
	for _, g := range s.groups {
		g.managedBy = re(g.managedBy)
	}
	for _, e := range s.exports {
		rewriteJSON(e.props, from, to)
	}
	for _, r := range s.resources {
		rewriteJSON(r.props, from, to)
		rewriteJSON(r.top, from, to)
		if r.scale != nil {
			for _, inst := range r.scale.instances {
				rewriteJSON(inst.dataDisks, from, to)
			}
		}
		if r.disk != nil {
			r.disk.source = re(r.disk.source)
		}
		if r.snap != nil {
			r.snap.source, r.snap.origin = re(r.snap.source), re(r.snap.origin)
		}
		if r.version != nil {
			for i, src := range r.version.sources {
				r.version.sources[i] = re(src)
			}
		}
		if r.nic != nil {
			for _, ic := range r.nic.configs {
				ic.pip = re(ic.pip)
			}
		}
		if r.lb != nil {
			for _, fe := range r.lb.frontends {
				fe.pip = re(fe.pip)
			}
		}
	}
	for a, holder := range s.publicIPs {
		s.publicIPs[a] = rebaseID(holder, key(from), key(to))
	}
}

// rewriteJSON replaces, in place, the resource ID from, or its prefix, in
// the strings of v by to.
func rewriteJSON(v any, from, to string) {
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			if str, ok := e.(string); ok {
				v[k] = rebaseID(str, from, to)
				continue
			}
			rewriteJSON(e, from, to)
		}
	case []any:
		for i, e := range v {
			if str, ok := e.(string); ok {
				v[i] = rebaseID(str, from, to)
				continue
			}
			rewriteJSON(e, from, to)
		}
	}
}
