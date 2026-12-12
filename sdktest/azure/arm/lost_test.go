package arm_test

import (
	"errors"
	"io"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/privatedns/armprivatedns"

	"github.com/parallelworks/squall/azure/arm"
	"github.com/parallelworks/squall/fault"
)

func TestRecordSetDeleteWithALostResponse(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "Microsoft.Network/privateDnsZones/A/delete", Nth: 1, Fault: fault.LoseResponse()})
	c := setup(t, arm.WithFaults(faults))
	c.createGroup(t, group, nil)
	c.createZone(t, "example.internal")
	c.putRecord(t, "example.internal", "www", "10.1.0.5")
	_, err := c.records.Delete(t.Context(), group, "example.internal", armprivatedns.RecordTypeA, "www", nil)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("a delete whose response was lost = %v, want an unexpected EOF", err)
	}
	if got := c.server.RecordSets(); len(got) != 0 {
		t.Fatalf("record sets after a lost delete = %+v", got)
	}
	if got := len(faults.Injected()); got != 1 {
		t.Fatalf("%d faults injected, want 1", got)
	}
}
