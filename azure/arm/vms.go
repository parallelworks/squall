package arm

import (
	"bytes"
	"cmp"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

var vmKind = &kind{
	typ: "Microsoft.Compute/virtualMachines", plural: "virtualMachines", typeName: "VirtualMachine",
	top:         []string{"extendedLocation", "identity", "placement", "plan", "zones"},
	topReadOnly: []string{"managedBy", "resources"},
	props: []string{
		"additionalCapabilities", "applicationProfile", "availabilitySet", "billingProfile", "capacityReservation",
		"diagnosticsProfile", "evictionPolicy", "extensionsTimeBudget", "hardwareProfile", "host", "hostGroup",
		"interconnectBlockProfile", "licenseType", "networkProfile", "osProfile", "platformFaultDomain", "priority",
		"proximityPlacementGroup", "resiliencyProfile", "scheduledEventsPolicy", "scheduledEventsProfile",
		"securityProfile", "storageProfile", "userData", "virtualMachineScaleSet",
	},
	readOnly: []string{"instanceView", "provisioningState", "timeCreated", "vmId"},
	located:  true, etag: quotedETag,
}

const (
	powerRunning      = "running"
	powerDeallocated  = "deallocated"
	powerStarting     = "starting"
	powerDeallocating = "deallocating"
	powerStopped      = "stopped"
	powerStopping     = "stopping"
)

type vmState struct {
	power      string
	userData   any
	customData string
	nics       []vmNIC
	changed    time.Time
	// failure is the error the VM's creation ended in, if it failed.
	failure *apiError
}

type vmNIC struct {
	id      string
	primary bool
	delete  bool
}

// osProfileMembers are the members of a VM's osProfile; secret ones are not returned.
var osProfileMembers = []string{
	"adminPassword", "adminUsername", "allowExtensionOperations", "computerName", "customData",
	"linuxConfiguration", "requireGuestProvisionSignal", "secrets", "windowsConfiguration",
}

func vmID(c *call) string { return resourceID(c, vmKind.typ, c.val("name")) }

// vmBody is a parsed VM create or update.
type vmBody struct {
	*parsed
	nics     []vmNIC
	osDisk   map[string]any
	osName   string
	userData any
	// customData is the osProfile's customData, which a GET leaves out, when the body sets it.
	customData    string
	hasCustomData bool
}

func parseVM(c *call) (*vmBody, *apiError) {
	p, err := parseBody(c, vmKind)
	if err != nil {
		return nil, err
	}
	b := &vmBody{parsed: p, userData: p.props["userData"]}
	delete(p.props, "userData")
	hw, err := object(p.props, "hardwareProfile")
	if err != nil {
		return nil, err
	}
	if str(hw, "vmSize") == "" {
		return nil, requiredParameter("hardwareProfile.vmSize")
	}
	np, err := object(p.props, "networkProfile")
	if err != nil {
		return nil, err
	}
	if err := checkMembers(np, "NetworkProfile", "properties.networkProfile",
		"interconnectGroupProfile", "networkApiVersion", "networkInterfaceConfigurations", "networkInterfaces"); err != nil {
		return nil, err
	}
	if _, ok := np["networkInterfaceConfigurations"]; ok {
		return nil, unsupported("networkProfile.networkInterfaceConfigurations is not supported; create network interfaces and reference them")
	}
	if np == nil {
		return nil, requiredParameter("networkProfile")
	}
	refs, err := objects(np, "networkInterfaces")
	if err != nil {
		return nil, err
	}
	if len(refs) == 0 {
		return nil, newError(http.StatusBadRequest, "VirtualMachineMustHaveAtLeastOneNetworkInterface",
			"Virtual machine %s must have at least one network interface.", vmID(c))
	}
	for i, r := range refs {
		path := "properties.networkProfile.networkInterfaces[" + strconv.Itoa(i) + "]"
		if err := checkMembers(r, "NetworkInterfaceReference", path, "id", "properties"); err != nil {
			return nil, err
		}
		rp, err := object(r, "properties")
		if err != nil {
			return nil, err
		}
		if err := checkMembers(rp, "NetworkInterfaceReferenceProperties", path+".properties", "deleteOption", "primary"); err != nil {
			return nil, err
		}
		n := vmNIC{id: str(r, "id"), delete: strings.EqualFold(str(rp, "deleteOption"), "Delete")}
		n.primary, _ = boolean(rp, "primary")
		if n.id == "" {
			return nil, requiredParameter("networkProfile.networkInterfaces[" + strconv.Itoa(i) + "].id")
		}
		b.nics = append(b.nics, n)
	}
	if !slices.ContainsFunc(b.nics, func(n vmNIC) bool { return n.primary }) {
		b.nics[0].primary = true
	}
	storage, err := object(p.props, "storageProfile")
	if err != nil {
		return nil, err
	}
	if storage == nil {
		storage = map[string]any{}
		p.props["storageProfile"] = storage
	}
	if b.osDisk, err = object(storage, "osDisk"); err != nil {
		return nil, err
	}
	if b.osDisk == nil {
		b.osDisk = map[string]any{}
		storage["osDisk"] = b.osDisk
	}
	b.osName = str(b.osDisk, "name")
	os, err := object(p.props, "osProfile")
	if err != nil {
		return nil, err
	}
	if err := checkMembers(os, "OSProfile", "properties.osProfile", osProfileMembers...); err != nil {
		return nil, err
	}
	if os != nil {
		b.customData, b.hasCustomData = os["customData"].(string)
		delete(os, "adminPassword")
		delete(os, "customData")
	}
	return b, nil
}

// checkCreate checks what only a new VM needs.
func (b *vmBody) checkCreate() *apiError {
	if strings.EqualFold(str(b.osDisk, "createOption"), "Attach") {
		if refID(b.osDisk, "managedDisk") == "" {
			return requiredParameter("storageProfile.osDisk.managedDisk.id")
		}
		return nil
	}
	storage, _ := object(b.props, "storageProfile")
	if _, ok := storage["imageReference"]; !ok {
		return requiredParameter("storageProfile.imageReference")
	}
	os, _ := object(b.props, "osProfile")
	if os == nil {
		return requiredParameter("osProfile")
	}
	if str(os, "adminUsername") == "" {
		return requiredParameter("osProfile.adminUsername")
	}
	return nil
}

func (s *Server) putVM(c *call) (*reply, *apiError) {
	b, err := parseVM(c)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writableGroup(c); err != nil {
		return nil, err
	}
	id := vmID(c)
	existing, err := s.claim(id, "Update VM")
	if err != nil {
		return nil, err
	}
	if err := checkPrecondition(c.r, existing); err != nil {
		return nil, err
	}
	res, status := existing, http.StatusOK
	if res == nil {
		if err := b.checkCreate(); err != nil {
			return nil, err
		}
		res, status = s.newResource(c, vmKind, id, b.parsed), http.StatusCreated
	} else if err := s.checkVMUpdate(res, b); err != nil {
		return nil, err
	}
	if err := s.checkScaleSet(c, existing, b); err != nil {
		return nil, err
	}
	for i, n := range b.nics {
		target := s.settled(n.id)
		if target == nil || target.kind != nicKind {
			return nil, newError(http.StatusNotFound, "NotFound", "Resource %s not found.", n.id)
		}
		if target.loc != b.location {
			return nil, invalidParameter("networkProfile.networkInterfaces["+strconv.Itoa(i)+"].id",
				"Network interface %s was not found in location %s.", n.id, b.location)
		}
		if vm := target.nic.vm; vm != "" && key(vm) != key(id) {
			return nil, nicInUse(target.name, vm)
		}
		if pe := target.nic.pe; pe != "" {
			return nil, nicInUse(target.name, pe)
		}
	}
	if status == http.StatusCreated {
		if d := s.settled(refID(b.osDisk, "managedDisk")); d != nil && d.disk != nil && d.disk.vm != "" {
			return nil, diskAttached(d.name, d.disk.vm)
		}
	}
	disks, err := s.planDataDisks(existing, id, b.props)
	if err != nil {
		return nil, err
	}
	render := func() []byte { return encode(s.renderVM(res, "")) }
	paths := computeOps(c, b.location)
	if c.opFault != nil {
		op := s.begin(c, paths, 0, nil)
		if status != http.StatusCreated {
			return accepted(c, op, status, status, false, func() []byte { return withState(res, putState(status), render) }), nil
		}
		s.applyVM(res, b)
		s.resources[key(id)] = res
		res.state, res.vm.power, res.vm.failure, res.vm.changed = stateFailed, "", op.err, s.now()
		return accepted(c, op, status, status, false, func() []byte { return withState(res, stateCreating, render) }), nil
	}
	s.applyVM(res, b)
	s.applyDataDisks(res, disks)
	s.resources[key(id)] = res
	if res.vm.failure != nil {
		res.vm.power, res.vm.failure = powerStarting, nil
	}
	op := s.change(c, res, paths, 0, putState(status), func() {
		if res.vm.power == powerStarting {
			res.vm.power, res.vm.changed = powerRunning, s.now()
		}
	})
	if op.status == opInProgress && status == http.StatusCreated {
		res.vm.power = powerStarting
	}
	return accepted(c, op, status, status, false, render), nil
}

// checkVMUpdate rejects an update that changes what a VM cannot change. The caller holds s.mu.
func (s *Server) checkVMUpdate(res *resource, b *vmBody) *apiError {
	if res.loc != b.location {
		return wrongLocation(res.name, res.loc, b.location, res.group)
	}
	if b.osName != "" && !strings.EqualFold(b.osName, str(osDiskOf(res), "name")) {
		return changeNotAllowed("osDisk.name")
	}
	oldOS, _ := object(res.props, "osProfile")
	newOS, _ := object(b.props, "osProfile")
	if name := str(newOS, "computerName"); name != "" && oldOS != nil && !strings.EqualFold(name, str(oldOS, "computerName")) {
		return changeNotAllowed("computerName")
	}
	if b.hasCustomData && b.customData != res.vm.customData {
		return changeNotAllowed("customData")
	}
	if keys, ok := sshKeys(newOS); ok {
		if old, _ := sshKeys(oldOS); !bytes.Equal(encode(keys), encode(old)) {
			return changeNotAllowed("linuxConfiguration.ssh.publicKeys")
		}
	}
	return nil
}

// checkScaleSet checks the Flexible scale set that b's virtualMachineScaleSet
// names, which a VM joins only when it is created, and keeps the one an
// update of existing leaves out. The caller holds s.mu.
func (s *Server) checkScaleSet(c *call, existing *resource, b *vmBody) *apiError {
	_, given := b.props["virtualMachineScaleSet"]
	id := refID(b.props, "virtualMachineScaleSet")
	if existing != nil {
		old := refID(existing.props, "virtualMachineScaleSet")
		switch {
		case !given:
			if old != "" {
				b.props["virtualMachineScaleSet"] = existing.props["virtualMachineScaleSet"]
			}
			return nil
		case key(id) == key(old):
			return nil
		case old != "" && id != "":
			return changeNotAllowed("virtualMachineScaleSet.id")
		case old == "":
			return unsupported("attaching an existing VM to a scale set is not supported; set virtualMachineScaleSet when creating it")
		}
		return unsupported("detaching a VM from its scale set is not supported")
	}
	if id == "" {
		return nil
	}
	set := s.settled(id)
	if set == nil || set.kind != vmssKind {
		return newError(http.StatusNotFound, "NotFound", "The Virtual Machine Scale Set '%s' referenced by the Virtual Machine does not exist.", id)
	}
	if !set.scale.flexible {
		return newError(http.StatusConflict, "OperationNotAllowed",
			"This operation is not allowed because referenced Virtual Machine Scale Set '%s' does not have orchestration mode set to 'Flexible'.", set.id)
	}
	if spg, ok := boolean(set.props, "singlePlacementGroup"); !ok || spg {
		return newError(http.StatusBadRequest, "VmssDoesNotSupportAttachingWithSpg",
			"Virtual Machine Scale Set '%s' does not support attaching an existing Virtual Machine to it because the Virtual Machine Scale Set "+
				"has single placement group set to true or does not have single placement group explicitly set to false. "+
				"Please see https://aka.ms/vmo/attachdetach for more information.", set.name)
	}
	switch {
	case !set.inGroup(groupKey(c)):
		return unsupported("a VM must be in the resource group of its scale set %s", set.id)
	case set.loc != b.location:
		return unsupported("a VM must be in the location of its scale set %s", set.id)
	case b.props["availabilitySet"] != nil:
		return unsupported("a VM cannot have both an availabilitySet and a virtualMachineScaleSet")
	}
	vz, err := strs(b.top, "zones")
	if err != nil {
		return err
	}
	sz, _ := strs(set.top, "zones")
	if len(vz) != 0 || len(sz) != 0 {
		if len(vz) == 0 || len(sz) == 0 || slices.ContainsFunc(vz, func(z string) bool { return !slices.Contains(sz, z) }) {
			return unsupported("a VM in zones %v cannot join scale set %s in zones %v: "+
				"a regional VM joins a regional scale set, and a zonal one a scale set in its zone", vz, set.id, sz)
		}
	}
	return nil
}

// sshKeys returns the SSH public keys of a Linux osProfile, and whether it sets them.
func sshKeys(os map[string]any) (any, bool) {
	linux, _ := os["linuxConfiguration"].(map[string]any)
	ssh, _ := linux["ssh"].(map[string]any)
	keys, ok := ssh["publicKeys"]
	return keys, ok && keys != nil
}

// fillVM completes b with what Azure assigns a new VM: the OS disk's name, ID
// and type, and the computer name. The caller holds s.mu.
func (s *Server) fillVM(res *resource, b *vmBody) {
	disk := b.osDisk
	if res.vm != nil {
		old := osDiskOf(res)
		for _, k := range []string{"name", "osType", "createOption", "deleteOption"} {
			if v, ok := old[k]; ok && str(disk, k) == "" {
				disk[k] = v
			}
		}
		md, _ := disk["managedDisk"].(map[string]any)
		md = maps.Clone(md)
		if md == nil {
			md = map[string]any{}
		}
		md["id"] = refID(old, "managedDisk")
		disk["managedDisk"] = md
		if os, _ := object(b.props, "osProfile"); os == nil {
			if old, ok := res.props["osProfile"]; ok {
				b.props["osProfile"] = old
			}
		}
		return
	}
	if str(disk, "createOption") == "" {
		disk["createOption"] = "FromImage"
	}
	if str(disk, "deleteOption") == "" {
		disk["deleteOption"] = "Detach"
	}
	md, _ := disk["managedDisk"].(map[string]any)
	md = maps.Clone(md)
	if md == nil {
		md = map[string]any{}
	}
	if str(md, "id") == "" {
		if str(disk, "name") == "" {
			disk["name"] = res.name + "_OsDisk_1_" + s.newHex()
		}
		md["id"] = diskID(res.sub, res.group, str(disk, "name"))
	} else if str(disk, "name") == "" {
		disk["name"] = md["id"].(string)[strings.LastIndex(md["id"].(string), "/")+1:]
	}
	disk["managedDisk"] = md
	if str(disk, "osType") == "" {
		disk["osType"] = "Linux"
		if os, _ := object(b.props, "osProfile"); os != nil && os["windowsConfiguration"] != nil {
			disk["osType"] = "Windows"
		}
	}
	if os, _ := object(b.props, "osProfile"); os != nil && str(os, "computerName") == "" {
		os["computerName"] = res.name
	}
}

// osDiskOf returns the recorded OS disk of the VM res.
func osDiskOf(res *resource) map[string]any {
	storage, _ := res.props["storageProfile"].(map[string]any)
	disk, _ := storage["osDisk"].(map[string]any)
	return disk
}

// diskID is the ID Azure gives a managed disk it creates, with the group
// upper-cased as Azure writes it.
func diskID(sub, group, name string) string {
	return "/subscriptions/" + sub + "/resourceGroups/" + strings.ToUpper(group) + "/providers/Microsoft.Compute/disks/" + name
}

// applyVM records b as the body of res and attaches its interfaces. The caller holds s.mu.
func (s *Server) applyVM(res *resource, b *vmBody) {
	s.fillVM(res, b)
	created := res.vm == nil
	if created {
		res.vm = &vmState{power: powerRunning, changed: s.now()}
	}
	s.detachNICs(res, false)
	res.vm.nics, res.vm.userData = b.nics, b.userData
	if b.hasCustomData {
		res.vm.customData = b.customData
	}
	for _, n := range b.nics {
		s.resources[key(n.id)].nic.vm = res.id
	}
	s.update(res, b.parsed)
	if created {
		s.attachOSDisk(res)
	}
}

// detachNICs detaches the interfaces of the VM res, deleting those whose
// deleteOption is Delete when deleting is set. The caller holds s.mu.
func (s *Server) detachNICs(res *resource, deleting bool) {
	for _, n := range res.vm.nics {
		nic := s.resources[key(n.id)]
		if nic == nil || key(nic.nic.vm) != key(res.id) {
			continue
		}
		nic.nic.vm = ""
		if deleting && n.delete {
			s.remove(nic)
		}
	}
}

// primaryNIC returns the key of the primary interface of the VM id. The caller holds s.mu.
func (s *Server) primaryNIC(id string) string {
	vm := s.resources[key(id)]
	if vm == nil || vm.vm == nil {
		return ""
	}
	for _, n := range vm.vm.nics {
		if n.primary {
			return key(n.id)
		}
	}
	return ""
}

func (s *Server) renderVM(res *resource, expand string) map[string]any {
	m, props := envelope(res)
	props["vmId"] = res.guid
	props["timeCreated"] = timestamp(res.created)
	for e := range strings.SplitSeq(expand, ",") {
		switch strings.TrimSpace(e) {
		case "instanceView":
			props["instanceView"] = s.instanceView(res)
		case "userData":
			if res.vm.userData != nil {
				props["userData"] = res.vm.userData
			}
		}
	}
	return m
}

var provisioningDisplay = map[string]string{
	stateSucceeded: "Provisioning succeeded", stateCreating: "Creating", stateUpdating: "Updating", stateDeleting: "Deleting",
}

func statuses(state, power string, at time.Time) []any {
	return []any{
		map[string]any{
			"code": "ProvisioningState/" + strings.ToLower(state), "level": "Info",
			"displayStatus": provisioningDisplay[state], "time": timestamp(at),
		},
		map[string]any{"code": "PowerState/" + power, "level": "Info", "displayStatus": "VM " + power},
	}
}

func (s *Server) instanceView(res *resource) map[string]any {
	if f := res.vm.failure; f != nil && res.state == stateFailed {
		return map[string]any{"statuses": []any{map[string]any{
			"code": "ProvisioningState/failed/" + f.Code, "level": "Error",
			"displayStatus": "Provisioning failed", "message": f.Message, "time": timestamp(res.vm.changed),
		}}}
	}
	view := map[string]any{"statuses": statuses(res.state, res.vm.power, res.vm.changed)}
	if os, _ := object(res.props, "osProfile"); os != nil {
		view["computerName"] = str(os, "computerName")
	}
	return view
}

// checkExpand rejects an $expand the server does not model.
func checkExpand(expand string, allowed ...string) *apiError {
	if expand == "" {
		return nil
	}
	for e := range strings.SplitSeq(expand, ",") {
		if !slices.Contains(allowed, strings.TrimSpace(e)) {
			return invalidParameter("$expand", "The value '%s' of parameter '$expand' is not supported.", expand)
		}
	}
	return nil
}

func (s *Server) getVM(c *call) (*reply, *apiError) {
	expand := c.query("$expand")
	if err := checkExpand(expand, "instanceView", "userData"); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.readVM(c)
	if err != nil {
		return nil, err
	}
	return ok200(s.renderVM(res, expand)), nil
}

func (s *Server) readVM(c *call) (*resource, *apiError) {
	if err := s.readableGroup(c); err != nil {
		return nil, err
	}
	res := s.read(vmID(c))
	if res == nil {
		return nil, resourceNotFound(vmKind.typ, c.val("name"), c.val("rg"))
	}
	return res, nil
}

func (s *Server) vmInstanceView(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.readVM(c)
	if err != nil {
		return nil, err
	}
	return ok200(s.instanceView(res)), nil
}

func (s *Server) listVMs(c *call) (*reply, *apiError) {
	if f := c.query("$filter"); f != "" {
		return nil, unsupported("the $filter '%s' is not supported", f)
	}
	expand := c.query("$expand")
	if err := checkExpand(expand, "instanceView"); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.readableGroup(c); err != nil {
		return nil, err
	}
	return s.pageResources(c, s.listed(c, vmKind), func(res *resource) any { return s.renderVM(res, expand) })
}

// listAllVMs lists the VMs in the call's subscription. It takes the options
// Azure documents for the call: statusOnly, a $filter on a Flexible scale
// set's ID, and $expand=instanceView only with that filter.
func (s *Server) listAllVMs(c *call) (*reply, *apiError) {
	scaleSet := ""
	if f := c.query("$filter"); f != "" {
		id, rest, err := filterClause(f, "virtualMachineScaleSet/id")
		if err != nil || strings.TrimSpace(rest) != "" {
			return nil, unsupported("the $filter '%s' is not supported; use virtualMachineScaleSet/id eq '{id}'", f)
		}
		scaleSet = id
	}
	expand := c.query("$expand")
	if err := checkExpand(expand, "instanceView"); err != nil {
		return nil, err
	}
	if expand != "" && scaleSet == "" {
		return nil, invalidParameter("$expand", "The $expand option instanceView can only be specified with a valid $filter option.")
	}
	switch v := c.query("statusOnly"); v {
	case "", "false":
	case "true":
		expand = "instanceView"
	default:
		return nil, invalidParameter("statusOnly", "The value '%s' of parameter 'statusOnly' is not valid.", v)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.listedInSubscription(c, vmKind)
	if scaleSet != "" {
		items = slices.DeleteFunc(items, func(res *resource) bool { return key(refID(res.props, "virtualMachineScaleSet")) != key(scaleSet) })
	}
	return s.pageByID(c, items, func(res *resource) any { return s.renderVM(res, expand) })
}

// powerVM deallocates, powers off or starts a VM.
func (s *Server) powerVM(target string) handler {
	transition, verb := powerStarting, "start"
	switch target {
	case powerDeallocated:
		transition, verb = powerDeallocating, "deallocate"
	case powerStopped:
		transition, verb = powerStopping, "powerOff"
	}
	return func(c *call) (*reply, *apiError) {
		if c.query("hibernate") == "true" {
			return nil, unsupported("hibernation is not supported")
		}
		if v := c.query("skipShutdown"); v != "" && v != "true" && v != "false" {
			return nil, invalidParameter("skipShutdown", "The value '%s' of parameter 'skipShutdown' is not valid.", v)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := s.writableGroup(c); err != nil {
			return nil, err
		}
		res, err := s.claim(vmID(c), verb)
		if err != nil {
			return nil, err
		}
		if res == nil {
			return nil, resourceNotFound(vmKind.typ, c.val("name"), c.val("rg"))
		}
		op := s.change(c, res, computeOps(c, res.loc), http.StatusNoContent, stateUpdating, func() {
			res.vm.power, res.vm.changed = target, s.now()
			if target != powerStopped {
				s.powerChanged(res)
			}
		})
		if op.status == opInProgress {
			res.vm.power, res.vm.changed = transition, s.now()
		}
		return accepted(c, op, http.StatusOK, http.StatusAccepted, true, noBody), nil
	}
}

func (s *Server) deleteVM(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writableGroup(c); err != nil {
		return nil, err
	}
	if op := s.deletion(vmID(c)); op != nil {
		return accepted(c, op, http.StatusOK, http.StatusAccepted, true, noBody), nil
	}
	res, err := s.claim(vmID(c), "")
	if err != nil {
		return nil, err
	}
	if res == nil {
		return &reply{status: http.StatusNoContent}, nil
	}
	op := s.change(c, res, computeOps(c, res.loc), http.StatusNoContent, stateDeleting, func() { s.remove(res) })
	return accepted(c, op, http.StatusOK, http.StatusAccepted, true, noBody), nil
}

// VirtualMachine is a snapshot of a virtual machine.
type VirtualMachine struct {
	ID                string
	Name              string
	Location          string
	Tags              map[string]string
	VMID              string
	Size              string
	ProvisioningState string
	// PowerState is the VM's power state without its prefix, such as "running" or "deallocated".
	PowerState        string
	NetworkInterfaces []string
	OSDiskID          string
	// ScaleSet is the ID of the Flexible scale set the VM is in, if any.
	ScaleSet string
}

// VirtualMachines returns the virtual machines the server holds, those in
// Flexible scale sets included but not a Uniform scale set's VMs, ordered by ID.
func (s *Server) VirtualMachines() []VirtualMachine {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []VirtualMachine
	for _, res := range s.resources {
		if res.vm == nil {
			continue
		}
		hw, _ := object(res.props, "hardwareProfile")
		disk := osDiskOf(res)
		vm := VirtualMachine{
			ID: res.id, Name: res.name, Location: res.loc, Tags: maps.Clone(res.tags), VMID: res.guid,
			Size: str(hw, "vmSize"), ProvisioningState: res.state, PowerState: res.vm.power, OSDiskID: refID(disk, "managedDisk"),
			ScaleSet: refID(res.props, "virtualMachineScaleSet"),
		}
		for _, n := range res.vm.nics {
			vm.NetworkInterfaces = append(vm.NetworkInterfaces, n.id)
		}
		out = append(out, vm)
	}
	slices.SortFunc(out, func(a, b VirtualMachine) int { return cmp.Compare(a.ID, b.ID) })
	return out
}
