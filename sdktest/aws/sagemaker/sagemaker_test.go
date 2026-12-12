package sagemaker_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awssm "github.com/aws/aws-sdk-go-v2/service/sagemaker"
	"github.com/aws/aws-sdk-go-v2/service/sagemaker/types"

	"github.com/parallelworks/squall/aws/sagemaker"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
	"github.com/parallelworks/squall/sdktest/internal/sdkhttp"
)

const (
	region = "us-east-1"
	role   = "arn:aws:iam::123456789012:role/studio-execution"
)

func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// newClient returns a client for s that does not retry, so each call is one request.
func newClient(t *testing.T, s *sagemaker.Server) *awssm.Client {
	t.Helper()
	return awssm.NewFromConfig(aws.Config{
		Region:           region,
		BaseEndpoint:     aws.String(serve(t, s)),
		Credentials:      credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""),
		HTTPClient:       sdkhttp.CopyBodies(awshttp.NewBuildableClient()),
		RetryMaxAttempts: 1,
	})
}

// domainInput is a create as code that sets up Studio for one user sends it.
func domainInput(name, session string) *awssm.CreateDomainInput {
	return &awssm.CreateDomainInput{
		DomainName: aws.String(name),
		AuthMode:   types.AuthModeIam,
		DefaultUserSettings: &types.UserSettings{
			ExecutionRole:   aws.String(role),
			SecurityGroups:  []string{"sg-0a1"},
			StudioWebPortal: types.StudioWebPortalEnabled,
			JupyterServerAppSettings: &types.JupyterServerAppSettings{
				DefaultResourceSpec: &types.ResourceSpec{InstanceType: "system"},
			},
			RStudioServerProAppSettings: &types.RStudioServerProAppSettings{
				AccessStatus: types.RStudioServerProAccessStatusEnabled,
				UserGroup:    types.RStudioServerProUserGroupAdmin,
			},
			RSessionAppSettings: &types.RSessionAppSettings{
				DefaultResourceSpec: &types.ResourceSpec{InstanceType: "ml.t3.medium"},
			},
		},
		DomainSettings: &types.DomainSettings{SecurityGroupIds: []string{"sg-0a1"}},
		SubnetIds:      []string{"subnet-0a1", "subnet-0b2"},
		VpcId:          aws.String("vpc-0a1"),
		Tags:           []types.Tag{{Key: aws.String("SessionID"), Value: aws.String(session)}},
		TagPropagation: types.TagPropagationEnabled,
	}
}

func createDomain(t *testing.T, c *awssm.Client, name, session string) string {
	t.Helper()
	out, err := c.CreateDomain(t.Context(), domainInput(name, session))
	if err != nil {
		t.Fatalf("CreateDomain: %v", err)
	}
	return aws.ToString(out.DomainId)
}

func describeDomain(t *testing.T, c *awssm.Client, id string) *awssm.DescribeDomainOutput {
	t.Helper()
	out, err := c.DescribeDomain(t.Context(), &awssm.DescribeDomainInput{DomainId: aws.String(id)})
	if err != nil {
		t.Fatalf("DescribeDomain: %v", err)
	}
	return out
}

func createProfile(t *testing.T, c *awssm.Client, domainID, name string) {
	t.Helper()
	_, err := c.CreateUserProfile(t.Context(), &awssm.CreateUserProfileInput{
		DomainId:        aws.String(domainID),
		UserProfileName: aws.String(name),
		UserSettings:    &types.UserSettings{ExecutionRole: aws.String(role), StudioWebPortal: types.StudioWebPortalEnabled},
	})
	if err != nil {
		t.Fatalf("CreateUserProfile: %v", err)
	}
}

func TestDomainComesIntoServiceAndDescribesWhatWasSent(t *testing.T) {
	s := sagemaker.New(sagemaker.WithSettleAfter(1))
	c := newClient(t, s)
	out, err := c.CreateDomain(t.Context(), domainInput("alice-ws-net", "rec-1"))
	if err != nil {
		t.Fatalf("CreateDomain: %v", err)
	}
	id := aws.ToString(out.DomainId)
	if aws.ToString(out.DomainArn) != "arn:aws:sagemaker:us-east-1:123456789012:domain/"+id ||
		aws.ToString(out.Url) != "https://"+id+".studio.us-east-1.sagemaker.aws" {
		t.Fatalf("CreateDomain = %s %s", aws.ToString(out.DomainArn), aws.ToString(out.Url))
	}
	if got := describeDomain(t, c, id).Status; got != types.DomainStatusPending {
		t.Fatalf("first describe = %s, want Pending", got)
	}
	d := describeDomain(t, c, id)
	if d.Status != types.DomainStatusInService {
		t.Fatalf("second describe = %s, want InService", d.Status)
	}
	if !strings.HasPrefix(aws.ToString(d.HomeEfsFileSystemId), "fs-") || !strings.HasPrefix(aws.ToString(d.SecurityGroupIdForDomainBoundary), "sg-") {
		t.Errorf("file system %q, security group %q", aws.ToString(d.HomeEfsFileSystemId), aws.ToString(d.SecurityGroupIdForDomainBoundary))
	}
	if aws.ToString(d.DefaultUserSettings.ExecutionRole) != role || !slices.Equal(d.DefaultUserSettings.SecurityGroups, []string{"sg-0a1"}) ||
		d.DefaultUserSettings.RStudioServerProAppSettings.UserGroup != types.RStudioServerProUserGroupAdmin {
		t.Errorf("DefaultUserSettings = %+v", d.DefaultUserSettings)
	}
	if d.AuthMode != types.AuthModeIam || d.AppNetworkAccessType != types.AppNetworkAccessTypePublicInternetOnly ||
		d.TagPropagation != types.TagPropagationEnabled || aws.ToString(d.VpcId) != "vpc-0a1" || len(d.SubnetIds) != 2 ||
		!slices.Equal(d.DomainSettings.SecurityGroupIds, []string{"sg-0a1"}) || d.CreationTime == nil {
		t.Errorf("DescribeDomain = %+v", d)
	}
	tags, err := c.ListTags(t.Context(), &awssm.ListTagsInput{ResourceArn: out.DomainArn})
	if err != nil || len(tags.Tags) != 1 || aws.ToString(tags.Tags[0].Key) != "SessionID" || aws.ToString(tags.Tags[0].Value) != "rec-1" {
		t.Fatalf("ListTags = %+v, %v", tags, err)
	}
}

func TestSettleHoldsATransitionUntilCalled(t *testing.T) {
	s := sagemaker.New(sagemaker.WithSettleAfter(-1))
	c := newClient(t, s)
	id := createDomain(t, c, "held", "rec-1")
	for range 3 {
		if got := describeDomain(t, c, id).Status; got != types.DomainStatusPending {
			t.Fatalf("describe = %s, want Pending", got)
		}
	}
	_, err := c.CreateUserProfile(t.Context(), &awssm.CreateUserProfileInput{DomainId: aws.String(id), UserProfileName: aws.String("early")})
	if sdkerr.AWSCode(err) != "ValidationException" {
		t.Fatalf("CreateUserProfile in a pending domain = %v, want ValidationException", err)
	}
	s.Settle()
	if got := describeDomain(t, c, id).Status; got != types.DomainStatusInService {
		t.Fatalf("describe after Settle = %s, want InService", got)
	}
	if _, err := c.DeleteDomain(t.Context(), &awssm.DeleteDomainInput{DomainId: aws.String(id)}); err != nil {
		t.Fatalf("DeleteDomain: %v", err)
	}
	if got := describeDomain(t, c, id).Status; got != types.DomainStatusDeleting {
		t.Fatalf("describe = %s, want Deleting", got)
	}
	s.Settle()
	_, err = c.DescribeDomain(t.Context(), &awssm.DescribeDomainInput{DomainId: aws.String(id)})
	if _, ok := errors.AsType[*types.ResourceNotFound](err); !ok {
		t.Fatalf("describe a deleted domain = %v, want ResourceNotFound", err)
	}
}

func TestListDomainsPagesAndFindsADomainByItsTag(t *testing.T) {
	c := newClient(t, sagemaker.New())
	for i := range 5 {
		createDomain(t, c, "shared-name", []string{"rec-1", "rec-2", "rec-3", "rec-4", "rec-5"}[i])
	}
	var found []string
	pages := 0
	p := awssm.NewListDomainsPaginator(c, &awssm.ListDomainsInput{MaxResults: aws.Int32(2)})
	for p.HasMorePages() {
		out, err := p.NextPage(t.Context())
		if err != nil {
			t.Fatalf("ListDomains: %v", err)
		}
		pages++
		for _, d := range out.Domains {
			tags, err := c.ListTags(t.Context(), &awssm.ListTagsInput{ResourceArn: d.DomainArn})
			if err != nil {
				t.Fatalf("ListTags: %v", err)
			}
			if aws.ToString(tags.Tags[0].Value) == "rec-4" {
				found = append(found, aws.ToString(d.DomainId))
			}
		}
	}
	if pages != 3 || !slices.Equal(found, []string{"d-000000000004"}) {
		t.Fatalf("pages = %d, found = %v", pages, found)
	}
}

func TestUserProfileLifecycle(t *testing.T) {
	s := sagemaker.New()
	c := newClient(t, s)
	id := createDomain(t, c, "profiles", "rec-1")
	describeDomain(t, c, id)
	for _, name := range []string{"default-user", "second", "third"} {
		createProfile(t, c, id, name)
	}
	_, err := c.CreateUserProfile(t.Context(), &awssm.CreateUserProfileInput{DomainId: aws.String(id), UserProfileName: aws.String("second")})
	if e, ok := errors.AsType[*types.ResourceInUse](err); !ok || !strings.Contains(e.ErrorMessage(), "already exists") {
		t.Fatalf("CreateUserProfile again = %v, want ResourceInUse", err)
	}
	p, err := c.DescribeUserProfile(t.Context(), &awssm.DescribeUserProfileInput{DomainId: aws.String(id), UserProfileName: aws.String("default-user")})
	if err != nil || p.Status != types.UserProfileStatusInService || aws.ToString(p.UserSettings.ExecutionRole) != role ||
		aws.ToString(p.HomeEfsFileSystemUid) != "200001" {
		t.Fatalf("DescribeUserProfile = %+v, %v", p, err)
	}
	var names []string
	in := &awssm.ListUserProfilesInput{DomainIdEquals: aws.String(id), MaxResults: aws.Int32(2)}
	for {
		out, err := c.ListUserProfiles(t.Context(), in)
		if err != nil {
			t.Fatalf("ListUserProfiles: %v", err)
		}
		for _, up := range out.UserProfiles {
			names = append(names, aws.ToString(up.UserProfileName))
		}
		if out.NextToken == nil {
			break
		}
		in.NextToken = out.NextToken
	}
	if !slices.Equal(names, []string{"default-user", "second", "third"}) {
		t.Fatalf("ListUserProfiles = %v, want creation order", names)
	}
	other, err := c.ListUserProfiles(t.Context(), &awssm.ListUserProfilesInput{DomainIdEquals: aws.String("d-ffffffffffff")})
	if err != nil || len(other.UserProfiles) != 0 {
		t.Fatalf("ListUserProfiles of another domain = %+v, %v", other, err)
	}
	if _, err := c.DeleteUserProfile(t.Context(), &awssm.DeleteUserProfileInput{DomainId: aws.String(id), UserProfileName: aws.String("third")}); err != nil {
		t.Fatalf("DeleteUserProfile: %v", err)
	}
	_, err = c.DescribeUserProfile(t.Context(), &awssm.DescribeUserProfileInput{DomainId: aws.String(id), UserProfileName: aws.String("third")})
	if _, ok := errors.AsType[*types.ResourceNotFound](err); !ok {
		t.Fatalf("DescribeUserProfile of a deleted profile = %v, want ResourceNotFound", err)
	}
}

func TestTeardownMustGoAppsFirst(t *testing.T) {
	s := sagemaker.New()
	c := newClient(t, s)
	id := createDomain(t, c, "teardown", "rec-1")
	describeDomain(t, c, id)
	createProfile(t, c, id, "default-user")
	if _, err := s.PutSpace(region, sagemaker.Space{DomainID: id, SpaceName: "canvas-space", OwnerUserProfileName: "default-user", SharingType: "Private"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutApp(region, sagemaker.App{DomainID: id, UserProfileName: "default-user", AppType: "JupyterServer", AppName: "default"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutApp(region, sagemaker.App{DomainID: id, SpaceName: "canvas-space", AppType: "Canvas", AppName: "default", InstanceType: "ml.t3.medium"}); err != nil {
		t.Fatal(err)
	}

	_, err := c.DeleteDomain(t.Context(), &awssm.DeleteDomainInput{DomainId: aws.String(id)})
	if _, ok := errors.AsType[*types.ResourceInUse](err); !ok {
		t.Fatalf("DeleteDomain with profiles = %v, want ResourceInUse", err)
	}
	_, err = c.DeleteUserProfile(t.Context(), &awssm.DeleteUserProfileInput{DomainId: aws.String(id), UserProfileName: aws.String("default-user")})
	if _, ok := errors.AsType[*types.ResourceInUse](err); !ok {
		t.Fatalf("DeleteUserProfile with an app = %v, want ResourceInUse", err)
	}
	_, err = c.DeleteSpace(t.Context(), &awssm.DeleteSpaceInput{DomainId: aws.String(id), SpaceName: aws.String("canvas-space")})
	if _, ok := errors.AsType[*types.ResourceInUse](err); !ok {
		t.Fatalf("DeleteSpace with an app = %v, want ResourceInUse", err)
	}

	apps, err := c.ListApps(t.Context(), &awssm.ListAppsInput{DomainIdEquals: aws.String(id), MaxResults: aws.Int32(100)})
	if err != nil || len(apps.Apps) != 2 {
		t.Fatalf("ListApps = %+v, %v", apps, err)
	}
	for _, a := range apps.Apps {
		if _, err := c.DeleteApp(t.Context(), &awssm.DeleteAppInput{
			DomainId: a.DomainId, AppType: a.AppType, AppName: a.AppName, UserProfileName: a.UserProfileName, SpaceName: a.SpaceName,
		}); err != nil {
			t.Fatalf("DeleteApp %s: %v", aws.ToString(a.AppName), err)
		}
	}
	apps, err = c.ListApps(t.Context(), &awssm.ListAppsInput{DomainIdEquals: aws.String(id)})
	if err != nil || len(apps.Apps) != 2 || apps.Apps[0].Status != types.AppStatusDeleted || apps.Apps[1].Status != types.AppStatusDeleted {
		t.Fatalf("ListApps after deleting = %+v, %v, want both listed as Deleted", apps, err)
	}
	_, err = c.DeleteApp(t.Context(), &awssm.DeleteAppInput{DomainId: aws.String(id), AppType: types.AppTypeJupyterServer, AppName: aws.String("default"), UserProfileName: aws.String("default-user")})
	if e, ok := errors.AsType[*types.ResourceNotFound](err); !ok || !strings.Contains(e.ErrorMessage(), "has already been deleted") {
		t.Fatalf("DeleteApp again = %v, want ResourceNotFound", err)
	}

	if _, err := c.DeleteSpace(t.Context(), &awssm.DeleteSpaceInput{DomainId: aws.String(id), SpaceName: aws.String("canvas-space")}); err != nil {
		t.Fatalf("DeleteSpace: %v", err)
	}
	_, err = c.DeleteUserProfile(t.Context(), &awssm.DeleteUserProfileInput{DomainId: aws.String(id), UserProfileName: aws.String("default-user")})
	if _, ok := errors.AsType[*types.ResourceInUse](err); !ok {
		t.Fatalf("DeleteUserProfile owning a deleting space = %v, want ResourceInUse", err)
	}
	spaces, err := c.ListSpaces(t.Context(), &awssm.ListSpacesInput{DomainIdEquals: aws.String(id)})
	if err != nil || len(spaces.Spaces) != 0 {
		t.Fatalf("ListSpaces = %+v, %v", spaces, err)
	}
	if _, err := c.DeleteUserProfile(t.Context(), &awssm.DeleteUserProfileInput{DomainId: aws.String(id), UserProfileName: aws.String("default-user")}); err != nil {
		t.Fatalf("DeleteUserProfile: %v", err)
	}
	if _, err := c.ListUserProfiles(t.Context(), &awssm.ListUserProfilesInput{DomainIdEquals: aws.String(id)}); err != nil {
		t.Fatalf("ListUserProfiles: %v", err)
	}
	if _, err := c.DeleteDomain(t.Context(), &awssm.DeleteDomainInput{DomainId: aws.String(id)}); err != nil {
		t.Fatalf("DeleteDomain: %v", err)
	}
	_, err = c.DescribeDomain(t.Context(), &awssm.DescribeDomainInput{DomainId: aws.String(id)})
	if _, ok := errors.AsType[*types.ResourceNotFound](err); !ok {
		t.Fatalf("DescribeDomain = %v, want ResourceNotFound", err)
	}
	if apps := s.Apps(); len(apps) != 0 {
		t.Errorf("Apps() = %+v, want none once the domain is gone", apps)
	}
	if fs := s.RetainedFileSystems(); len(fs) != 1 || fs[0].DomainID != id {
		t.Errorf("RetainedFileSystems() = %+v, want the domain's home file system", fs)
	}
}

func TestRetentionPolicyDeleteLeavesNoFileSystem(t *testing.T) {
	s := sagemaker.New()
	c := newClient(t, s)
	id := createDomain(t, c, "gone", "rec-1")
	if _, err := c.DeleteDomain(t.Context(), &awssm.DeleteDomainInput{
		DomainId:        aws.String(id),
		RetentionPolicy: &types.RetentionPolicy{HomeEfsFileSystem: types.RetentionTypeDelete},
	}); err != nil {
		t.Fatalf("DeleteDomain: %v", err)
	}
	if d, ok := s.LookupDomain(region, id); !ok || d.Status != "Deleting" || d.RetentionPolicy != "Delete" {
		t.Fatalf("LookupDomain = %+v, %v", d, ok)
	}
	if _, err := c.ListDomains(t.Context(), &awssm.ListDomainsInput{}); err != nil {
		t.Fatal(err)
	}
	if fs := s.RetainedFileSystems(); len(fs) != 0 {
		t.Fatalf("RetainedFileSystems() = %+v, want none", fs)
	}
}

// teardown deletes everything of a domain the way a resilient cleanup does:
// it lists what remains, deletes it in dependency order, and tries again
// until nothing remains, tolerating ResourceInUse from what is still going.
func teardown(t *testing.T, c *awssm.Client, domainID string) {
	t.Helper()
	ctx := t.Context()
	const maxRounds = 20
	for range maxRounds {
		remaining := 0
		_, err := c.DescribeDomain(ctx, &awssm.DescribeDomainInput{DomainId: aws.String(domainID)})
		if _, ok := errors.AsType[*types.ResourceNotFound](err); ok {
			return
		} else if err != nil {
			t.Fatalf("DescribeDomain: %v", err)
		}
		apps, err := c.ListApps(ctx, &awssm.ListAppsInput{DomainIdEquals: aws.String(domainID), MaxResults: aws.Int32(100)})
		if err != nil {
			t.Fatalf("ListApps: %v", err)
		}
		for _, a := range apps.Apps {
			if a.Status == types.AppStatusDeleted || a.Status == types.AppStatusFailed {
				continue
			}
			remaining++
			_, _ = c.DeleteApp(ctx, &awssm.DeleteAppInput{DomainId: a.DomainId, AppType: a.AppType, AppName: a.AppName, UserProfileName: a.UserProfileName, SpaceName: a.SpaceName})
		}
		spaces, err := c.ListSpaces(ctx, &awssm.ListSpacesInput{DomainIdEquals: aws.String(domainID), MaxResults: aws.Int32(100)})
		if err != nil {
			t.Fatalf("ListSpaces: %v", err)
		}
		for _, sp := range spaces.Spaces {
			remaining++
			_, _ = c.DeleteSpace(ctx, &awssm.DeleteSpaceInput{DomainId: sp.DomainId, SpaceName: sp.SpaceName})
		}
		profiles, err := c.ListUserProfiles(ctx, &awssm.ListUserProfilesInput{DomainIdEquals: aws.String(domainID), MaxResults: aws.Int32(100)})
		if err != nil {
			t.Fatalf("ListUserProfiles: %v", err)
		}
		for _, p := range profiles.UserProfiles {
			remaining++
			_, _ = c.DeleteUserProfile(ctx, &awssm.DeleteUserProfileInput{DomainId: p.DomainId, UserProfileName: p.UserProfileName})
		}
		_, err = c.DeleteDomain(ctx, &awssm.DeleteDomainInput{DomainId: aws.String(domainID)})
		if _, ok := errors.AsType[*types.ResourceInUse](err); !ok && err != nil {
			t.Fatalf("DeleteDomain: %v", err)
		}
		if remaining > 0 && err == nil {
			t.Fatalf("DeleteDomain succeeded while %d resources remained", remaining)
		}
	}
	t.Fatalf("domain %s still exists after %d rounds", domainID, maxRounds)
}

func TestResilientTeardownConverges(t *testing.T) {
	for _, settle := range []int{0, 1} {
		s := sagemaker.New(sagemaker.WithSettleAfter(settle))
		c := newClient(t, s)
		id := createDomain(t, c, "converge", "rec-1")
		s.Settle()
		createProfile(t, c, id, "default-user")
		s.Settle()
		if _, err := s.PutSpace(region, sagemaker.Space{DomainID: id, SpaceName: "shared", SharingType: "Shared"}); err != nil {
			t.Fatal(err)
		}
		for _, a := range []sagemaker.App{
			{DomainID: id, UserProfileName: "default-user", AppType: "JupyterServer", AppName: "default"},
			{DomainID: id, UserProfileName: "default-user", AppType: "KernelGateway", AppName: "datascience-1-0-ml-t3-medium", Status: "Pending"},
			{DomainID: id, SpaceName: "shared", AppType: "JupyterLab", AppName: "default"},
			{DomainID: id, UserProfileName: "default-user", AppType: "JupyterServer", AppName: "old", Status: "Deleted"},
		} {
			if _, err := s.PutApp(region, a); err != nil {
				t.Fatal(err)
			}
		}
		teardown(t, c, id)
		if len(s.Domains()) != 0 || len(s.UserProfiles()) != 0 || len(s.Spaces()) != 0 || len(s.Apps()) != 0 {
			t.Fatalf("settle %d: left %+v %+v %+v %+v", settle, s.Domains(), s.UserProfiles(), s.Spaces(), s.Apps())
		}
	}
}

func TestHostingResourcesListedAndDeleted(t *testing.T) {
	s := sagemaker.New()
	c := newClient(t, s)
	mine := map[string]string{"DomainId": "d-000000000001"}
	for i, name := range []string{"ep-a", "ep-b", "ep-c"} {
		tags := mine
		if i == 1 {
			tags = map[string]string{"DomainId": "d-other"}
		}
		if _, err := s.PutEndpoint(region, sagemaker.Endpoint{EndpointName: name, Tags: tags}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.PutFeatureGroup(region, sagemaker.FeatureGroup{FeatureGroupName: "Features_1", OfflineStoreStatus: "Active", Tags: mine}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutMonitoringSchedule(region, sagemaker.MonitoringSchedule{MonitoringScheduleName: "drift", EndpointName: "ep-a", MonitoringType: "DataQuality", Tags: mine}); err != nil {
		t.Fatal(err)
	}

	var owned []string
	p := awssm.NewListEndpointsPaginator(c, &awssm.ListEndpointsInput{MaxResults: aws.Int32(2)})
	for p.HasMorePages() {
		out, err := p.NextPage(t.Context())
		if err != nil {
			t.Fatalf("ListEndpoints: %v", err)
		}
		for _, e := range out.Endpoints {
			tags, err := c.ListTags(t.Context(), &awssm.ListTagsInput{ResourceArn: e.EndpointArn})
			if err != nil {
				t.Fatalf("ListTags: %v", err)
			}
			if aws.ToString(tags.Tags[0].Value) == "d-000000000001" {
				owned = append(owned, aws.ToString(e.EndpointName))
			}
		}
	}
	if !slices.Equal(owned, []string{"ep-c", "ep-a"}) {
		t.Fatalf("owned endpoints = %v, want newest first", owned)
	}
	if _, err := c.DeleteEndpoint(t.Context(), &awssm.DeleteEndpointInput{EndpointName: aws.String("ep-a")}); err != nil {
		t.Fatalf("DeleteEndpoint: %v", err)
	}
	eps, err := c.ListEndpoints(t.Context(), &awssm.ListEndpointsInput{StatusEquals: types.EndpointStatusInService})
	if err != nil || len(eps.Endpoints) != 2 {
		t.Fatalf("ListEndpoints = %+v, %v", eps, err)
	}
	_, err = c.DeleteEndpoint(t.Context(), &awssm.DeleteEndpointInput{EndpointName: aws.String("ep-a")})
	if sdkerr.AWSCode(err) != "ValidationException" || !strings.Contains(err.Error(), "Could not find endpoint") {
		t.Fatalf("DeleteEndpoint of a deleted endpoint = %v, want ValidationException", err)
	}

	fgs, err := c.ListFeatureGroups(t.Context(), &awssm.ListFeatureGroupsInput{NameContains: aws.String("features")})
	if err != nil || len(fgs.FeatureGroupSummaries) != 1 || fgs.FeatureGroupSummaries[0].OfflineStoreStatus.Status != types.OfflineStoreStatusValueActive ||
		aws.ToString(fgs.FeatureGroupSummaries[0].FeatureGroupArn) != "arn:aws:sagemaker:us-east-1:123456789012:feature-group/features_1" {
		t.Fatalf("ListFeatureGroups = %+v, %v", fgs, err)
	}
	if _, err := c.DeleteFeatureGroup(t.Context(), &awssm.DeleteFeatureGroupInput{FeatureGroupName: aws.String("Features_1")}); err != nil {
		t.Fatalf("DeleteFeatureGroup: %v", err)
	}
	if _, err := c.DeleteFeatureGroup(t.Context(), &awssm.DeleteFeatureGroupInput{FeatureGroupName: aws.String("Features_1")}); err != nil {
		t.Fatalf("DeleteFeatureGroup while deleting = %v, want success", err)
	}
	if _, err := c.ListFeatureGroups(t.Context(), &awssm.ListFeatureGroupsInput{}); err != nil {
		t.Fatal(err)
	}
	_, err = c.DeleteFeatureGroup(t.Context(), &awssm.DeleteFeatureGroupInput{FeatureGroupName: aws.String("Features_1")})
	if _, ok := errors.AsType[*types.ResourceNotFound](err); !ok {
		t.Fatalf("DeleteFeatureGroup of a deleted group = %v, want ResourceNotFound", err)
	}

	ms, err := c.ListMonitoringSchedules(t.Context(), &awssm.ListMonitoringSchedulesInput{EndpointName: aws.String("ep-a")})
	if err != nil || len(ms.MonitoringScheduleSummaries) != 1 || ms.MonitoringScheduleSummaries[0].MonitoringScheduleStatus != types.ScheduleStatusScheduled {
		t.Fatalf("ListMonitoringSchedules = %+v, %v", ms, err)
	}
	if _, err := c.DeleteMonitoringSchedule(t.Context(), &awssm.DeleteMonitoringScheduleInput{MonitoringScheduleName: aws.String("drift")}); err != nil {
		t.Fatalf("DeleteMonitoringSchedule: %v", err)
	}
	if len(s.MonitoringSchedules()) != 0 {
		t.Fatalf("MonitoringSchedules() = %+v, want none", s.MonitoringSchedules())
	}
	_, err = c.ListTags(t.Context(), &awssm.ListTagsInput{ResourceArn: aws.String("arn:aws:sagemaker:us-east-1:123456789012:endpoint/nothing")})
	if sdkerr.AWSCode(err) != "ValidationException" {
		t.Fatalf("ListTags of nothing = %v, want ValidationException", err)
	}
}

func TestPresignedDomainURL(t *testing.T) {
	s := sagemaker.New()
	c := newClient(t, s)
	id := createDomain(t, c, "signed", "rec-1")
	describeDomain(t, c, id)
	_, err := c.CreatePresignedDomainUrl(t.Context(), &awssm.CreatePresignedDomainUrlInput{DomainId: aws.String(id), UserProfileName: aws.String("default-user")})
	if _, ok := errors.AsType[*types.ResourceNotFound](err); !ok {
		t.Fatalf("CreatePresignedDomainUrl without a profile = %v, want ResourceNotFound", err)
	}
	createProfile(t, c, id, "default-user")
	out, err := c.CreatePresignedDomainUrl(t.Context(), &awssm.CreatePresignedDomainUrlInput{
		DomainId: aws.String(id), UserProfileName: aws.String("default-user"), SessionExpirationDurationInSeconds: aws.Int32(43200),
	})
	if err != nil || !strings.HasPrefix(aws.ToString(out.AuthorizedUrl), "https://"+id+".studio.us-east-1.sagemaker.aws/auth?token=") {
		t.Fatalf("CreatePresignedDomainUrl = %+v, %v", out, err)
	}
	urls := s.PresignedURLs()
	if len(urls) != 1 || urls[0].URL != aws.ToString(out.AuthorizedUrl) || urls[0].SessionExpirationDurationInSeconds != 43200 || urls[0].ExpiresInSeconds != 300 {
		t.Fatalf("PresignedURLs() = %+v", urls)
	}
}

func TestFailedOperationsLeaveFailedResources(t *testing.T) {
	faults := fault.New().Add(
		fault.Rule{Method: "sagemaker.CreateDomain", Nth: 1, Fault: fault.FailOperation(500).WithMessage("No capacity for EFS in us-east-1a")},
		fault.Rule{Method: "sagemaker.DeleteDomain", Nth: 1, Fault: fault.FailOperation(500)},
	)
	s := sagemaker.New(sagemaker.WithFaults(faults))
	c := newClient(t, s)
	id := createDomain(t, c, "doomed", "rec-1")
	d := describeDomain(t, c, id)
	if d.Status != types.DomainStatusFailed || aws.ToString(d.FailureReason) != "No capacity for EFS in us-east-1a" {
		t.Fatalf("describe = %s %q, want Failed with the fault's message", d.Status, aws.ToString(d.FailureReason))
	}
	if _, err := c.DeleteDomain(t.Context(), &awssm.DeleteDomainInput{DomainId: aws.String(id)}); err != nil {
		t.Fatalf("DeleteDomain: %v", err)
	}
	if d := describeDomain(t, c, id); d.Status != types.DomainStatusDeleteFailed {
		t.Fatalf("describe = %s, want Delete_Failed", d.Status)
	}
	if _, err := c.DeleteDomain(t.Context(), &awssm.DeleteDomainInput{DomainId: aws.String(id)}); err != nil {
		t.Fatalf("DeleteDomain again: %v", err)
	}
	_, err := c.DescribeDomain(t.Context(), &awssm.DescribeDomainInput{DomainId: aws.String(id)})
	if _, ok := errors.AsType[*types.ResourceNotFound](err); !ok {
		t.Fatalf("describe = %v, want ResourceNotFound", err)
	}
}

func TestLostResponseLeavesTheDomainMade(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "sagemaker.CreateDomain", Nth: 1, Fault: fault.LoseResponse()})
	s := sagemaker.New(sagemaker.WithFaults(faults))
	c := newClient(t, s)
	if _, err := c.CreateDomain(t.Context(), domainInput("lost", "rec-1")); err == nil {
		t.Fatal("CreateDomain succeeded, want the lost response's error")
	}
	if _, err := c.CreateDomain(t.Context(), domainInput("lost", "rec-1")); err != nil {
		t.Fatalf("CreateDomain again: %v", err)
	}
	if domains := s.Domains(); len(domains) != 2 || domains[0].DomainName != domains[1].DomainName {
		t.Fatalf("Domains() = %+v, want two of the same name, as SageMaker makes", domains)
	}
}

func TestRoleCheckAndDomainLimit(t *testing.T) {
	var ready atomic.Bool
	s := sagemaker.New(sagemaker.WithRoleCheck(func(arn string) bool { return arn == role && ready.Load() }), sagemaker.WithDomainLimit(1))
	c := newClient(t, s)
	_, err := c.CreateDomain(t.Context(), domainInput("early", "rec-1"))
	if sdkerr.AWSCode(err) != "ValidationException" || !strings.Contains(err.Error(), "sts:AssumeRole") {
		t.Fatalf("CreateDomain before the role propagated = %v, want ValidationException naming sts:AssumeRole", err)
	}
	ready.Store(true)
	createDomain(t, c, "ready", "rec-1")
	_, err = c.CreateDomain(t.Context(), domainInput("second", "rec-2"))
	if e, ok := errors.AsType[*types.ResourceLimitExceeded](err); !ok || !strings.Contains(e.ErrorMessage(), "is 1 Domains") {
		t.Fatalf("CreateDomain past the limit = %v, want ResourceLimitExceeded", err)
	}
}
