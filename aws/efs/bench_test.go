package efs_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/parallelworks/squall/aws/efs"
)

func BenchmarkFileSystemLifecycle(b *testing.B) {
	s := efs.New()
	if err := s.PutSubnet(region, efs.Subnet{SubnetID: "subnet-a", VPCID: "vpc-1", CIDRBlock: "10.0.0.0/16", AvailabilityZone: "us-east-1a"}); err != nil {
		b.Fatal(err)
	}
	for i := range 1000 {
		fs, err := s.PutFileSystem(region, efs.FileSystem{CreationToken: fmt.Sprintf("held-%d", i), Tags: map[string]string{"Name": "held"}})
		if err != nil {
			b.Fatal(err)
		}
		if _, err := s.PutMountTarget(region, efs.MountTarget{FileSystemID: fs.FileSystemID, SubnetID: "subnet-a"}); err != nil {
			b.Fatal(err)
		}
	}
	for b.Loop() {
		id := create(b, s, "bench")
		if code, typ, body := do(b, s, http.MethodGet, "/2015-02-01/file-systems?FileSystemId="+id, ""); code != http.StatusOK {
			b.Fatalf("describe = %d %s %s", code, typ, body)
		}
		code, typ, body := do(b, s, http.MethodPost, "/2015-02-01/mount-targets", `{"FileSystemId": "`+id+`", "SubnetId": "subnet-a", "SecurityGroups": ["sg-1"]}`)
		if code != http.StatusOK {
			b.Fatalf("create mount target = %d %s %s", code, typ, body)
		}
		mountTargets := "/2015-02-01/mount-targets?FileSystemId=" + id
		if code, typ, body := do(b, s, http.MethodGet, mountTargets, ""); code != http.StatusOK {
			b.Fatalf("describe mount targets = %d %s %s", code, typ, body)
		}
		var mt struct{ MountTargetId string }
		if err := json.Unmarshal([]byte(body), &mt); err != nil {
			b.Fatal(err)
		}
		if code, typ, body := do(b, s, http.MethodDelete, "/2015-02-01/mount-targets/"+mt.MountTargetId, ""); code != http.StatusNoContent {
			b.Fatalf("delete mount target = %d %s %s", code, typ, body)
		}
		if code, typ, body := do(b, s, http.MethodGet, mountTargets, ""); code != http.StatusOK {
			b.Fatalf("describe mount targets = %d %s %s", code, typ, body)
		}
		if code, typ, body := do(b, s, http.MethodDelete, "/2015-02-01/file-systems/"+id, ""); code != http.StatusNoContent {
			b.Fatalf("delete = %d %s %s", code, typ, body)
		}
		if code, typ, body := do(b, s, http.MethodGet, "/2015-02-01/file-systems?MaxItems=100", ""); code != http.StatusOK {
			b.Fatalf("list = %d %s %s", code, typ, body)
		}
	}
}
