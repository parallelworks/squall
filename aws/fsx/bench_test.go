package fsx_test

import (
	"net/http"
	"testing"

	"github.com/parallelworks/squall/aws/fsx"
)

// BenchmarkCreateDescribeDelete creates, describes and deletes a file system
// among 1,000 others, and lists a page of them.
func BenchmarkCreateDescribeDelete(b *testing.B) {
	s := fsx.New()
	for range 1000 {
		if _, err := s.PutFileSystem("us-east-1", fsx.FileSystem{Tags: map[string]string{"SessionID": "bench"}}); err != nil {
			b.Fatal(err)
		}
	}
	for b.Loop() {
		id := createdID(b, s, `{"FileSystemType": "LUSTRE", "StorageCapacity": 2400, "SubnetIds": ["subnet-0123456789abcdef0"],
"LustreConfiguration": {"DeploymentType": "PERSISTENT_2", "PerUnitStorageThroughput": 125}, "Tags": [{"Key": "SessionID", "Value": "bench"}]}`)
		if got := lifecycle(b, s, id); got != "AVAILABLE" {
			b.Fatalf("describe = %s", got)
		}
		if code, typ, body := do(b, s, "DescribeFileSystems", `{"MaxResults": 100}`); code != http.StatusOK {
			b.Fatalf("describe page = %d %s %s", code, typ, body)
		}
		if code, typ, body := do(b, s, "DeleteFileSystem", `{"FileSystemId": "`+id+`"}`); code != http.StatusOK {
			b.Fatalf("delete = %d %s %s", code, typ, body)
		}
		if got := lifecycle(b, s, id); got != "FileSystemNotFound" {
			b.Fatalf("describe after delete = %s", got)
		}
	}
}
