package sagemaker

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const appDeleted = "Deleted"

var appStatuses = []string{appDeleted, statusDeleting, statusFailed, statusInService, statusPending}

// App is an app a user profile or space runs. The API cannot create one;
// [Server.PutApp] sets one up.
type App struct {
	// Region is where the app's domain is. The server sets it.
	Region   string
	DomainID string
	// UserProfileName or SpaceName, exactly one, names what runs the app.
	UserProfileName string
	SpaceName       string
	AppType         string
	AppName         string
	AppARN          string
	// Status is InService unless set. Pending settles in InService as lists
	// see it; DeleteApp makes it Deleting, which settles in Deleted.
	Status        string
	FailureReason string
	// InstanceType is the ResourceSpec's instance type, if set.
	InstanceType string
	Tags         map[string]string
	CreationTime time.Time

	seq     uint64
	wait    int
	failure string
}

func (a *App) clone() App {
	c := *a
	c.Tags = maps.Clone(a.Tags)
	return c
}

// live reports whether a holds its user profile, space or domain from being deleted.
func (a *App) live() bool {
	return a.Status == statusPending || a.Status == statusInService || a.Status == statusDeleting
}

func appKey(domainID, profile, space, appType, name string) string {
	owner := "user/" + profile
	if space != "" {
		owner = "space/" + space
	}
	return domainID + "/" + owner + "/" + appType + "/" + name
}

func appPath(domainID, profile, space, appType, name string) string {
	return "app/" + domainID + "/" + cmp.Or(profile, space) + "/" + strings.ToLower(appType) + "/" + name
}

type listAppsInput struct {
	DomainIdEquals        *string
	MaxResults            *int32
	NextToken             *string
	SortBy                *string
	SortOrder             *string
	SpaceNameEquals       *string
	UserProfileNameEquals *string
}

type appDetailsJSON struct {
	AppName      string
	AppType      string
	CreationTime epoch
	DomainId     string
	ResourceSpec *struct {
		InstanceType string
	} `json:",omitempty"`
	SpaceName       string `json:",omitempty"`
	Status          string
	UserProfileName string `json:",omitempty"`
}

type listAppsOutput struct {
	Apps      []appDetailsJSON
	NextToken *string `json:",omitempty"`
}

type deleteAppInput struct {
	AppName         *string
	AppType         *string
	DomainId        *string
	SpaceName       *string
	UserProfileName *string
}

func (in *deleteAppInput) path() string {
	return appPath(deref(in.DomainId), deref(in.UserProfileName), deref(in.SpaceName), deref(in.AppType), deref(in.AppName))
}

// PutApp stores a in region as if it had been created, replacing an app of
// the same type and name for the same user profile or space, and returns it
// as stored. Its domain must exist and not be deleting, and it must name
// exactly one of a user profile or a space of the domain.
func (s *Server) PutApp(region string, a App) (App, error) {
	if !nameFormat.re.MatchString(a.AppName) {
		return App{}, fmt.Errorf("sagemaker: app name %q is not valid", a.AppName)
	}
	if !slices.Contains(appTypes, a.AppType) {
		return App{}, fmt.Errorf("sagemaker: app type %q is not valid", a.AppType)
	}
	a.Status = cmp.Or(a.Status, statusInService)
	if !slices.Contains(appStatuses, a.Status) {
		return App{}, fmt.Errorf("sagemaker: app status %q is not valid", a.Status)
	}
	if (a.UserProfileName == "") == (a.SpaceName == "") {
		return App{}, fmt.Errorf("sagemaker: app %s must name exactly one of a user profile or a space", a.AppName)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(region)
	if err := s.liveDomain(rs, region, a.DomainID); err != nil {
		return App{}, err
	}
	if a.UserProfileName != "" {
		if _, ok := rs.profiles[profileKey(a.DomainID, a.UserProfileName)]; !ok {
			return App{}, fmt.Errorf("user profile %s in domain %s: %w", a.UserProfileName, a.DomainID, ErrNotFound)
		}
	} else if _, ok := rs.spaces[profileKey(a.DomainID, a.SpaceName)]; !ok {
		return App{}, fmt.Errorf("space %s in domain %s: %w", a.SpaceName, a.DomainID, ErrNotFound)
	}
	a.Region = region
	a.AppARN = s.arn(region, appPath(a.DomainID, a.UserProfileName, a.SpaceName, a.AppType, a.AppName))
	a.CreationTime = cmp.Or(a.CreationTime, now())
	a.Tags = maps.Clone(a.Tags)
	a.seq, a.wait, a.failure = s.next(), s.hold(), ""
	rs.apps[appKey(a.DomainID, a.UserProfileName, a.SpaceName, a.AppType, a.AppName)] = &a
	return a.clone(), nil
}

func (s *Server) advanceApp(a *App) {
	if (a.Status == statusPending || a.Status == statusDeleting) && s.due(&a.wait) {
		a.settle()
	}
}

// settle completes a's creation or deletion.
func (a *App) settle() {
	switch a.Status {
	case statusPending:
		a.Status = statusInService
	case statusDeleting:
		a.Status = appDeleted
		if a.failure != "" {
			a.Status, a.FailureReason = statusFailed, a.failure
		}
	default:
		return
	}
	a.wait, a.failure = 0, ""
}

func (s *Server) listApps(c *call, in *listAppsInput) (any, *apiError) {
	var v violations
	v.str(in.DomainIdEquals, "domainIdEquals", domainIDFormat, false)
	v.str(in.UserProfileNameEquals, "userProfileNameEquals", nameFormat, false)
	v.str(in.SpaceNameEquals, "spaceNameEquals", nameFormat, false)
	v.enum(in.SortBy, "sortBy", []string{"CreationTime"}, false)
	p, err := pagingOf(&v, pageInput{in.MaxResults, in.NextToken, in.SortOrder}, "Ascending")
	if err := v.err(); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	if in.UserProfileNameEquals != nil && in.SpaceNameEquals != nil {
		return nil, validationError("UserProfileNameEquals and SpaceNameEquals cannot both be set.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	var matched []*App
	for _, a := range rs.apps {
		if (in.DomainIdEquals == nil || a.DomainID == *in.DomainIdEquals) &&
			(in.UserProfileNameEquals == nil || a.UserProfileName == *in.UserProfileNameEquals) &&
			(in.SpaceNameEquals == nil || a.SpaceName == *in.SpaceNameEquals) {
			s.advanceApp(a)
			matched = append(matched, a)
		}
	}
	page, next := paginate(matched, func(a *App) sortKey { return timeKey(a.CreationTime, a.seq) }, p)
	out := listAppsOutput{Apps: []appDetailsJSON{}, NextToken: next}
	for _, a := range page {
		d := appDetailsJSON{
			AppName: a.AppName, AppType: a.AppType, CreationTime: epoch(a.CreationTime), DomainId: a.DomainID,
			SpaceName: a.SpaceName, Status: a.Status, UserProfileName: a.UserProfileName,
		}
		if a.InstanceType != "" {
			d.ResourceSpec = &struct{ InstanceType string }{a.InstanceType}
		}
		out.Apps = append(out.Apps, d)
	}
	return out, nil
}

func (s *Server) deleteApp(c *call, in *deleteAppInput) (any, *apiError) {
	var v violations
	v.str(in.DomainId, "domainId", domainIDFormat, true)
	v.enum(in.AppType, "appType", appTypes, true)
	v.str(in.AppName, "appName", nameFormat, true)
	v.str(in.UserProfileName, "userProfileName", nameFormat, false)
	v.str(in.SpaceName, "spaceName", nameFormat, false)
	if err := v.err(); err != nil {
		return nil, err
	}
	if (in.UserProfileName == nil) == (in.SpaceName == nil) {
		return nil, validationError("Exactly one of UserProfileName and SpaceName must be set.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	arn := s.arn(c.region, in.path())
	a, ok := rs.apps[appKey(*in.DomainId, deref(in.UserProfileName), deref(in.SpaceName), *in.AppType, *in.AppName)]
	switch {
	case !ok:
		return nil, notFound("App %s does not exist.", arn)
	case a.Status == appDeleted:
		return nil, notFound("App %s has already been deleted.", arn)
	case a.Status == statusFailed:
		return nil, notFound("App %s previously failed and was automatically deleted.", arn)
	case a.Status == statusDeleting:
		return struct{}{}, nil
	}
	a.Status, a.FailureReason = statusDeleting, ""
	a.wait, a.failure = s.hold(), c.failure
	return struct{}{}, nil
}

// Apps returns every app the server holds, deleted ones included, ordered
// by region and creation.
func (s *Server) Apps() []App {
	s.mu.Lock()
	defer s.mu.Unlock()
	return collect(s, func(rs *regionState) map[string]*App { return rs.apps }, func(a *App) uint64 { return a.seq }, (*App).clone)
}

// ForgetDeletedApps removes every app in the Deleted state, as SageMaker
// stops listing deleted apps some time after they are deleted.
func (s *Server) ForgetDeletedApps() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rs := range s.regions {
		maps.DeleteFunc(rs.apps, func(_ string, a *App) bool { return a.Status == appDeleted })
	}
}
