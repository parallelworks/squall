package efs_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/parallelworks/squall/aws/efs"
	"github.com/parallelworks/squall/fault"
)

const (
	region = "us-east-1"
	auth   = "AWS4-HMAC-SHA256 Credential=AKID/20260101/us-east-1/elasticfilesystem/aws4_request, SignedHeaders=host, Signature=0"
)

// do sends one call straight to s and returns the status, error type and body.
func do(tb testing.TB, s *efs.Server, method, target, body string) (int, string, string) {
	tb.Helper()
	req := httptest.NewRequestWithContext(tb.Context(), method, target, strings.NewReader(body))
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, rec.Header().Get("X-Amzn-ErrorType"), rec.Body.String()
}

// state returns the lifecycle state the JSON body of a create or describe reports.
func state(tb testing.TB, body string) string {
	tb.Helper()
	var out struct {
		LifeCycleState string
		FileSystems    []struct{ LifeCycleState string }
		MountTargets   []struct{ LifeCycleState string }
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		tb.Fatalf("decode %s: %v", body, err)
	}
	switch {
	case len(out.FileSystems) == 1:
		return out.FileSystems[0].LifeCycleState
	case len(out.MountTargets) == 1:
		return out.MountTargets[0].LifeCycleState
	}
	return out.LifeCycleState
}

func create(tb testing.TB, s *efs.Server, token string) string {
	tb.Helper()
	code, typ, body := do(tb, s, http.MethodPost, "/2015-02-01/file-systems", `{"CreationToken": "`+token+`"}`)
	if code != http.StatusCreated {
		tb.Fatalf("create %s = %d %s %s", token, code, typ, body)
	}
	var out struct{ FileSystemId string }
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		tb.Fatal(err)
	}
	return out.FileSystemId
}

func TestErrorsUseTheEFSShape(t *testing.T) {
	s := efs.New()
	id := create(t, s, "token-1")
	code, typ, body := do(t, s, http.MethodPost, "/2015-02-01/file-systems", `{"CreationToken": "token-1", "ThroughputMode": "elastic"}`)
	want := `{"ErrorCode":"FileSystemAlreadyExists","Message":"File system '` + id + `' already exists with creation token 'token-1'","FileSystemId":"` + id + `"}`
	if code != http.StatusConflict || typ != "FileSystemAlreadyExists" || strings.TrimSpace(body) != want {
		t.Fatalf("create again = %d %s %s, want %s", code, typ, body, want)
	}
	code, typ, body = do(t, s, http.MethodGet, "/2015-02-01/file-systems?FileSystemId=fs-0123456789abcdef0", "")
	want = `{"ErrorCode":"FileSystemNotFound","Message":"File system 'fs-0123456789abcdef0' does not exist."}`
	if code != http.StatusNotFound || typ != "FileSystemNotFound" || strings.TrimSpace(body) != want {
		t.Fatalf("describe missing = %d %s %s", code, typ, body)
	}
}

func TestRequestsTheServerCannotRead(t *testing.T) {
	s := efs.New()
	id := create(t, s, "token-1")
	for _, tc := range []struct {
		name, method, target, body string
		status                     int
		code                       string
	}{
		{"an unimplemented operation", http.MethodPut, "/2015-02-01/file-systems/" + id, `{"ThroughputMode": "elastic"}`, http.StatusNotFound, "UnknownOperationException"},
		{"access points", http.MethodGet, "/2015-02-01/access-points", "", http.StatusNotFound, "UnknownOperationException"},
		{"another API version", http.MethodGet, "/2014-01-01/file-systems", "", http.StatusNotFound, "UnknownOperationException"},
		{"a sub-resource", http.MethodGet, "/2015-02-01/file-systems/" + id + "/policy", "", http.StatusNotFound, "UnknownOperationException"},
		{"an unknown query parameter", http.MethodGet, "/2015-02-01/file-systems?Filter=x", "", http.StatusBadRequest, "BadRequest"},
		{"malformed JSON", http.MethodPost, "/2015-02-01/file-systems", "{", http.StatusBadRequest, "BadRequest"},
		{"an unknown member", http.MethodPost, "/2015-02-01/file-systems", `{"CreationToken": "t", "Size": 1}`, http.StatusBadRequest, "BadRequest"},
		{"a body where none is taken", http.MethodDelete, "/2015-02-01/file-systems/" + id, `{"Force": true}`, http.StatusBadRequest, "BadRequest"},
		{"no creation token", http.MethodPost, "/2015-02-01/file-systems", `{}`, http.StatusBadRequest, "BadRequest"},
		{"a long creation token", http.MethodPost, "/2015-02-01/file-systems", `{"CreationToken": "` + strings.Repeat("t", 65) + `"}`, http.StatusBadRequest, "BadRequest"},
		{"a One Zone file system", http.MethodPost, "/2015-02-01/file-systems", `{"CreationToken": "t", "AvailabilityZoneName": "us-east-1a"}`, http.StatusBadRequest, "BadRequest"},
		{"an unknown mode", http.MethodPost, "/2015-02-01/file-systems", `{"CreationToken": "t", "ThroughputMode": "fast"}`, http.StatusBadRequest, "BadRequest"},
		{"provisioned without throughput", http.MethodPost, "/2015-02-01/file-systems", `{"CreationToken": "t", "ThroughputMode": "provisioned"}`, http.StatusBadRequest, "BadRequest"},
		{"throughput without provisioned", http.MethodPost, "/2015-02-01/file-systems", `{"CreationToken": "t", "ProvisionedThroughputInMibps": 10}`, http.StatusBadRequest, "BadRequest"},
		{"maxIO with elastic", http.MethodPost, "/2015-02-01/file-systems", `{"CreationToken": "t", "PerformanceMode": "maxIO", "ThroughputMode": "elastic"}`, http.StatusBadRequest, "BadRequest"},
		{"a key without encryption", http.MethodPost, "/2015-02-01/file-systems", `{"CreationToken": "t", "KmsKeyId": "alias/k"}`, http.StatusBadRequest, "BadRequest"},
		{"a reserved tag key", http.MethodPost, "/2015-02-01/file-systems", `{"CreationToken": "t", "Tags": [{"Key": "aws:x", "Value": "v"}]}`, http.StatusBadRequest, "BadRequest"},
		{"a repeated tag key", http.MethodPost, "/2015-02-01/file-systems", `{"CreationToken": "t", "Tags": [{"Key": "k", "Value": "1"}, {"Key": "k", "Value": "2"}]}`, http.StatusBadRequest, "BadRequest"},
		{"an ID and a token", http.MethodGet, "/2015-02-01/file-systems?FileSystemId=" + id + "&CreationToken=token-1", "", http.StatusBadRequest, "BadRequest"},
		{"a bad page size", http.MethodGet, "/2015-02-01/file-systems?MaxItems=0", "", http.StatusBadRequest, "BadRequest"},
		{"a bad marker", http.MethodGet, "/2015-02-01/file-systems?Marker=!", "", http.StatusBadRequest, "BadRequest"},
		{"an ARN of another service", http.MethodGet, "/2015-02-01/file-systems?FileSystemId=arn:aws:s3:::bucket", "", http.StatusBadRequest, "BadRequest"},
		{"mount targets of nothing", http.MethodGet, "/2015-02-01/mount-targets", "", http.StatusBadRequest, "BadRequest"},
		{"mount targets of two things", http.MethodGet, "/2015-02-01/mount-targets?FileSystemId=" + id + "&MountTargetId=fsmt-1", "", http.StatusBadRequest, "BadRequest"},
		{"an access point's mount targets", http.MethodGet, "/2015-02-01/mount-targets?AccessPointId=fsap-0123456789abcdef0", "", http.StatusNotFound, "AccessPointNotFound"},
		{"an IPv6 mount target", http.MethodPost, "/2015-02-01/mount-targets", `{"FileSystemId": "` + id + `", "SubnetId": "subnet-1", "IpAddressType": "DUAL_STACK"}`, http.StatusBadRequest, "BadRequest"},
		{"untag without keys", http.MethodDelete, "/2015-02-01/resource-tags/" + id, "", http.StatusBadRequest, "BadRequest"},
		{"tags of a mount target", http.MethodGet, "/2015-02-01/resource-tags/fsmt-0123456789abcdef0", "", http.StatusBadRequest, "BadRequest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, typ, body := do(t, s, tc.method, tc.target, tc.body)
			if code != tc.status || typ != tc.code {
				t.Fatalf("%s %s = %d %s %s, want %d %s", tc.method, tc.target, code, typ, body, tc.status, tc.code)
			}
		})
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/2015-02-01/file-systems", http.NoBody)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || rec.Header().Get("X-Amzn-ErrorType") != "MissingAuthenticationTokenException" {
		t.Fatalf("unsigned describe = %d %s", rec.Code, rec.Body)
	}
}

func TestAccountIDNamesTheOwnerAndARNs(t *testing.T) {
	s := efs.New(efs.WithAccountID("210987654321"))
	id := create(t, s, "token-1")
	code, typ, body := do(t, s, http.MethodGet, "/2015-02-01/file-systems?FileSystemId="+id, "")
	if code != http.StatusOK || !strings.Contains(body, `"OwnerId":"210987654321"`) ||
		!strings.Contains(body, `"FileSystemArn":"arn:aws:elasticfilesystem:us-east-1:210987654321:file-system/`+id+`"`) {
		t.Fatalf("describe = %d %s %s", code, typ, body)
	}
	other := "arn:aws:elasticfilesystem:us-east-1:123456789012:file-system/" + id
	if code, typ, body := do(t, s, http.MethodGet, "/2015-02-01/resource-tags/"+url.PathEscape(other), ""); code != http.StatusNotFound || typ != "FileSystemNotFound" {
		t.Fatalf("tags by another account's ARN = %d %s %s", code, typ, body)
	}
}

func TestResourcesAreKeptPerRegion(t *testing.T) {
	s := efs.New()
	id := create(t, s, "token-1")
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/2015-02-01/file-systems?FileSystemId="+id, http.NoBody)
	req.Header.Set("Authorization", strings.Replace(auth, region, "eu-west-1", 1))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("describe in another region = %d %s", rec.Code, rec.Body)
	}
	if _, ok := s.LookupFileSystem(region, id); !ok {
		t.Fatalf("LookupFileSystem(%s, %s) found nothing", region, id)
	}
}

func TestSettleAfterHoldsTransitions(t *testing.T) {
	s := efs.New(efs.WithSettleAfter(1))
	id := create(t, s, "token-1")
	describe := "/2015-02-01/file-systems?FileSystemId=" + id
	for i, want := range []string{"creating", "available", "available"} {
		if _, _, body := do(t, s, http.MethodGet, describe, ""); state(t, body) != want {
			t.Fatalf("describe %d = %s, want %s", i+1, body, want)
		}
	}
	if code, typ, body := do(t, s, http.MethodDelete, "/2015-02-01/file-systems/"+id, ""); code != http.StatusNoContent {
		t.Fatalf("delete = %d %s %s", code, typ, body)
	}
	if _, _, body := do(t, s, http.MethodGet, describe, ""); state(t, body) != "deleting" {
		t.Fatalf("describe after delete = %s", body)
	}
	if code, _, body := do(t, s, http.MethodGet, describe, ""); code != http.StatusNotFound {
		t.Fatalf("second describe after delete = %d %s", code, body)
	}

	held := efs.New(efs.WithSettleAfter(-1))
	id = create(t, held, "token-1")
	for range 3 {
		if _, _, body := do(t, held, http.MethodGet, "/2015-02-01/file-systems?CreationToken=token-1", ""); state(t, body) != "creating" {
			t.Fatalf("held describe = %s", body)
		}
	}
	held.Settle()
	if fs, _ := held.LookupFileSystem(region, id); fs.LifeCycleState != "available" {
		t.Fatalf("after Settle = %+v", fs)
	}
}

func TestFailOperationEndsInError(t *testing.T) {
	faults := fault.New().Add(
		fault.Rule{Method: "efs.CreateFileSystem", Nth: 1, Fault: fault.FailOperation(http.StatusInternalServerError)},
		fault.Rule{Method: "efs.DescribeFileSystems", Nth: 2, Fault: fault.FailOperation(http.StatusInternalServerError)},
	)
	s := efs.New(efs.WithFaults(faults))
	id := create(t, s, "token-1")
	if _, _, body := do(t, s, http.MethodGet, "/2015-02-01/file-systems?FileSystemId="+id, ""); state(t, body) != "error" {
		t.Fatalf("describe = %s, want the error state", body)
	}
	if code, typ, _ := do(t, s, http.MethodGet, "/2015-02-01/file-systems", ""); code != http.StatusInternalServerError || typ != "InternalServerError" {
		t.Fatalf("failed describe = %d %s, want it rejected", code, typ)
	}
}

func TestPutAndLookup(t *testing.T) {
	s := efs.New()
	if err := s.PutSubnet(region, efs.Subnet{SubnetID: "subnet-a", VPCID: "vpc-1", CIDRBlock: "10.0.0.7/28", AvailabilityZone: "us-east-1a"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSubnet(region, efs.Subnet{SubnetID: "subnet-v6", VPCID: "vpc-1", CIDRBlock: "2001:db8::/64", AvailabilityZone: "us-east-1b"}); err == nil {
		t.Error("PutSubnet took an IPv6 block")
	}
	fs, err := s.PutFileSystem(region, efs.FileSystem{LifeCycleState: "error", Encrypted: true, Tags: map[string]string{"Name": "scratch"}})
	if err != nil {
		t.Fatal(err)
	}
	if fs.FileSystemID == "" || fs.CreationToken == "" || fs.PerformanceMode != "generalPurpose" || fs.ThroughputMode != "bursting" ||
		fs.KmsKeyID != "arn:aws:kms:us-east-1:123456789012:alias/aws/elasticfilesystem" {
		t.Fatalf("PutFileSystem = %+v", fs)
	}
	if _, err := s.PutFileSystem(region, efs.FileSystem{CreationToken: fs.CreationToken}); err == nil {
		t.Error("PutFileSystem reused a creation token")
	}
	if _, err := s.PutFileSystem(region, efs.FileSystem{LifeCycleState: "updating"}); err == nil {
		t.Error("PutFileSystem took an unknown state")
	}

	var ips []string
	for i := range 11 {
		other, err := s.PutFileSystem(region, efs.FileSystem{})
		if err != nil {
			t.Fatal(err)
		}
		mt, err := s.PutMountTarget(region, efs.MountTarget{FileSystemID: other.FileSystemID, SubnetID: "subnet-a"})
		if err != nil {
			t.Fatalf("mount target %d: %v", i, err)
		}
		ips = append(ips, mt.IPAddress)
	}
	if ips[0] != "10.0.0.4" || ips[10] != "10.0.0.14" {
		t.Errorf("addresses = %v, want 10.0.0.4 to 10.0.0.14", ips)
	}
	if _, err := s.PutMountTarget(region, efs.MountTarget{FileSystemID: fs.FileSystemID, SubnetID: "subnet-a"}); err == nil ||
		!strings.Contains(err.Error(), "NoFreeAddressesInSubnet") {
		t.Errorf("mount target in a full subnet: %v", err)
	}
	if _, err := s.PutMountTarget(region, efs.MountTarget{FileSystemID: fs.FileSystemID, SubnetID: "subnet-b"}); err == nil ||
		!strings.Contains(err.Error(), "SubnetNotFound") {
		t.Errorf("mount target in an unknown subnet: %v", err)
	}
	if got := len(s.MountTargets()); got != 11 {
		t.Errorf("MountTargets() has %d, want 11", got)
	}
	if got := s.FileSystems(); len(got) != 12 || got[0].FileSystemID != fs.FileSystemID || got[0].Tags["Name"] != "scratch" {
		t.Errorf("FileSystems() = %+v", got)
	}
}

func TestSubnetLookup(t *testing.T) {
	var s *efs.Server
	s = efs.New(efs.WithSubnetLookup(func(region, id string) (efs.Subnet, bool) {
		// The server would deadlock here if it held its lock while asking.
		s.LookupFileSystem(region, "fs-0123456789abcdef0")
		switch id {
		case "subnet-c":
			return efs.Subnet{VPCID: "vpc-" + region, CIDRBlock: "10.1.0.0/24", AvailabilityZone: region + "c", AvailabilityZoneID: "use1-az3"}, true
		case "subnet-bad":
			return efs.Subnet{VPCID: "vpc-1", CIDRBlock: "10.2.0.0/24"}, true
		}
		return efs.Subnet{}, false
	}))
	var ids []string
	for range 4 {
		fs, err := s.PutFileSystem(region, efs.FileSystem{})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, fs.FileSystemID)
	}
	mountTarget := func(fsID, subnet, ip string) (int, string, string) {
		body := `{"FileSystemId": "` + fsID + `", "SubnetId": "` + subnet + `"`
		if ip != "" {
			body += `, "IpAddress": "` + ip + `"`
		}
		return do(t, s, http.MethodPost, "/2015-02-01/mount-targets", body+"}")
	}

	code, typ, body := mountTarget(ids[0], "subnet-c", "10.1.0.200")
	if code != http.StatusOK {
		t.Fatalf("create = %d %s %s", code, typ, body)
	}
	for _, want := range []string{`"SubnetId":"subnet-c"`, `"VpcId":"vpc-us-east-1"`, `"AvailabilityZoneName":"us-east-1c"`, `"AvailabilityZoneId":"use1-az3"`, `"IpAddress":"10.1.0.200"`, `"LifeCycleState":"creating"`} {
		if !strings.Contains(body, want) {
			t.Errorf("create = %s, want %s", body, want)
		}
	}
	for i, want := range []string{"10.1.0.4", "10.1.0.5"} {
		if code, typ, body := mountTarget(ids[i+1], "subnet-c", ""); code != http.StatusOK || !strings.Contains(body, `"IpAddress":"`+want+`"`) {
			t.Fatalf("create %d = %d %s %s, want address %s", i+2, code, typ, body, want)
		}
	}
	for _, tc := range []struct {
		subnet, ip string
		status     int
		code       string
	}{
		{"subnet-c", "10.1.0.200", http.StatusConflict, "IpAddressInUse"},
		{"subnet-bad", "", http.StatusBadRequest, "BadRequest"},
		{"subnet-z", "", http.StatusBadRequest, "SubnetNotFound"},
	} {
		if code, typ, body := mountTarget(ids[3], tc.subnet, tc.ip); code != tc.status || typ != tc.code {
			t.Errorf("create in %s = %d %s %s, want %d %s", tc.subnet, code, typ, body, tc.status, tc.code)
		}
	}
	if _, err := s.PutMountTarget(region, efs.MountTarget{FileSystemID: ids[3], SubnetID: "subnet-bad"}); err == nil {
		t.Error("PutMountTarget took a subnet the lookup returned without a zone")
	}
}

func TestAHeldTokenIsCheckedFirst(t *testing.T) {
	s := efs.New()
	id := create(t, s, "token-1")
	for _, body := range []string{
		`{"CreationToken": "token-1", "AvailabilityZoneName": "us-east-1a"}`,
		`{"CreationToken": "token-1", "ThroughputMode": "provisioned"}`,
		`{"CreationToken": "token-1", "Tags": [{"Key": "aws:reserved", "Value": "v"}]}`,
	} {
		code, typ, out := do(t, s, http.MethodPost, "/2015-02-01/file-systems", body)
		if code != http.StatusConflict || typ != "FileSystemAlreadyExists" || !strings.Contains(out, `"FileSystemId":"`+id+`"`) {
			t.Errorf("create %s = %d %s %s, want FileSystemAlreadyExists naming %s", body, code, typ, out, id)
		}
	}
}

func TestRefusedDescribesSettleNothing(t *testing.T) {
	s := efs.New()
	if err := s.PutSubnet(region, efs.Subnet{SubnetID: "subnet-a", VPCID: "vpc-1", CIDRBlock: "10.0.0.0/24", AvailabilityZone: "us-east-1a"}); err != nil {
		t.Fatal(err)
	}
	id := create(t, s, "token-1")
	for _, target := range []string{"/2015-02-01/file-systems?Marker=!", "/2015-02-01/file-systems?FileSystemId=" + id + "&Marker=!"} {
		if code, typ, body := do(t, s, http.MethodGet, target, ""); code != http.StatusBadRequest || typ != "BadRequest" {
			t.Fatalf("GET %s = %d %s %s", target, code, typ, body)
		}
	}
	if fs, _ := s.LookupFileSystem(region, id); fs.LifeCycleState != "creating" {
		t.Fatalf("after refused describes the file system is %s, want creating", fs.LifeCycleState)
	}
	s.Settle()
	mt, err := s.PutMountTarget(region, efs.MountTarget{FileSystemID: id, SubnetID: "subnet-a", LifeCycleState: "creating"})
	if err != nil {
		t.Fatal(err)
	}
	if code, typ, body := do(t, s, http.MethodGet, "/2015-02-01/mount-targets?FileSystemId="+id+"&Marker=!", ""); code != http.StatusBadRequest {
		t.Fatalf("describe mount targets = %d %s %s", code, typ, body)
	}
	if got, _ := s.LookupMountTarget(region, mt.MountTargetID); got.LifeCycleState != "creating" {
		t.Fatalf("after a refused describe the mount target is %s, want creating", got.LifeCycleState)
	}
	if _, _, body := do(t, s, http.MethodGet, "/2015-02-01/mount-targets?MountTargetId="+mt.MountTargetID, ""); state(t, body) != "available" {
		t.Fatalf("describe = %s, want available", body)
	}
}
