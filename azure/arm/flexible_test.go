package arm_test

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/parallelworks/squall/azure/arm"
)

const scaleSetsPath = groupPath + "/providers/Microsoft.Compute/virtualMachineScaleSets"

// profiledScaleSet is a scale set body in mode with a scaling profile and a sku of capacity.
func profiledScaleSet(mode string, capacity int) string {
	return `{"location":"eastus","sku":{"name":"Standard_D2s_v5","capacity":` + strconv.Itoa(capacity) + `},
		"properties":{"orchestrationMode":"` + mode + `","platformFaultDomainCount":1,"virtualMachineProfile":{
			"osProfile":{"computerNamePrefix":"node","adminUsername":"azureuser"},
			"networkProfile":{"networkApiVersion":"2020-11-01","networkInterfaceConfigurations":[{"name":"nic","properties":{
				"primary":true,"ipConfigurations":[{"name":"ip","properties":{"subnet":{"id":"` + groupPath + `/providers/Microsoft.Network/virtualNetworks/v/subnets/s"}}}]}}]}}}}`
}

func propertiesOf(body map[string]any) map[string]any {
	p, _ := body["properties"].(map[string]any)
	return p
}

func TestFlexibleScaleSets(t *testing.T) {
	s := arm.New()
	newGroup(t, s)
	rec, created := do(t, s, http.MethodPut, scaleSetsPath+"/bare",
		`{"location":"eastus","properties":{"orchestrationMode":"Flexible","platformFaultDomainCount":1,"singlePlacementGroup":false}}`)
	if _, ok := created["sku"]; rec.Code != http.StatusCreated || ok || propertiesOf(created)["provisioningState"] != "Succeeded" {
		t.Fatalf("create without a scaling profile = %d %v", rec.Code, created)
	}
	rec, got := do(t, s, http.MethodGet, scaleSetsPath+"/bare", "")
	p := propertiesOf(got)
	if _, ok := got["sku"]; rec.Code != http.StatusOK || ok || p["orchestrationMode"] != "Flexible" ||
		p["platformFaultDomainCount"] != 1.0 || p["singlePlacementGroup"] != false || p["upgradePolicy"] != nil || p["virtualMachineProfile"] != nil {
		t.Fatalf("get without a scaling profile = %d %v", rec.Code, got)
	}

	if rec, created = do(t, s, http.MethodPut, scaleSetsPath+"/profiled", profiledScaleSet("Flexible", 0)); rec.Code != http.StatusCreated {
		t.Fatalf("create with a scaling profile = %d %v", rec.Code, created)
	}
	_, got = do(t, s, http.MethodGet, scaleSetsPath+"/profiled", "")
	sku, _ := got["sku"].(map[string]any)
	vmp, _ := propertiesOf(got)["virtualMachineProfile"].(map[string]any)
	os, _ := vmp["osProfile"].(map[string]any)
	np, _ := vmp["networkProfile"].(map[string]any)
	if sku["name"] != "Standard_D2s_v5" || sku["capacity"] != 0.0 || propertiesOf(got)["orchestrationMode"] != "Flexible" ||
		os["computerNamePrefix"] != "node" || np["networkApiVersion"] != "2020-11-01" {
		t.Fatalf("get with a scaling profile = %v", got)
	}
	if rec, body := do(t, s, http.MethodPut, scaleSetsPath+"/scaled", profiledScaleSet("Flexible", 2)); rec.Code != http.StatusBadRequest || errorCode(body) != "BadRequest" {
		t.Fatalf("a Flexible scale set with VMs to create = %d %v", rec.Code, body)
	}

	if rec, body := do(t, s, http.MethodPut, scaleSetsPath+"/profiled", profiledScaleSet("Uniform", 0)); rec.Code != http.StatusConflict ||
		errorCode(body) != "PropertyChangeNotAllowed" || body["error"].(map[string]any)["target"] != "orchestrationMode" {
		t.Fatalf("changing Flexible to Uniform = %d %v", rec.Code, body)
	}
	if rec, body := do(t, s, http.MethodPut, scaleSetsPath+"/uniform", profiledScaleSet("Uniform", 0)); rec.Code != http.StatusCreated {
		t.Fatalf("create a Uniform scale set = %d %v", rec.Code, body)
	}
	if rec, body := do(t, s, http.MethodPut, scaleSetsPath+"/uniform", profiledScaleSet("Flexible", 0)); rec.Code != http.StatusConflict || errorCode(body) != "PropertyChangeNotAllowed" {
		t.Fatalf("changing Uniform to Flexible = %d %v", rec.Code, body)
	}
	if rec, body := do(t, s, http.MethodPut, scaleSetsPath+"/bare", `{"location":"eastus","tags":{"k":"v"},"properties":{"platformFaultDomainCount":1,"singlePlacementGroup":false}}`); rec.Code != http.StatusOK ||
		propertiesOf(body)["orchestrationMode"] != "Flexible" {
		t.Fatalf("an update that leaves out orchestrationMode = %d %v", rec.Code, body)
	}

	_, list := do(t, s, http.MethodGet, scaleSetsPath, "")
	value, _ := list["value"].([]any)
	var names, modes []any
	for _, v := range value {
		names = append(names, v.(map[string]any)["name"])
		modes = append(modes, propertiesOf(v.(map[string]any))["orchestrationMode"])
	}
	if len(value) != 3 || names[0] != "bare" || names[1] != "profiled" || modes[0] != "Flexible" || modes[1] != "Flexible" || modes[2] != "Uniform" ||
		value[0].(map[string]any)["sku"] != nil || value[1].(map[string]any)["sku"] == nil {
		t.Fatalf("list = %v", list)
	}
	if rec, body := do(t, s, http.MethodGet, scaleSetsPath+"/bare/virtualMachines", ""); rec.Code != http.StatusBadRequest || errorCode(body) != "BadRequest" {
		t.Fatalf("listing a Flexible scale set's instances = %d %v", rec.Code, body)
	}
}
