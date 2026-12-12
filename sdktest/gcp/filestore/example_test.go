package filestore_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"

	gfilestore "cloud.google.com/go/filestore/apiv1"
	"cloud.google.com/go/filestore/apiv1/filestorepb"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/gcp/filestore"
)

// The first create takes effect but its response is lost, so the caller sees
// an error even though the instance now exists. A sweep that lists instances
// in every location and matches them by label finds it and deletes it.
func Example() {
	ctx := context.Background()
	faults := fault.New().Add(fault.Rule{Method: "file.projects.locations.instances.create", Nth: 1, Fault: fault.LoseResponse()})
	s := filestore.New(filestore.WithFaults(faults))
	srv := httptest.NewServer(s)
	defer srv.Close()

	client, err := gfilestore.NewCloudFilestoreManagerRESTClient(ctx, option.WithEndpoint(srv.URL), option.WithoutAuthentication())
	if err != nil {
		panic(err)
	}
	defer client.Close()

	_, err = client.CreateInstance(ctx, &filestorepb.CreateInstanceRequest{
		Parent:     "projects/my-project/locations/us-central1-a",
		InstanceId: "shared",
		Instance: &filestorepb.Instance{
			Tier:       filestorepb.Instance_BASIC_HDD,
			FileShares: []*filestorepb.FileShareConfig{{Name: "vol1", CapacityGb: 1024}},
			Networks:   []*filestorepb.NetworkConfig{{Network: "default"}},
			Labels:     map[string]string{"owner": "me"},
		},
	})
	fmt.Println("create failed:", err != nil)

	it := client.ListInstances(ctx, &filestorepb.ListInstancesRequest{Parent: "projects/my-project/locations/-"})
	for {
		inst, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			panic(err)
		}
		if inst.GetLabels()["owner"] != "me" {
			continue
		}
		op, err := client.DeleteInstance(ctx, &filestorepb.DeleteInstanceRequest{Name: inst.GetName()})
		if err == nil {
			err = op.Wait(ctx)
		}
		fmt.Println("deleted", inst.GetName(), err == nil)
	}
	fmt.Println("left:", len(s.Instances()))
	// Output:
	// create failed: true
	// deleted projects/my-project/locations/us-central1-a/instances/shared true
	// left: 0
}
