package iam

import (
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	defaultPageSize = 20
	maxPageSize     = 100
	// undeleteWindow is how long the API keeps a deleted account it can restore.
	undeleteWindow = 30 * 24 * time.Hour
	// etag is the constant the API answers in its deprecated etag field.
	etag = "MDEwMjE5MjA="
)

// ServiceAccount is a service account, in the API's JSON shape.
type ServiceAccount struct {
	// Name is projects/{project}/serviceAccounts/{email}.
	Name      string `json:"name"`
	ProjectID string `json:"projectId"`
	// UniqueID is the account's numeric ID, which no other account ever has.
	UniqueID string `json:"uniqueId"`
	// Email is {id}@{project}.iam.gserviceaccount.com.
	Email          string `json:"email"`
	DisplayName    string `json:"displayName,omitzero"`
	Description    string `json:"description,omitzero"`
	Etag           string `json:"etag"`
	OAuth2ClientID string `json:"oauth2ClientId"`
	Disabled       bool   `json:"disabled,omitzero"`
}

type account struct {
	ServiceAccount
	keys    map[string]*Key
	deleted time.Time
}

// Email returns the email of the service account with ID id in project, as
// the API makes it.
func Email(id, project string) string {
	return id + "@" + project + ".iam.gserviceaccount.com"
}

func validAccountID(id string) bool {
	if len(id) < 6 || len(id) > 30 || id[0] < 'a' || id[0] > 'z' || id[len(id)-1] == '-' {
		return false
	}
	return !strings.ContainsFunc(id, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-'
	})
}

func isUniqueID(ref string) bool {
	return ref != "" && !strings.ContainsFunc(ref, func(c rune) bool { return c < '0' || c > '9' })
}

// checkRef refuses an account named by neither an email nor a unique ID.
func checkRef(ref string) *apiError {
	if strings.Contains(ref, "@") || isUniqueID(ref) {
		return nil
	}
	return invalid("Invalid form of account ID %s. Should be an email address or a unique ID.", ref)
}

// live finds a live account by email or unique ID. The caller holds s.mu.
func (s *Server) live(ref string) *account {
	if strings.Contains(ref, "@") {
		return s.accounts[ref]
	}
	return s.byUniqueID[ref]
}

// resolve finds the call's account with pick, under its project or
// projects/-. The caller holds s.mu.
func (s *Server) resolve(c *call, pick func(ref string) *account) (*account, *apiError) {
	if err := checkRef(c.account); err != nil {
		return nil, err
	}
	if c.project == "-" {
		if a := pick(c.account); a != nil {
			return a, nil
		}
		return nil, errNotHeld
	}
	id, ok := s.projectID(c.project)
	if !ok {
		return nil, errNotHeld
	}
	if a := pick(c.account); a != nil && a.ProjectID == id {
		return a, nil
	}
	return nil, notFound("Service account %s does not exist.", c.accountName())
}

// find resolves the call's live account. The caller holds s.mu.
func (s *Server) find(c *call) (*account, *apiError) {
	return s.resolve(c, s.live)
}

// add makes an account with ID id in the project with ID project. The caller
// holds s.mu.
func (s *Server) add(project, id, displayName, description string) (*account, *apiError) {
	if !validAccountID(id) {
		return nil, invalid("Invalid value for accountId: %q. It must be 6 to 30 characters of lowercase letters, digits and hyphens, start with a letter and not end with a hyphen.", id)
	}
	if len(displayName) > 100 {
		return nil, invalid("Invalid value for displayName: it is %d bytes long, more than 100.", len(displayName))
	}
	if len(description) > 256 {
		return nil, invalid("Invalid value for description: it is %d bytes long, more than 256.", len(description))
	}
	email := Email(id, project)
	if _, ok := s.accounts[email]; ok {
		return nil, alreadyExists("Service account %s already exists within project projects/%s.", id, project)
	}
	s.nextID++
	uid := fmt.Sprintf("1%020d", s.nextID)
	a := &account{
		Name:           "projects/" + project + "/serviceAccounts/" + email,
		ProjectID:      project,
		UniqueID:       uid,
		Email:          email,
		DisplayName:    displayName,
		Description:    description,
		Etag:           etag,
		OAuth2ClientID: uid,
		keys:           map[string]*Key{},
	}
	s.accounts[email], s.byUniqueID[uid] = a, a
	return a, nil
}

// PutServiceAccount stores an account with ID id in project, its ID or
// number, as if created, with a's DisplayName, Description and Disabled. It
// is checked as a create is, and refuses a project the server does not hold.
func (s *Server) PutServiceAccount(project, id string, a ServiceAccount) (ServiceAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	projectID, ok := s.projectID(project)
	if !ok {
		return ServiceAccount{}, fmt.Errorf("no project %s", project)
	}
	stored, err := s.add(projectID, id, a.DisplayName, a.Description)
	if err != nil {
		return ServiceAccount{}, err
	}
	stored.Disabled = a.Disabled
	return stored.ServiceAccount, nil
}

// LookupServiceAccount returns the live account with email or unique ID ref.
func (s *Server) LookupServiceAccount(ref string) (ServiceAccount, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.live(ref); a != nil {
		return a.ServiceAccount, true
	}
	return ServiceAccount{}, false
}

// ServiceAccounts returns every live account, ordered by email.
func (s *Server) ServiceAccounts() []ServiceAccount {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ServiceAccount, 0, len(s.accounts))
	for _, email := range slices.Sorted(maps.Keys(s.accounts)) {
		out = append(out, s.accounts[email].ServiceAccount)
	}
	return out
}

type createRequest struct {
	AccountID      string `json:"accountId"`
	ServiceAccount *struct {
		DisplayName string `json:"displayName"`
		Description string `json:"description"`
	} `json:"serviceAccount"`
}

// createResource names the account a create makes, by the project's ID when the server holds it.
func (s *Server) createResource(project, id string) string {
	s.mu.Lock()
	if held, ok := s.projectID(project); ok {
		project = held
	}
	s.mu.Unlock()
	return "projects/" + project + "/serviceAccounts/" + Email(id, project)
}

func (s *Server) create(c *call, req createRequest) (any, *apiError) {
	if c.project == "-" {
		return nil, invalid("Invalid value for name: projects/-. A create names its project.")
	}
	var displayName, description string
	if sa := req.ServiceAccount; sa != nil {
		displayName, description = sa.DisplayName, sa.Description
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	project, ok := s.projectID(c.project)
	if !ok {
		return nil, errNotHeld
	}
	a, err := s.add(project, req.AccountID, displayName, description)
	if err != nil {
		return nil, err
	}
	return a.ServiceAccount, nil
}

func (s *Server) get(c *call) (any, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.find(c)
	if err != nil {
		return nil, err
	}
	return a.ServiceAccount, nil
}

func (s *Server) list(c *call) (any, *apiError) {
	if c.project == "-" {
		return nil, invalid("Invalid value for name: projects/-. A list names its project.")
	}
	q := c.URL.Query()
	size := defaultPageSize
	if v := q.Get("pageSize"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return nil, invalid("Invalid value for pageSize: %q.", v)
		}
		if n > 0 {
			size = min(n, maxPageSize)
		}
	}
	var after string
	if token := q.Get("pageToken"); token != "" {
		b, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil || !strings.Contains(string(b), "@") {
			return nil, invalid("Invalid value for pageToken: %q.", token)
		}
		after = string(b)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	project, ok := s.projectID(c.project)
	if !ok {
		return nil, errNotHeld
	}
	var emails []string
	for email, a := range s.accounts {
		if a.ProjectID == project && email > after {
			emails = append(emails, email)
		}
	}
	slices.Sort(emails)
	var out struct {
		Accounts      []ServiceAccount `json:"accounts,omitzero"`
		NextPageToken string           `json:"nextPageToken,omitzero"`
	}
	for _, email := range emails[:min(size, len(emails))] {
		out.Accounts = append(out.Accounts, s.accounts[email].ServiceAccount)
	}
	if len(emails) > size {
		out.NextPageToken = base64.RawURLEncoding.EncodeToString([]byte(emails[size-1]))
	}
	return out, nil
}

func (s *Server) delete(c *call) (any, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.find(c)
	if err != nil {
		return nil, err
	}
	s.purge()
	delete(s.accounts, a.Email)
	delete(s.byUniqueID, a.UniqueID)
	a.deleted = s.now()
	s.deleted[a.UniqueID] = a
	s.deletions = append(s.deletions, deletion{a.UniqueID, a.deleted})
	return struct{}{}, nil
}

type deletion struct {
	uniqueID string
	at       time.Time
}

// purge forgets deleted accounts that can no longer be undeleted, oldest
// first, skipping deletes an undelete or a later delete superseded. The
// caller holds s.mu.
func (s *Server) purge() {
	now := s.now()
	n := 0
	for _, d := range s.deletions {
		if now.Sub(d.at) < undeleteWindow {
			break
		}
		if a, ok := s.deleted[d.uniqueID]; ok && a.deleted.Equal(d.at) {
			delete(s.deleted, d.uniqueID)
		}
		n++
	}
	s.deletions = s.deletions[n:]
}

// undeletable finds a deleted account by unique ID that can still be restored. The caller holds s.mu.
func (s *Server) undeletable(uniqueID string) *account {
	if a, ok := s.deleted[uniqueID]; ok && s.now().Sub(a.deleted) < undeleteWindow {
		return a
	}
	return nil
}

func (s *Server) undelete(c *call) (any, *apiError) {
	if !isUniqueID(c.account) {
		return nil, invalid("squall: undelete takes the account's unique ID, not %s", c.account)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purge()
	if _, err := s.find(c); err == nil {
		return nil, failedPrecondition("Service account %s is not deleted.", c.accountName())
	}
	a, err := s.resolve(c, s.undeletable)
	if err != nil {
		return nil, err
	}
	if _, taken := s.accounts[a.Email]; taken {
		return nil, failedPrecondition("Service account %s cannot be undeleted: another account has its email %s.", c.accountName(), a.Email)
	}
	delete(s.deleted, a.UniqueID)
	a.deleted = time.Time{}
	s.accounts[a.Email], s.byUniqueID[a.UniqueID] = a, a
	return struct {
		RestoredAccount ServiceAccount `json:"restoredAccount"`
	}{a.ServiceAccount}, nil
}

func (s *Server) enable(c *call) (any, *apiError) {
	return s.setDisabled(c, false)
}

func (s *Server) disable(c *call) (any, *apiError) {
	return s.setDisabled(c, true)
}

func (s *Server) setDisabled(c *call, disabled bool) (any, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.find(c)
	if err != nil {
		return nil, err
	}
	a.Disabled = disabled
	return struct{}{}, nil
}
