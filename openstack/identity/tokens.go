package identity

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"slices"
	"strings"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	osapi "github.com/parallelworks/squall/internal/openstack"
	"github.com/parallelworks/squall/internal/stub"
)

const (
	methodTokenCreate   = "identity.tokens.create"
	methodTokenValidate = "identity.tokens.validate"
	methodTokenRevoke   = "identity.tokens.revoke"
	methodRegionList    = "identity.regions.list"
	methodRegionGet     = "identity.regions.get"
)

// rules are the Keystone policy rules each call is checked against.
var rules = map[string][]string{
	methodTokenValidate: {"identity:validate_token"},
	methodTokenRevoke:   {"identity:revoke_token"},
	methodRegionList:    {"identity:list_regions"},
	methodRegionGet:     {"identity:get_region"},
}

var roles = []string{"member", "reader"}

// serviceNames are the names the catalog gives the services of common types.
var serviceNames = map[string]string{
	"compute":      "nova",
	"identity":     "keystone",
	"image":        "glance",
	"network":      "neutron",
	"object-store": "swift",
	"placement":    "placement",
	"volumev3":     "cinderv3",
}

const timeLayout = "2006-01-02T15:04:05.000000Z"

type response struct {
	status  int
	subject string
	body    any
}

type handler func(r *http.Request) (*response, *apiError)

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		osapi.WriteJSON(w, http.StatusMultipleChoices, map[string]any{"versions": map[string]any{"values": []any{version(r)}}})
	})
	for _, p := range []string{"GET /v3", "GET /v3/{$}"} {
		s.mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			osapi.WriteJSON(w, http.StatusOK, map[string]any{"version": version(r)})
		})
	}
	s.route("POST /v3/auth/tokens", methodTokenCreate, false, s.createToken, "nocatalog")
	s.route("GET /v3/auth/tokens", methodTokenValidate, true, s.validateToken, "nocatalog")
	s.route("DELETE /v3/auth/tokens", methodTokenRevoke, true, s.revokeToken)
	s.route("GET /v3/regions", methodRegionList, true, s.listRegions, "parent_region_id")
	s.route("GET /v3/regions/{id}", methodRegionGet, true, s.getRegion)
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, unimplemented(r))
	})
}

func version(r *http.Request) map[string]any {
	return map[string]any{
		"id":          "v3.14",
		"status":      "stable",
		"updated":     "2020-04-07T00:00:00Z",
		"links":       []osapi.Link{{Href: osapi.Origin(r) + "/v3/", Rel: "self"}},
		"media-types": []map[string]string{{"base": "application/json", "type": "application/vnd.openstack.identity-v3+json"}},
	}
}

func (s *Server) route(pattern, method string, authenticated bool, h handler, params ...string) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		for name := range r.URL.Query() {
			if !slices.Contains(params, name) {
				writeError(w, r, invalid("squall: the query parameter %q is not supported", name))
				return
			}
		}
		if authenticated {
			if _, ok := s.Validate(r.Header.Get("X-Auth-Token")); !ok {
				writeError(w, r, unauthorized())
				return
			}
		}
		resource := strings.TrimPrefix(r.URL.Path, "/v3/")
		needs := rules[method]
		if method == methodTokenValidate && r.Method == http.MethodHead {
			needs = []string{"identity:check_token"}
		}
		if missing := s.policy.Check(access.Call{Method: method, Resource: resource, Needs: needs}); missing != nil {
			writeError(w, r, forbidden(missing))
			return
		}
		f, _ := s.faults.Decide(fault.Call{Method: method, Resource: resource})
		reject := f.Mode == fault.ModeReject || f.Mode == fault.ModeFailOperation
		stub.Serve(w, r, f, reject, "application/json", func() { writeError(w, r, faultError(f)) }, func() (func(), bool) {
			resp, err := h(r)
			if err != nil {
				return func() { writeError(w, r, err) }, false
			}
			return func() { resp.write(w, r) }, true
		})
	})
}

func (resp *response) write(w http.ResponseWriter, r *http.Request) {
	if resp.subject != "" {
		w.Header().Set("X-Subject-Token", resp.subject)
	}
	if resp.body == nil || r.Method == http.MethodHead {
		w.WriteHeader(resp.status)
		return
	}
	osapi.WriteJSON(w, resp.status, resp.body)
}

type ref struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type userRef struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Password string `json:"password"`
	Domain   *ref   `json:"domain"`
}

type projectRef struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Domain *ref   `json:"domain"`
}

type authRequest struct {
	user    userRef
	project *projectRef
}

// object reads raw, which must be a JSON object holding only allowed fields.
func object(field string, raw json.RawMessage, allowed ...string) (map[string]json.RawMessage, *apiError) {
	fields, err := osapi.Fields(raw)
	if err != nil {
		return nil, invalid("Invalid input for field '%s': %v", field, err)
	}
	if unknown := osapi.Unknown(fields, allowed...); unknown != nil {
		return nil, invalid("Invalid input for field '%s': Additional properties are not allowed (%s were unexpected)", field, strings.Join(unknown, ", "))
	}
	return fields, nil
}

func parseAuth(r *http.Request) (authRequest, *apiError) {
	var req authRequest
	body, err := osapi.Object(r)
	if err != nil {
		return req, invalid("%v", err)
	}
	if unknown := osapi.Unknown(body, "auth"); unknown != nil {
		return req, invalid("Additional properties are not allowed (%s were unexpected)", strings.Join(unknown, ", "))
	}
	raw, ok := body["auth"]
	if !ok {
		return req, invalid("'auth' is a required property")
	}
	auth, aerr := object("auth", raw, "identity", "scope")
	if aerr != nil {
		return req, aerr
	}
	if _, ok := auth["identity"]; !ok {
		return req, invalid("'identity' is a required property")
	}
	identity, err := osapi.Fields(auth["identity"])
	if err != nil {
		return req, invalid("Invalid input for field 'identity': %v", err)
	}
	var methods []string
	if err := json.Unmarshal(identity["methods"], &methods); err != nil || len(methods) == 0 {
		return req, invalid("Invalid input for field 'identity': 'methods' must be a non-empty list of strings")
	}
	if !slices.Equal(methods, []string{"password"}) {
		return req, &apiError{Status: http.StatusUnauthorized, Message: "Attempted to authenticate with an unsupported method."}
	}
	if unknown := osapi.Unknown(identity, "methods", "password"); unknown != nil {
		return req, invalid("Invalid input for field 'identity': Additional properties are not allowed (%s were unexpected)", strings.Join(unknown, ", "))
	}
	password, aerr := object("password", identity["password"], "user")
	if aerr != nil {
		return req, aerr
	}
	if err := osapi.Into(map[string]json.RawMessage{"user": password["user"]}, &struct {
		User *userRef `json:"user"`
	}{&req.user}); err != nil {
		return req, invalid("Invalid input for field 'user': %v", err)
	}
	switch {
	case req.user.ID == "" && req.user.Name == "":
		return req, invalid("Expecting to find id or name in user.")
	case req.user.ID == "" && (req.user.Domain == nil || req.user.Domain.ID == "" && req.user.Domain.Name == ""):
		return req, invalid("Expecting to find domain in user.")
	}
	if raw, ok := auth["scope"]; ok && string(raw) != "null" {
		scope, aerr := object("scope", raw, "project", "domain", "system", "OS-TRUST:trust")
		if aerr != nil {
			return req, aerr
		}
		if _, ok := scope["project"]; !ok || len(scope) != 1 {
			return req, invalid("squall: only project scope is supported")
		}
		req.project = new(projectRef)
		if err := osapi.Into(map[string]json.RawMessage{"project": scope["project"]}, &struct {
			Project *projectRef `json:"project"`
		}{req.project}); err != nil {
			return req, invalid("Invalid input for field 'project': %v", err)
		}
		switch p := req.project; {
		case p.ID == "" && p.Name == "":
			return req, invalid("Expecting to find id or name in project.")
		case p.ID == "" && (p.Domain == nil || p.Domain.ID == "" && p.Domain.Name == ""):
			return req, invalid("Expecting to find domain in project.")
		}
	}
	return req, nil
}

func (s *Server) domainOf(d *ref) (Domain, bool) {
	if d.ID != "" {
		dom, ok := s.domains[d.ID]
		return dom, ok
	}
	for _, dom := range s.domains {
		if dom.Name == d.Name {
			return dom, true
		}
	}
	return Domain{}, false
}

func (s *Server) findUser(u userRef) (User, bool) {
	if u.ID != "" {
		user, ok := s.users[u.ID]
		return user, ok
	}
	dom, ok := s.domainOf(u.Domain)
	if !ok {
		return User{}, false
	}
	for _, user := range s.users {
		if user.DomainID == dom.ID && user.Name == u.Name {
			return user, true
		}
	}
	return User{}, false
}

func (s *Server) findProject(p projectRef) (Project, bool) {
	if p.ID != "" {
		project, ok := s.projects[p.ID]
		return project, ok
	}
	dom, ok := s.domainOf(p.Domain)
	if !ok {
		return Project{}, false
	}
	for _, project := range s.projects {
		if project.DomainID == dom.ID && project.Name == p.Name {
			return project, true
		}
	}
	return Project{}, false
}

func (s *Server) createToken(r *http.Request) (*response, *apiError) {
	req, err := parseAuth(r)
	if err != nil {
		return nil, err
	}
	user, ok := s.findUser(req.user)
	if !ok || user.Password != req.user.Password {
		return nil, unauthorized()
	}
	var project *Project
	if req.project != nil {
		p, ok := s.findProject(*req.project)
		if !ok || !slices.Contains(user.Projects, p.ID) && !slices.Contains(user.Projects, p.Name) {
			return nil, unauthorized()
		}
		project = &p
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.issue(user, project)
	return &response{status: http.StatusCreated, subject: t.ID, body: s.tokenBody(r, t)}, nil
}

// issue records a new token for user, scoped to project if it is not nil.
// The caller holds s.mu.
func (s *Server) issue(user User, project *Project) *Token {
	now := s.now().UTC()
	if len(s.tokens) >= maxTokens {
		for id, t := range s.tokens {
			if !now.Before(t.ExpiresAt) {
				delete(s.tokens, id)
			}
		}
	}
	s.nextID++
	t := &Token{
		ID:     "gAAAAAB" + osapi.HexID(kindToken, s.nextID),
		UserID: user.ID, UserName: user.Name, UserDomainID: user.DomainID,
		IssuedAt: now, ExpiresAt: now.Add(s.lifetime),
	}
	if project != nil {
		t.ProjectID, t.ProjectName, t.ProjectDomainID = project.ID, project.Name, project.DomainID
		t.Roles = slices.Clone(roles)
	}
	s.tokens[t.ID] = t
	return t
}

type tokenJSON struct {
	Methods   []string      `json:"methods"`
	User      any           `json:"user"`
	AuditIDs  []string      `json:"audit_ids"`
	ExpiresAt string        `json:"expires_at"`
	IssuedAt  string        `json:"issued_at"`
	Project   any           `json:"project,omitzero"`
	IsDomain  *bool         `json:"is_domain,omitzero"`
	Roles     []ref         `json:"roles,omitzero"`
	Catalog   []serviceJSON `json:"catalog,omitzero"`
}

type serviceJSON struct {
	Endpoints []endpointJSON `json:"endpoints"`
	ID        string         `json:"id"`
	Type      string         `json:"type"`
	Name      string         `json:"name"`
}

type endpointJSON struct {
	ID        string `json:"id"`
	Interface string `json:"interface"`
	Region    string `json:"region"`
	RegionID  string `json:"region_id"`
	URL       string `json:"url"`
}

// tokenBody is t as Keystone shows it. The caller holds s.mu.
func (s *Server) tokenBody(r *http.Request, t *Token) map[string]tokenJSON {
	body := tokenJSON{
		Methods:   []string{"password"},
		User:      s.named(t.UserID, t.UserName, t.UserDomainID, true),
		AuditIDs:  []string{fmt.Sprintf("%022x", fnv64(t.ID))},
		ExpiresAt: t.ExpiresAt.Format(timeLayout),
		IssuedAt:  t.IssuedAt.Format(timeLayout),
	}
	if t.ProjectID != "" {
		body.Project = s.named(t.ProjectID, t.ProjectName, t.ProjectDomainID, false)
		body.IsDomain = new(false)
		for _, role := range t.Roles {
			body.Roles = append(body.Roles, ref{ID: derivedID("role", "", role), Name: role})
		}
		if !r.URL.Query().Has("nocatalog") {
			body.Catalog = s.catalog(r)
		}
	}
	return map[string]tokenJSON{"token": body}
}

func (s *Server) named(id, name, domainID string, user bool) map[string]any {
	out := map[string]any{"id": id, "name": name, "domain": ref{ID: domainID, Name: s.domains[domainID].Name}}
	if user {
		out["password_expires_at"] = nil
	}
	return out
}

func (s *Server) catalog(r *http.Request) []serviceJSON {
	var all []endpoint
	for _, region := range s.regions() {
		all = append(all, endpoint{"identity", region, osapi.Origin(r) + "/v3"})
	}
	all = append(all, s.endpoints...)
	var out []serviceJSON
	index := map[string]int{}
	for _, e := range all {
		i, ok := index[e.serviceType]
		if !ok {
			i = len(out)
			index[e.serviceType] = i
			name := serviceNames[e.serviceType]
			if name == "" {
				name = e.serviceType
			}
			out = append(out, serviceJSON{ID: derivedID("service", "", e.serviceType), Type: e.serviceType, Name: name})
		}
		for _, iface := range []string{"public", "internal", "admin"} {
			out[i].Endpoints = append(out[i].Endpoints, endpointJSON{
				ID: derivedID("endpoint", e.serviceType+"\x00"+e.region+"\x00"+e.url, iface), Interface: iface,
				Region: e.region, RegionID: e.region, URL: e.url,
			})
		}
	}
	return out
}

// regions returns the IDs of the regions, sorted. The caller holds s.mu.
func (s *Server) regions() []string {
	out := []string{defaultRegion}
	for _, e := range s.endpoints {
		if !slices.Contains(out, e.region) {
			out = append(out, e.region)
		}
	}
	slices.Sort(out)
	return out
}

// subject returns the live token the request's X-Subject-Token names.
func (s *Server) subject(r *http.Request) (*Token, *apiError) {
	id := r.Header.Get("X-Subject-Token")
	t, ok := s.valid(id)
	if !ok {
		return nil, notFound("Could not find token: %s.", id)
	}
	return t, nil
}

func (s *Server) validateToken(r *http.Request) (*response, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.subject(r)
	if err != nil {
		return nil, err
	}
	return &response{status: http.StatusOK, subject: t.ID, body: s.tokenBody(r, t)}, nil
}

func (s *Server) revokeToken(r *http.Request) (*response, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.subject(r)
	if err != nil {
		return nil, err
	}
	delete(s.tokens, t.ID)
	return &response{status: http.StatusNoContent}, nil
}

func regionJSON(r *http.Request, id string) map[string]any {
	return map[string]any{
		"id": id, "description": "", "parent_region_id": nil,
		"links": map[string]string{"self": osapi.Origin(r) + "/v3/regions/" + id},
	}
}

func (s *Server) listRegions(r *http.Request) (*response, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	regions := []map[string]any{}
	if !r.URL.Query().Has("parent_region_id") {
		for _, id := range s.regions() {
			regions = append(regions, regionJSON(r, id))
		}
	}
	return &response{status: http.StatusOK, body: map[string]any{
		"regions": regions,
		"links":   map[string]any{"self": osapi.Origin(r) + r.URL.RequestURI(), "next": nil, "previous": nil},
	}}, nil
}

func (s *Server) getRegion(r *http.Request) (*response, *apiError) {
	id := r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.regions(), id) {
		return nil, notFound("Could not find region: %s.", id)
	}
	return &response{status: http.StatusOK, body: map[string]any{"region": regionJSON(r, id)}}, nil
}

func fnv64(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}
