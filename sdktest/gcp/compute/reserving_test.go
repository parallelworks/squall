package compute_test

import (
	"fmt"
	"net/http"
	"testing"

	gcompute "cloud.google.com/go/compute/apiv1"
	"cloud.google.com/go/compute/apiv1/computepb"
	"google.golang.org/api/option"

	"github.com/parallelworks/squall/gcp/compute"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
)

func TestAHeldAddressInsertIsReservingUntilSettle(t *testing.T) {
	c := setup(t, compute.WithSettleAfter(-1))
	op, err := c.addresses.Insert(t.Context(), &computepb.InsertAddressRequest{
		Project: project, Region: region, AddressResource: &computepb.Address{Name: new("ip-1"), Labels: map[string]string{"owner": "me"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if op.Done() {
		t.Fatal("the insert's operation is done before the address settles")
	}
	got, err := get(t, c.addresses, "ip-1")
	if err != nil || got.GetStatus() != "RESERVING" || got.Address != nil || got.GetLabels()["owner"] != "me" {
		t.Fatalf("address being reserved = %v, %v; want RESERVING with no address", got, err)
	}
	err = insert(t, c.addresses, &computepb.Address{Name: new("ip-1"), Labels: map[string]string{"owner": "me"}})
	if sdkerr.GoogleCode(err) != http.StatusConflict || apiReason(err) != "alreadyExists" {
		t.Fatalf("a second insert = %v, want HTTP 409 alreadyExists", err)
	}
	if err := reserve(t, c.addresses, "ip-1", "me"); err != nil {
		t.Fatalf("a retrying caller: %v", err)
	}
	if got, err := listAddresses(t, c, "status = RESERVING"); err != nil || got != "[ip-1]" {
		t.Fatalf("list of RESERVING addresses = %v, %v", got, err)
	}
	if a, ok := c.server.LookupAddress(project, region, "ip-1"); !ok || a.Status != "RESERVING" || a.Address != "" {
		t.Fatalf("LookupAddress = %+v, %v", a, ok)
	}
	if err := op.Poll(t.Context()); err != nil || op.Done() {
		t.Fatalf("poll before Settle = %v, done %v", err, op.Done())
	}

	c.server.Settle()
	if err := op.Poll(t.Context()); err != nil || !op.Done() {
		t.Fatalf("poll after Settle = %v, done %v", err, op.Done())
	}
	got, err = get(t, c.addresses, "ip-1")
	if err != nil || got.GetStatus() != "RESERVED" || got.GetAddress() != "100.64.0.1" {
		t.Fatalf("address after Settle = %v, %v; want RESERVED at 100.64.0.1", got, err)
	}
}

func TestAHeldAddressInsertCountsReads(t *testing.T) {
	c := setup(t, compute.WithSettleAfter(2))
	op, err := c.addresses.Insert(t.Context(), &computepb.InsertAddressRequest{
		Project: project, Region: region, AddressResource: &computepb.Address{Name: new("ip-1"), Address: new("100.64.0.9")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := get(t, c.addresses, "ip-1"); err != nil || got.GetStatus() != "RESERVING" || got.Address != nil {
		t.Fatalf("first read = %v, %v; want RESERVING with no address", got, err)
	}
	if err := insert(t, c.addresses, &computepb.Address{Name: new("ip-2"), Address: new("100.64.0.9")}); sdkerr.GoogleCode(err) != http.StatusBadRequest {
		t.Fatalf("taking the IP being reserved = %v, want HTTP 400", err)
	}
	if err := op.Poll(t.Context()); err != nil || op.Done() {
		t.Fatalf("second read = %v, done %v", err, op.Done())
	}
	if got, err := get(t, c.addresses, "ip-1"); err != nil || got.GetStatus() != "RESERVED" || got.GetAddress() != "100.64.0.9" {
		t.Fatalf("third read = %v, %v; want RESERVED at 100.64.0.9", got, err)
	}
	if err := op.Poll(t.Context()); err != nil || !op.Done() {
		t.Fatalf("poll once reserved = %v, done %v", err, op.Done())
	}
}

func TestAHeldGlobalAddressInsertIsReservingUntilItsOperationIsWaitedFor(t *testing.T) {
	c := setup(t, compute.WithSettleAfter(3))
	if err := c.insertNetwork(t, "vpc"); err != nil {
		t.Fatal(err)
	}
	op, err := c.globalIPs.Insert(t.Context(), &computepb.InsertGlobalAddressRequest{
		Project: project, AddressResource: &computepb.Address{Name: new("lb")},
	})
	if err != nil {
		t.Fatal(err)
	}
	getGlobal := func(name string) (*computepb.Address, error) {
		return c.globalIPs.Get(t.Context(), &computepb.GetGlobalAddressRequest{Project: project, Address: name})
	}
	if got, err := getGlobal("lb"); err != nil || got.GetStatus() != "RESERVING" || got.Address != nil {
		t.Fatalf("global address being reserved = %v, %v; want RESERVING with no address", got, err)
	}
	ops, err := gcompute.NewGlobalOperationsRESTClient(t.Context(), option.WithEndpoint(c.url), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ops.Close() })
	if waited, err := ops.Wait(t.Context(), &computepb.WaitGlobalOperationRequest{Project: project, Operation: op.Name()}); err != nil || waited.GetStatus() != computepb.Operation_DONE {
		t.Fatalf("operations.wait = %v, %v", waited, err)
	}
	if got, err := getGlobal("lb"); err != nil || got.GetStatus() != "RESERVED" || got.GetAddress() == "" {
		t.Fatalf("global address once its operation is waited for = %v, %v", got, err)
	}

	peering, err := c.globalIPs.Insert(t.Context(), &computepb.InsertGlobalAddressRequest{
		Project: project,
		AddressResource: &computepb.Address{
			Name: new("google-managed"), Purpose: new("VPC_PEERING"), AddressType: new("INTERNAL"),
			PrefixLength: new(int32(16)), Network: new(netLink),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := getGlobal("google-managed"); err != nil || got.GetStatus() != "RESERVING" || got.Address != nil || got.GetPrefixLength() != 16 {
		t.Fatalf("range being reserved = %v, %v", got, err)
	}
	if err := c.insertSubnet(t, "overlaps", "10.0.0.0/24"); sdkerr.GoogleCode(err) != http.StatusBadRequest {
		t.Fatalf("a subnetwork in the range being reserved = %v, want HTTP 400", err)
	}
	c.server.Settle()
	if err := peering.Poll(t.Context()); err != nil || !peering.Done() {
		t.Fatalf("poll after Settle = %v, done %v", err, peering.Done())
	}
	if got, err := getGlobal("google-managed"); err != nil || got.GetStatus() != "RESERVED" || got.GetAddress() != "10.0.0.0" {
		t.Fatalf("range after Settle = %v, %v", got, err)
	}
}

func TestAHeldAddressDeleteKeepsTheAddressUntilItFinishes(t *testing.T) {
	c := setup(t, compute.WithSettleAfter(-1))
	put, err := c.server.PutAddress(project, region, compute.Address{Name: "ip-1"})
	if err != nil {
		t.Fatal(err)
	}
	op, err := c.addresses.Delete(t.Context(), &computepb.DeleteAddressRequest{Project: project, Region: region, Address: "ip-1"})
	if err != nil {
		t.Fatal(err)
	}
	if op.Done() {
		t.Fatal("the delete's operation is done before it settles")
	}
	if got, err := get(t, c.addresses, "ip-1"); err != nil || got.GetStatus() != "RESERVED" || got.GetAddress() != put.Address {
		t.Fatalf("address being deleted = %v, %v; want it as it was", got, err)
	}
	if err := insert(t, c.addresses, &computepb.Address{Name: new("ip-1")}); sdkerr.GoogleCode(err) != http.StatusConflict {
		t.Fatalf("an insert of the name being deleted = %v, want HTTP 409", err)
	}
	c.server.Settle()
	if err := op.Poll(t.Context()); err != nil || !op.Done() {
		t.Fatalf("poll after Settle = %v, done %v", err, op.Done())
	}
	if _, err := get(t, c.addresses, "ip-1"); sdkerr.GoogleCode(err) != http.StatusNotFound {
		t.Fatalf("get once deleted = %v, want HTTP 404", err)
	}

	if _, err := c.addresses.Insert(t.Context(), &computepb.InsertAddressRequest{
		Project: project, Region: region, AddressResource: &computepb.Address{Name: new("ip-2"), Address: new(put.Address)},
	}); err != nil {
		t.Fatalf("reserving the freed IP: %v", err)
	}
	if _, err := c.addresses.Delete(t.Context(), &computepb.DeleteAddressRequest{Project: project, Region: region, Address: "ip-2"}); err != nil {
		t.Fatal(err)
	}
	if got, err := get(t, c.addresses, "ip-2"); err != nil || got.GetStatus() != "RESERVED" || got.GetAddress() != put.Address {
		t.Fatalf("an address deleted while being reserved = %v, %v; want its reservation finished first", got, err)
	}
	c.server.Settle()
	if got := c.server.Addresses(); len(got) != 0 {
		t.Fatalf("addresses after Settle = %+v", got)
	}
}

func TestPutAddressSeedsAReservation(t *testing.T) {
	c := setup(t, compute.WithSettleAfter(1))
	put, err := c.server.PutAddress(project, region, compute.Address{Name: "theirs", Status: "RESERVING", Labels: map[string]string{"owner": "them"}})
	if err != nil || put.Status != "RESERVING" || put.Address != "" {
		t.Fatalf("PutAddress = %+v, %v; want RESERVING with no address", put, err)
	}
	for range 3 {
		if got, err := get(t, c.addresses, "theirs"); err != nil || got.GetStatus() != "RESERVING" || got.Address != nil {
			t.Fatalf("seeded address = %v, %v; want RESERVING until Settle", got, err)
		}
	}
	if err := insert(t, c.addresses, &computepb.Address{Name: new("theirs")}); sdkerr.GoogleCode(err) != http.StatusConflict {
		t.Fatalf("an insert of the seeded name = %v, want HTTP 409", err)
	}
	if err := reserve(t, c.addresses, "theirs", "me"); err == nil {
		t.Fatal("a retrying caller adopted an address another owner is reserving")
	}
	if _, err := c.server.PutAddress(project, region, compute.Address{Name: "pinned", Status: "RESERVING", Address: "100.64.0.7"}); err != nil {
		t.Fatal(err)
	}
	inst := single("vm-1", "s")
	inst.NetworkInterfaces[0].AccessConfigs[0].NatIP = new("100.64.0.7")
	if err := c.insert(t, inst); sdkerr.GoogleCode(err) != http.StatusBadRequest {
		t.Fatalf("an instance taking the IP being reserved = %v, want HTTP 400", err)
	}
	if _, err := c.server.PutAddress(project, region, compute.Address{Name: "bad", Status: "DELETING"}); err == nil {
		t.Fatal("PutAddress took a status addresses do not have")
	}

	c.server.Settle()
	if got, err := get(t, c.addresses, "theirs"); err != nil || got.GetStatus() != "RESERVED" || got.GetAddress() == "" {
		t.Fatalf("seeded address after Settle = %v, %v", got, err)
	}
	if got, ok := c.server.LookupAddress(project, region, "pinned"); !ok || got.Status != "RESERVED" || got.Address != "100.64.0.7" {
		t.Fatalf("seeded address with an IP after Settle = %+v, %v", got, ok)
	}
}

func listAddresses(t *testing.T, c *clients, filter string) (string, error) {
	t.Helper()
	it := c.addresses.List(t.Context(), &computepb.ListAddressesRequest{Project: project, Region: region, Filter: new(filter)})
	var names []string
	for a, err := range it.All() {
		if err != nil {
			return "", err
		}
		names = append(names, a.GetName())
	}
	return fmt.Sprint(names), nil
}
