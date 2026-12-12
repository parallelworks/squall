package arm

import (
	"maps"
	"net/http"
	"strconv"
	"strings"
)

// instanceUnmodeled are the properties of a scale set VM that an update may
// not set, as the server does not model changing them.
var instanceUnmodeled = []string{
	"additionalCapabilities", "availabilitySet", "capacityReservation", "diagnosticsProfile", "hardwareProfile",
	"interconnectBlockProfile", "licenseType", "networkProfile", "networkProfileConfiguration", "osProfile",
	"protectionPolicy", "resilientVMDeletionStatus", "securityProfile", "userData",
}

// instanceReadOnly are the properties of a scale set VM a GET shows, which an
// update may send back and the server drops.
var instanceReadOnly = []string{
	"instanceView", "latestModelApplied", "modelDefinitionApplied", "provisioningState", "timeCreated",
	"virtualMachineResourceId", "vmId",
}

// putInstance updates a VM of a scale set: its data disks, which it attaches
// and detaches as a VM's are, in a long-running operation.
func (s *Server) putInstance(c *call) (*reply, *apiError) {
	body, err := readObject(c.r)
	if err != nil {
		return nil, err
	}
	if err := checkMembers(body, "VirtualMachineScaleSetVM", "",
		"etag", "id", "identity", "instanceId", "location", "name", "plan", "properties", "resources", "sku", "systemData",
		"tags", "type", "zones"); err != nil {
		return nil, err
	}
	for _, k := range []string{"identity", "plan", "zones"} {
		if body[k] != nil {
			return nil, unsupported("updating %s of a scale set VM is not supported", k)
		}
	}
	props, err := object(body, "properties")
	if err != nil {
		return nil, err
	}
	if err := checkMembers(props, "VirtualMachineScaleSetVMProperties", "properties",
		append(append([]string{"storageProfile"}, instanceUnmodeled...), instanceReadOnly...)...); err != nil {
		return nil, err
	}
	for _, k := range instanceUnmodeled {
		if props[k] != nil {
			return nil, unsupported("updating %s of a scale set VM is not supported; send its storageProfile", k)
		}
	}
	sp, err := object(props, "storageProfile")
	if err != nil {
		return nil, err
	}
	if err := checkMembers(sp, "StorageProfile", "properties.storageProfile",
		"alignRegionalDisksToVMZone", "dataDisks", "diskControllerType", "imageReference", "osDisk"); err != nil {
		return nil, err
	}
	for _, k := range []string{"alignRegionalDisksToVMZone", "diskControllerType"} {
		if sp[k] != nil {
			return nil, unsupported("updating storageProfile.%s of a scale set VM is not supported", k)
		}
	}
	osDisk, err := object(sp, "osDisk")
	if err != nil {
		return nil, err
	}
	_, hasTags := body["tags"]
	tags, err := tagsOf(body)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writableGroup(c); err != nil {
		return nil, err
	}
	res := s.resources[key(vmssID(c))]
	if res == nil || res.kind != vmssKind {
		return nil, resourceNotFound(vmssKind.typ, c.val("name"), c.val("rg"))
	}
	if err := uniformOnly(res); err != nil {
		return nil, err
	}
	if res.state == stateDeleting {
		return nil, markedForDeletion(res, "Update VM")
	}
	s.finish(res.pending)
	n, convErr := strconv.Atoi(c.val("index"))
	inst := res.scale.instances[n]
	if convErr != nil || inst == nil {
		return nil, instanceNotFound()
	}
	if inst.state == stateDeleting {
		return nil, newError(http.StatusConflict, "OperationNotAllowed",
			"Operation 'Update VM' is not allowed on VM '%s_%d' since the VM is marked for deletion. You can only retry the Delete operation (or wait for an ongoing one to complete).",
			res.name, inst.index)
	}
	if l := str(body, "location"); l != "" && normalizeLocation(l) != res.loc {
		return nil, wrongLocation(res.name+"_"+strconv.Itoa(inst.index), res.loc, normalizeLocation(l), c.val("rg"))
	}
	if hasTags && !maps.Equal(tags, res.tags) {
		return nil, unsupported("a scale set VM shows its scale set's tags, which updating it does not change")
	}
	if name := str(osDisk, "name"); name != "" && !strings.EqualFold(name, inst.disk) {
		return nil, changeNotAllowed("osDisk.name")
	}
	id := inst.id(res)
	plan, err := s.planDisks(inst.dataDisks, false, id, props)
	if err != nil {
		return nil, err
	}
	for i, d := range plan.disks {
		if d.detach {
			continue
		}
		if d.disk == nil {
			return nil, newError(http.StatusNotFound, "NotFound", "Resource %s not found.", d.id)
		}
		if d.disk.loc != res.loc {
			return nil, invalidParameter("storageProfile.dataDisks["+strconv.Itoa(i)+"].managedDisk.id",
				"Managed disk %s was not found in location %s.", d.id, res.loc)
		}
	}
	render := func() []byte { return encode(s.renderInstance(res, inst, false)) }
	paths := computeOps(c, res.loc)
	if c.opFault != nil {
		op := s.begin(c, paths, 0, nil)
		return accepted(c, op, http.StatusOK, http.StatusAccepted, true, func() []byte {
			saved := inst.state
			inst.state = stateUpdating
			defer func() { inst.state = saved }()
			return render()
		}), nil
	}
	s.preempt(inst.pending)
	if plan.set {
		inst.dataDisks = s.attachDisks(id, "", plan)
	}
	op := s.begin(c, paths, 0, func() *apiError {
		inst.state, inst.pending = stateSucceeded, nil
		return nil
	})
	op.target, op.state = id, stateUpdating
	if op.status == opInProgress {
		inst.state, inst.pending = stateUpdating, op
	}
	return accepted(c, op, http.StatusOK, http.StatusAccepted, true, render), nil
}
