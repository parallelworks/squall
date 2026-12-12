package fsx_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/parallelworks/squall/aws/fsx"
)

const (
	target    = "AWSSimbaAPIService_v20180301."
	signature = "AWS4-HMAC-SHA256 Credential=AKID/20260101/us-east-1/fsx/aws4_request, SignedHeaders=host, Signature=0"
)

// do sends one call straight to s and returns the status, error type and body.
func do(tb testing.TB, s *fsx.Server, op, body string) (int, string, string) {
	tb.Helper()
	req := httptest.NewRequestWithContext(tb.Context(), http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("X-Amz-Target", target+op)
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("Authorization", signature)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, rec.Header().Get("X-Amzn-ErrorType"), rec.Body.String()
}

const scratch = `{"FileSystemType": "LUSTRE", "StorageCapacity": 1200, "SubnetIds": ["subnet-0123456789abcdef0"],
"LustreConfiguration": {"DeploymentType": "SCRATCH_2"}, "ClientRequestToken": "token-1"}`

// lifecycle describes the file system with id and returns its lifecycle, or the error type.
func lifecycle(tb testing.TB, s *fsx.Server, id string) string {
	tb.Helper()
	code, typ, body := do(tb, s, "DescribeFileSystems", `{"FileSystemIds": ["`+id+`"]}`)
	if code != http.StatusOK {
		return typ
	}
	var out struct{ FileSystems []struct{ Lifecycle string } }
	if err := json.Unmarshal([]byte(body), &out); err != nil || len(out.FileSystems) != 1 {
		tb.Fatalf("describe %s = %s, %v", id, body, err)
	}
	return out.FileSystems[0].Lifecycle
}

func createdID(tb testing.TB, s *fsx.Server, body string) string {
	tb.Helper()
	code, typ, out := do(tb, s, "CreateFileSystem", body)
	if code != http.StatusOK {
		tb.Fatalf("create = %d %s %s", code, typ, out)
	}
	var created struct {
		FileSystem struct{ FileSystemID, Lifecycle string }
	}
	if err := json.Unmarshal([]byte(out), &created); err != nil || created.FileSystem.Lifecycle != "CREATING" {
		tb.Fatalf("create = %s, %v", out, err)
	}
	return created.FileSystem.FileSystemID
}

func TestErrorsUseTheJSONShape(t *testing.T) {
	s := fsx.New()
	code, typ, body := do(t, s, "DescribeFileSystems", `{"FileSystemIds": ["fs-0123456789abcdef0"]}`)
	if want := `{"__type":"FileSystemNotFound","Message":"File system 'fs-0123456789abcdef0' does not exist."}`; code != http.StatusBadRequest ||
		typ != "FileSystemNotFound" || strings.TrimSpace(body) != want {
		t.Fatalf("describe = %d %s %s", code, typ, body)
	}
	const missing = "arn:aws:fsx:us-east-1:123456789012:file-system/fs-0123456789abcdef0"
	code, typ, body = do(t, s, "TagResource", `{"ResourceARN": "`+missing+`", "Tags": [{"Key": "a", "Value": "b"}]}`)
	if code != http.StatusBadRequest || typ != "ResourceNotFound" || !strings.Contains(body, `"ResourceARN":"`+missing+`"`) {
		t.Fatalf("tag = %d %s %s", code, typ, body)
	}
}

func TestRequestsTheServerCannotRead(t *testing.T) {
	s := fsx.New()
	for _, tc := range []struct {
		name, op, body string
		status         int
		code, message  string
	}{
		{"an unimplemented operation", "UpdateFileSystem", "{}", http.StatusNotFound, "UnknownOperationException", ""},
		{"malformed JSON", "CreateFileSystem", "{", http.StatusBadRequest, "SerializationException", ""},
		{"an unknown member", "DescribeFileSystems", `{"Filters": []}`, http.StatusBadRequest, "SerializationException", "Filters"},
		{
			"an unmodeled Lustre setting", "CreateFileSystem", strings.Replace(scratch, `"SCRATCH_2"`, `"SCRATCH_2", "LogConfiguration": {"Level": "WARN_ERROR"}`, 1),
			http.StatusBadRequest, "SerializationException", "LogConfiguration",
		},
		{
			"another file system type", "CreateFileSystem", strings.Replace(scratch, `"LUSTRE"`, `"WINDOWS"`, 1),
			http.StatusBadRequest, "BadRequest", "only LUSTRE file systems are supported",
		},
		{
			"no type or subnets", "CreateFileSystem", `{"StorageCapacity": -1}`, http.StatusBadRequest, "ValidationException",
			"3 validation errors detected: Value null at 'fileSystemType' failed to satisfy constraint: Member must not be null; " +
				"Value null at 'subnetIds' failed to satisfy constraint: Member must not be null; " +
				"Value '-1' at 'storageCapacity' failed to satisfy constraint: Member must have value greater than or equal to 0",
		},
		{
			"a malformed subnet", "CreateFileSystem", strings.Replace(scratch, "subnet-0123456789abcdef0", "subnet-a", 1), http.StatusBadRequest,
			"ValidationException", "Value 'subnet-a' at 'subnetIds.1.member' failed to satisfy constraint: Member must have length greater than or equal to 15",
		},
		{"a delete without an ID", "DeleteFileSystem", "{}", http.StatusBadRequest, "ValidationException", "Value null at 'fileSystemId'"},
		{"a page of none", "DescribeFileSystems", `{"MaxResults": 0}`, http.StatusBadRequest, "ValidationException", "at 'maxResults'"},
		{"a token that is not base64", "DescribeFileSystems", `{"NextToken": "!"}`, http.StatusBadRequest, "ValidationException", "at 'nextToken'"},
		{
			"a tag token that is not an offset", "ListTagsForResource",
			`{"ResourceARN": "arn:aws:fsx:us-east-1:123456789012:file-system/fs-0123456789abcdef0", "NextToken": "Zm9v"}`,
			http.StatusBadRequest, "BadRequest", "The NextToken Zm9v is not valid.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, typ, body := do(t, s, tc.op, tc.body)
			if code != tc.status || typ != tc.code || !strings.Contains(body, tc.message) {
				t.Fatalf("%s = %d %s %s, want %d %s %q", tc.op, code, typ, body, tc.status, tc.code, tc.message)
			}
		})
	}
	if got := s.FileSystems(); len(got) != 0 {
		t.Fatalf("FileSystems() = %+v, want none", got)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || rec.Header().Get("X-Amzn-ErrorType") != "UnknownOperationException" {
		t.Fatalf("GET / = %d %s", rec.Code, rec.Body)
	}
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader("{}"))
	req.Header.Set("X-Amz-Target", target+"DescribeFileSystems")
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || rec.Header().Get("X-Amzn-ErrorType") != "MissingAuthenticationTokenException" {
		t.Fatalf("unsigned describe = %d %s", rec.Code, rec.Body)
	}
}

func TestSettleAfterHoldsTransitions(t *testing.T) {
	s := fsx.New(fsx.WithSettleAfter(1))
	id := createdID(t, s, scratch)
	for i, want := range []string{"CREATING", "AVAILABLE", "AVAILABLE"} {
		if got := lifecycle(t, s, id); got != want {
			t.Fatalf("describe %d = %s, want %s", i+1, got, want)
		}
	}
	if code, typ, body := do(t, s, "DeleteFileSystem", `{"FileSystemId": "`+id+`"}`); code != http.StatusOK || !strings.Contains(body, `"Lifecycle":"DELETING"`) {
		t.Fatalf("delete = %d %s %s", code, typ, body)
	}
	for i, want := range []string{"DELETING", "FileSystemNotFound"} {
		if got := lifecycle(t, s, id); got != want {
			t.Fatalf("describe %d after delete = %s, want %s", i+1, got, want)
		}
	}
	if got := s.FileSystems(); len(got) != 0 {
		t.Fatalf("FileSystems() = %+v, want none", got)
	}
}

func TestSettleCompletesHeldTransitions(t *testing.T) {
	s := fsx.New(fsx.WithSettleAfter(-1))
	id := createdID(t, s, scratch)
	kept := createdID(t, s, strings.Replace(scratch, "token-1", "token-2", 1))
	for range 3 {
		if got := lifecycle(t, s, id); got != "CREATING" {
			t.Fatalf("describe = %s, want CREATING held", got)
		}
	}
	s.Settle()
	if got := lifecycle(t, s, id); got != "AVAILABLE" {
		t.Fatalf("describe after Settle = %s", got)
	}
	if code, typ, body := do(t, s, "DeleteFileSystem", `{"FileSystemId": "`+id+`", "ClientRequestToken": "delete-1"}`); code != http.StatusOK {
		t.Fatalf("delete = %d %s %s", code, typ, body)
	}
	if code, typ, _ := do(t, s, "DeleteFileSystem", `{"FileSystemId": "`+id+`", "ClientRequestToken": "delete-1"}`); code != http.StatusOK {
		t.Fatalf("delete with the same token = %d %s, want the delete under way", code, typ)
	}
	if code, typ, body := do(t, s, "DeleteFileSystem", `{"FileSystemId": "`+id+`"}`); code != http.StatusBadRequest || typ != "BadRequest" ||
		!strings.Contains(body, "already being deleted") {
		t.Fatalf("delete again = %d %s %s", code, typ, body)
	}
	if code, typ, _ := do(t, s, "DeleteFileSystem", `{"FileSystemId": "`+kept+`", "ClientRequestToken": "delete-1"}`); typ != "IncompatibleParameterError" {
		t.Fatalf("delete of another with the token = %d %s", code, typ)
	}
	s.Settle()
	if fss := s.FileSystems(); len(fss) != 1 || fss[0].FileSystemID != kept || fss[0].Lifecycle != "AVAILABLE" {
		t.Fatalf("FileSystems() = %+v, want only %s", fss, kept)
	}
	if again := createdID(t, s, scratch); again == id {
		t.Fatalf("a create with the deleted file system's token = %s, want a new file system", again)
	}
}

func TestPutFileSystem(t *testing.T) {
	s := fsx.New()
	fs, err := s.PutFileSystem("eu-west-1", fsx.FileSystem{Lustre: fsx.LustreConfiguration{DeploymentType: "PERSISTENT_2", PerUnitStorageThroughput: 125}})
	if err != nil {
		t.Fatal(err)
	}
	if fs.Region != "eu-west-1" || fs.Lifecycle != "AVAILABLE" || fs.StorageCapacity != 1200 || fs.StorageType != "SSD" ||
		fs.FileSystemTypeVersion != "2.12" || len(fs.Lustre.MountName) != 8 || fs.Lustre.DataCompressionType != "NONE" ||
		fs.DNSName != fs.FileSystemID+".fsx.eu-west-1.amazonaws.com" || fs.OwnerID != "123456789012" ||
		fs.ResourceARN != "arn:aws:fsx:eu-west-1:123456789012:file-system/"+fs.FileSystemID || fs.CreationTime.IsZero() {
		t.Fatalf("PutFileSystem = %+v", fs)
	}
	scratch1, err := s.PutFileSystem("cn-north-1", fsx.FileSystem{FileSystemID: "fs-0123456789abcdef0", Lifecycle: "MISCONFIGURED", FailureMessage: "no route"})
	if err != nil || scratch1.Lustre.MountName != "fsx" || scratch1.FileSystemTypeVersion != "2.10" ||
		scratch1.ResourceARN != "arn:aws-cn:fsx:cn-north-1:123456789012:file-system/fs-0123456789abcdef0" ||
		scratch1.DNSName != "fs-0123456789abcdef0.fsx.cn-north-1.amazonaws.com.cn" {
		t.Fatalf("PutFileSystem scratch = %+v, %v", scratch1, err)
	}
	for _, bad := range []fsx.FileSystem{{Lifecycle: "GONE"}, {Lustre: fsx.LustreConfiguration{DeploymentType: "SCRATCH_3"}}, {FileSystemID: "fs-1"}} {
		if _, err := s.PutFileSystem("us-east-1", bad); err == nil {
			t.Errorf("PutFileSystem(%+v) succeeded", bad)
		}
	}
	if _, err := s.PutFileSystem("", fsx.FileSystem{}); err == nil {
		t.Error("PutFileSystem without a region succeeded")
	}
	if got, ok := s.LookupFileSystem("eu-west-1", fs.FileSystemID); !ok || got.FileSystemID != fs.FileSystemID {
		t.Fatalf("LookupFileSystem = %+v, %v", got, ok)
	}
	if _, ok := s.LookupFileSystem("us-east-1", fs.FileSystemID); ok {
		t.Fatal("LookupFileSystem found the file system in another region")
	}
}
