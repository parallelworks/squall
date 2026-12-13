package core

import (
	"encoding/base64"
	"maps"
	"net/http"
	"slices"

	"github.com/parallelworks/squall/internal/oci"
)

// Shape is a shape instances launch with.
type Shape struct {
	Name string
	// Flex shapes take a shape config of OCPUs and memory.
	Flex bool
	// Ocpus and MemoryInGBs are a fixed shape's size, or a flex shape's
	// default OCPUs and memory for each.
	Ocpus       float32
	MemoryInGBs float32
}

var defaultShapes = []Shape{
	{Name: "VM.Standard.E4.Flex", Flex: true, Ocpus: 1, MemoryInGBs: 16},
	{Name: "VM.Standard.E5.Flex", Flex: true, Ocpus: 1, MemoryInGBs: 12},
	{Name: "VM.Standard3.Flex", Flex: true, Ocpus: 1, MemoryInGBs: 16},
	{Name: "VM.Standard.A1.Flex", Flex: true, Ocpus: 1, MemoryInGBs: 6},
	{Name: "VM.Standard2.1", Ocpus: 1, MemoryInGBs: 15},
	{Name: "VM.Standard2.2", Ocpus: 2, MemoryInGBs: 30},
	{Name: "VM.Standard2.4", Ocpus: 4, MemoryInGBs: 60},
	{Name: "VM.Standard.E2.1.Micro", Ocpus: 1, MemoryInGBs: 1},
}

// Image is an image instances launch from.
type Image struct {
	ID              string
	DisplayName     string
	OperatingSystem string
	// SizeInMBs is the size of the boot volume a launch from the image makes
	// unless it asks for another. The default is 47694, OCI's example.
	SizeInMBs int64
}

// Instance is a compute instance.
type Instance struct {
	Resource
	AvailabilityDomain string            `json:"availabilityDomain"`
	FaultDomain        string            `json:"faultDomain"`
	Region             string            `json:"region"`
	Shape              string            `json:"shape"`
	ShapeConfig        ShapeConfig       `json:"shapeConfig"`
	ImageID            string            `json:"imageId"`
	SourceDetails      SourceDetails     `json:"sourceDetails"`
	Metadata           map[string]string `json:"metadata"`
	ExtendedMetadata   map[string]any    `json:"extendedMetadata"`
	LaunchMode         string            `json:"launchMode"`
	LaunchOptions      LaunchOptions     `json:"launchOptions"`

	bootVolume string
}

// ShapeConfig is an instance's size.
type ShapeConfig struct {
	Ocpus       float32 `json:"ocpus"`
	MemoryInGBs float32 `json:"memoryInGBs"`
	Vcpus       int     `json:"vcpus"`
}

// SourceDetails is the image an instance booted from.
type SourceDetails struct {
	SourceType          string `json:"sourceType"`
	ImageID             string `json:"imageId"`
	BootVolumeSizeInGBs int64  `json:"bootVolumeSizeInGBs,omitempty"`
	BootVolumeVpusPerGB int64  `json:"bootVolumeVpusPerGB,omitempty"`
}

// LaunchOptions are an instance's launch options.
type LaunchOptions struct {
	BootVolumeType                  string `json:"bootVolumeType"`
	Firmware                        string `json:"firmware"`
	NetworkType                     string `json:"networkType"`
	RemoteDataVolumeType            string `json:"remoteDataVolumeType"`
	IsPvEncryptionInTransitEnabled  bool   `json:"isPvEncryptionInTransitEnabled"`
	IsConsistentVolumeNamingEnabled bool   `json:"isConsistentVolumeNamingEnabled"`
}

func (i *Instance) clone() Instance {
	out := *i
	out.Resource = i.Resource.clone()
	out.Metadata = oci.CloneFreeform(i.Metadata)
	out.ExtendedMetadata = maps.Clone(i.ExtendedMetadata)
	if out.ExtendedMetadata == nil {
		out.ExtendedMetadata = map[string]any{}
	}
	return out
}

var instanceStates = []string{"MOVING", "PROVISIONING", "RUNNING", "STARTING", "STOPPING", "STOPPED", "CREATING_IMAGE", "TERMINATING", "TERMINATED"}

type vnicDetails struct {
	AssignPublicIP         *bool             `json:"assignPublicIp"`
	AssignPrivateDNSRecord *bool             `json:"assignPrivateDnsRecord"`
	DefinedTags            oci.DefinedTags   `json:"definedTags"`
	DisplayName            *string           `json:"displayName"`
	FreeformTags           map[string]string `json:"freeformTags"`
	HostnameLabel          *string           `json:"hostnameLabel"`
	NsgIDs                 []string          `json:"nsgIds"`
	PrivateIP              *string           `json:"privateIp"`
	SkipSourceDestCheck    *bool             `json:"skipSourceDestCheck"`
	SubnetID               *string           `json:"subnetId"`
}

type launchRequest struct {
	AvailabilityDomain *string           `json:"availabilityDomain"`
	CompartmentID      *string           `json:"compartmentId"`
	CreateVnicDetails  *vnicDetails      `json:"createVnicDetails"`
	DefinedTags        oci.DefinedTags   `json:"definedTags"`
	DisplayName        *string           `json:"displayName"`
	ExtendedMetadata   map[string]any    `json:"extendedMetadata"`
	FaultDomain        *string           `json:"faultDomain"`
	FreeformTags       map[string]string `json:"freeformTags"`
	HostnameLabel      *string           `json:"hostnameLabel"`
	ImageID            *string           `json:"imageId"`
	Metadata           map[string]string `json:"metadata"`
	Shape              *string           `json:"shape"`
	ShapeConfig        *struct {
		Ocpus       *float32 `json:"ocpus"`
		MemoryInGBs *float32 `json:"memoryInGBs"`
	} `json:"shapeConfig"`
	SourceDetails *struct {
		SourceType          string  `json:"sourceType"`
		ImageID             *string `json:"imageId"`
		BootVolumeSizeInGBs *int64  `json:"bootVolumeSizeInGBs"`
		BootVolumeVpusPerGB *int64  `json:"bootVolumeVpusPerGB"`
	} `json:"sourceDetails"`
	SubnetID                       *string `json:"subnetId"`
	IsPvEncryptionInTransitEnabled *bool   `json:"isPvEncryptionInTransitEnabled"`
}

// launch is a launch request after the checks that need no stored state.
type launch struct {
	inst     Instance
	subnet   string
	vnic     vnicDetails
	hostname string
}

func (s *Server) parseLaunch(req launchRequest) (launch, *oci.Error) {
	var l launch
	switch {
	case deref(req.CompartmentID) == "":
		return l, oci.MissingParameter("compartmentId")
	case deref(req.AvailabilityDomain) == "":
		return l, oci.MissingParameter("availabilityDomain")
	case deref(req.Shape) == "":
		return l, oci.MissingParameter("shape")
	}
	ad, ok := s.availabilityDomain(*req.AvailabilityDomain)
	if !ok {
		return l, oci.InvalidParameter("The availability domain %q does not exist.", *req.AvailabilityDomain)
	}
	shape, ok := s.shapes[*req.Shape]
	if !ok {
		return l, oci.InvalidParameter("The shape %q does not exist.", *req.Shape)
	}
	cfg := ShapeConfig{Ocpus: shape.Ocpus, MemoryInGBs: shape.MemoryInGBs}
	if sc := req.ShapeConfig; sc != nil {
		if !shape.Flex {
			return l, oci.InvalidParameter("The shape %s is not a flexible shape and takes no shapeConfig.", shape.Name)
		}
		if sc.Ocpus != nil {
			cfg.Ocpus = *sc.Ocpus
		}
		cfg.MemoryInGBs = cfg.Ocpus * shape.MemoryInGBs / shape.Ocpus
		if sc.MemoryInGBs != nil {
			cfg.MemoryInGBs = *sc.MemoryInGBs
		}
	}
	if shape.Flex {
		switch {
		case cfg.Ocpus < 1 || cfg.Ocpus > 64:
			return l, oci.InvalidParameter("The shape %s takes 1 to 64 OCPUs, not %g.", shape.Name, cfg.Ocpus)
		case cfg.MemoryInGBs < cfg.Ocpus || cfg.MemoryInGBs > 64*cfg.Ocpus || cfg.MemoryInGBs > 1024:
			return l, oci.InvalidParameter("The shape %s takes 1 to 64 GB of memory per OCPU, at most 1024 GB, not %g GB for %g OCPUs.", shape.Name, cfg.MemoryInGBs, cfg.Ocpus)
		}
	}
	cfg.Vcpus = int(cfg.Ocpus * 2)
	src := SourceDetails{SourceType: "image", ImageID: deref(req.ImageID)}
	if sd := req.SourceDetails; sd != nil {
		if sd.SourceType != "image" {
			return l, oci.InvalidParameter("squall: sourceType %q is not supported; only image is.", sd.SourceType)
		}
		if sd.ImageID != nil {
			src.ImageID = *sd.ImageID
		}
		if sd.BootVolumeSizeInGBs != nil {
			if n := *sd.BootVolumeSizeInGBs; n < 50 || n > 32768 {
				return l, oci.InvalidParameter("bootVolumeSizeInGBs must be from 50 to 32768, not %d.", n)
			}
			src.BootVolumeSizeInGBs = *sd.BootVolumeSizeInGBs
		}
		if sd.BootVolumeVpusPerGB != nil {
			if err := checkVpus(*sd.BootVolumeVpusPerGB, 10); err != nil {
				return l, err
			}
			src.BootVolumeVpusPerGB = *sd.BootVolumeVpusPerGB
		}
	}
	if src.ImageID == "" {
		return l, oci.MissingParameter("sourceDetails.imageId")
	}
	fd := deref(req.FaultDomain)
	if fd != "" && !slices.Contains([]string{"FAULT-DOMAIN-1", "FAULT-DOMAIN-2", "FAULT-DOMAIN-3"}, fd) {
		return l, oci.InvalidParameter("The fault domain %q does not exist.", fd)
	}
	size := 0
	for k, v := range req.Metadata {
		size += len(k) + len(v)
	}
	if size > 32000 {
		return l, oci.InvalidParameter("The metadata can hold at most 32000 bytes.")
	}
	if ud, ok := req.Metadata["user_data"]; ok {
		if _, err := base64.StdEncoding.DecodeString(ud); err != nil {
			return l, oci.InvalidParameter("metadata user_data must be base64-encoded.")
		}
	}
	if req.CreateVnicDetails != nil {
		l.vnic = *req.CreateVnicDetails
	}
	if len(l.vnic.NsgIDs) > 0 {
		return l, oci.InvalidParameter("squall: network security groups are not supported.")
	}
	l.subnet = cmpOr(deref(l.vnic.SubnetID), deref(req.SubnetID))
	if l.subnet == "" {
		return l, oci.MissingParameter("createVnicDetails.subnetId")
	}
	if a, b := deref(l.vnic.HostnameLabel), deref(req.HostnameLabel); a != "" && b != "" && a != b {
		return l, oci.InvalidParameter("hostnameLabel %q and createVnicDetails.hostnameLabel %q differ.", b, a)
	}
	l.hostname = cmpOr(deref(l.vnic.HostnameLabel), deref(req.HostnameLabel))
	l.inst = Instance{
		CompartmentID: *req.CompartmentID, DisplayName: deref(req.DisplayName), FreeformTags: req.FreeformTags, DefinedTags: req.DefinedTags,
		AvailabilityDomain: ad, FaultDomain: cmpOr(fd, "FAULT-DOMAIN-1"), Region: s.region, Shape: shape.Name, ShapeConfig: cfg,
		ImageID: src.ImageID, SourceDetails: src, Metadata: req.Metadata, ExtendedMetadata: req.ExtendedMetadata, LaunchMode: "PARAVIRTUALIZED",
		LaunchOptions: LaunchOptions{
			BootVolumeType: "PARAVIRTUALIZED", Firmware: "UEFI_64", NetworkType: "PARAVIRTUALIZED", RemoteDataVolumeType: "PARAVIRTUALIZED",
			IsPvEncryptionInTransitEnabled: deref(req.IsPvEncryptionInTransitEnabled), IsConsistentVolumeNamingEnabled: true,
		},
	}
	return l, nil
}

func (s *Server) launchInstance(c *oci.Call) (oci.Reply, *oci.Error) {
	var req launchRequest
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	l, err := s.parseLaunch(req)
	if err != nil {
		return oci.Reply{}, err
	}
	compartment := l.inst.CompartmentID
	if err := s.checkCompartment(compartment); err != nil {
		return oci.Reply{}, err
	}
	if c.Check(s.policy, compartment, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	if err := s.checkTags(c, compartment, l.inst.FreeformTags, l.inst.DefinedTags); err != nil {
		return oci.Reply{}, err
	}
	if err := s.checkTags(c, compartment, l.vnic.FreeformTags, l.vnic.DefinedTags); err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	im, ok := s.images[l.inst.ImageID]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	sn, ok := s.subnets[l.subnet]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	if st := sn.val.LifecycleState; st != "AVAILABLE" {
		return oci.Reply{}, notAvailable("Subnet", l.subnet, st)
	}
	if sn.val.AvailabilityDomain != "" && sn.val.AvailabilityDomain != l.inst.AvailabilityDomain {
		return oci.Reply{}, oci.InvalidParameter("The subnet %s is in the availability domain %s, not %s.", l.subnet, sn.val.AvailabilityDomain, l.inst.AvailabilityDomain)
	}
	public := !sn.val.ProhibitPublicIPOnVnic
	if l.vnic.AssignPublicIP != nil {
		if *l.vnic.AssignPublicIP && sn.val.ProhibitPublicIPOnVnic {
			return oci.Reply{}, oci.InvalidParameter("The subnet %s prohibits public IPs on its VNICs.", l.subnet)
		}
		public = *l.vnic.AssignPublicIP
	}
	inst := l.inst
	inst.Resource = s.newResource("instance", compartment, inst.DisplayName, "PROVISIONING", inst.FreeformTags, inst.DefinedTags)
	vnicID := s.newID("vnic")
	p, err := s.newPrivateIP(sn, compartment, inst.AvailabilityDomain, "", l.hostname, deref(l.vnic.PrivateIP), vnicID, true)
	if err != nil {
		return oci.Reply{}, err
	}
	vnic := &entry[Vnic]{etag: s.etag(), val: Vnic{
		Resource: Resource{
			ID: vnicID, CompartmentID: compartment, DisplayName: cmpOr(deref(l.vnic.DisplayName), inst.DisplayName), LifecycleState: "PROVISIONING",
			TimeCreated: inst.TimeCreated, FreeformTags: oci.CloneFreeform(l.vnic.FreeformTags), DefinedTags: oci.CloneDefined(l.vnic.DefinedTags),
		},
		AvailabilityDomain: inst.AvailabilityDomain, HostnameLabel: l.hostname, IsPrimary: true, MacAddress: s.mac(),
		PrivateIP: p.val.IPAddress, SkipSourceDestCheck: deref(l.vnic.SkipSourceDestCheck), SubnetID: l.subnet, NsgIDs: []string{},
		instance: inst.ID, privateIPID: p.val.ID,
	}}
	if public {
		ip := s.addPublicIP(compartment, inst.AvailabilityDomain, "PRIVATE_IP", p.val.ID, "EPHEMERAL")
		vnic.val.PublicIP, vnic.val.publicIPID = ip.IPAddress, ip.ID
	}
	att := &entry[VnicAttachment]{etag: s.etag(), val: VnicAttachment{
		Resource:           s.newResource("vnicattachment", compartment, "", "ATTACHING", nil, nil),
		AvailabilityDomain: inst.AvailabilityDomain, InstanceID: inst.ID, SubnetID: l.subnet, vnic: vnicID,
	}}
	att.val.DisplayName = ""
	s.addBootVolume(&inst, im)
	e := &entry[Instance]{val: inst, etag: s.etag()}
	s.instances[inst.ID], s.vnics[vnicID], s.attachments[att.val.ID] = e, vnic, att
	reply := oci.Reply{Status: http.StatusOK, Body: inst.clone(), ETag: e.etag}
	e.pending.Begin(s.settleAfter, func() {
		if c.Fail != nil {
			s.terminated(e, false)
			return
		}
		e.val.LifecycleState, e.etag = "RUNNING", s.etag()
		att.val.LifecycleState, att.val.VnicID, att.etag = "ATTACHED", vnicID, s.etag()
		vnic.val.LifecycleState, vnic.etag = "AVAILABLE", s.etag()
	})
	return reply, nil
}

// terminated finishes an instance's termination: it is TERMINATED, its VNIC
// attachments DETACHED, their VNICs and addresses gone, and its boot volume
// TERMINATED unless preserved. The caller holds s.mu.
func (s *Server) terminated(e *entry[Instance], preserve bool) {
	e.val.LifecycleState, e.etag, e.gone = "TERMINATED", s.etag(), s.now()
	if bv := s.bootVolumeOf(&e.val); bv != nil {
		bv.pending.Finish()
		bv.val.instance = ""
		if !preserve {
			end(s, bv)
		}
	}
	for _, a := range s.attachments {
		if a.val.InstanceID != e.val.ID {
			continue
		}
		a.val.LifecycleState, a.val.VnicID, a.etag = "DETACHED", "", s.etag()
		if v, ok := s.vnics[a.val.vnic]; ok {
			s.dropPrivateIP(v.val.privateIPID)
			delete(s.publicIPs, v.val.publicIPID)
			delete(s.vnics, a.val.vnic)
		}
	}
}

func (s *Server) getInstance(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(s, c, s.instances, observeSelf)
}

func (s *Server) listInstances(c *oci.Call) (oci.Reply, *oci.Error) {
	lq, err := parseList(c, instanceStates, "availabilityDomain", "capacityReservationId", "computeClusterId")
	if err != nil {
		return oci.Reply{}, err
	}
	q := c.R.URL.Query()
	if q.Has("capacityReservationId") || q.Has("computeClusterId") {
		return oci.Reply{}, oci.InvalidParameter("squall: capacity reservations and compute clusters are not supported.")
	}
	ad := q.Get("availabilityDomain")
	s.mu.Lock()
	defer s.mu.Unlock()
	return list(s, c, lq, s.instances, observeSelf, func(i *Instance) bool { return ad == "" || equalFold(i.AvailabilityDomain, ad) })
}

// actions are an action's in-progress state and end state by the state it
// starts from, and the states in which it changes nothing.
var actions = map[string]struct {
	from, during, to string
	noop             []string
}{
	"START":     {"STOPPED", "STARTING", "RUNNING", []string{"RUNNING", "STARTING"}},
	"STOP":      {"RUNNING", "STOPPING", "STOPPED", []string{"STOPPED", "STOPPING"}},
	"SOFTSTOP":  {"RUNNING", "STOPPING", "STOPPED", []string{"STOPPED", "STOPPING"}},
	"RESET":     {"RUNNING", "STOPPING", "RUNNING", nil},
	"SOFTRESET": {"RUNNING", "STOPPING", "RUNNING", nil},
}

func (s *Server) instanceAction(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q, "action"); err != nil {
		return oci.Reply{}, err
	}
	name, err := oci.Required(q, "action")
	if err != nil {
		return oci.Reply{}, err
	}
	act, ok := actions[name]
	switch {
	case ok:
	case slices.Contains([]string{"SENDDIAGNOSTICINTERRUPT", "DIAGNOSTICREBOOT", "REBOOTMIGRATE"}, name):
		return oci.Reply{}, oci.InvalidParameter("squall: the action %s is not supported.", name)
	default:
		return oci.Reply{}, oci.InvalidParameter("Invalid action %q.", name)
	}
	if len(c.Body) > 0 {
		var details struct {
			ActionType                string `json:"actionType"`
			AllowDenseRebootMigration *bool  `json:"allowDenseRebootMigration"`
		}
		if err := oci.Decode(c.Body, &details); err != nil {
			return oci.Reply{}, err
		}
	}
	id := c.R.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.instances[id]
	if !ok || e.val.LifecycleState == "TERMINATED" {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	if err := c.IfMatch(e.etag); err != nil {
		return oci.Reply{}, err
	}
	state := e.val.LifecycleState
	switch {
	case slices.Contains(act.noop, state) && (!e.pending.Active() || e.to == act.to):
		return oci.Reply{Status: http.StatusOK, Body: e.val.clone(), ETag: e.etag}, nil
	case state != act.from:
		return oci.Reply{}, oci.IncorrectState("The instance %s is %s; %s needs it %s.", id, state, name, act.from)
	}
	e.val.LifecycleState, e.etag, e.to = act.during, s.etag(), act.to
	reply := oci.Reply{Status: http.StatusOK, Body: e.val.clone(), ETag: e.etag}
	e.pending.Begin(s.settleAfter, func() {
		to := act.to
		if c.Fail != nil {
			to = state
		}
		e.val.LifecycleState, e.etag = to, s.etag()
	})
	return reply, nil
}

func (s *Server) terminateInstance(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q, "preserveBootVolume", "preserveDataVolumesCreatedAtLaunch", "recycleLevel"); err != nil {
		return oci.Reply{}, err
	}
	preserve, _, err := oci.Bool(q, "preserveBootVolume")
	if err != nil {
		return oci.Reply{}, err
	}
	if _, _, err := oci.Bool(q, "preserveDataVolumesCreatedAtLaunch"); err != nil {
		return oci.Reply{}, err
	}
	if err := oci.OneOf(q, "recycleLevel", "ALL", "FULL_RECYCLE"); err != nil {
		return oci.Reply{}, err
	}
	id := c.R.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.instances[id]
	if !ok || e.val.LifecycleState == "TERMINATED" {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	if err := c.IfMatch(e.etag); err != nil {
		return oci.Reply{}, err
	}
	if e.val.LifecycleState == "TERMINATING" {
		return oci.Reply{Status: http.StatusNoContent}, nil
	}
	e.pending.Finish()
	if e.val.LifecycleState == "TERMINATED" {
		return oci.Reply{Status: http.StatusNoContent}, nil
	}
	was := e.val.LifecycleState
	e.val.LifecycleState, e.etag = "TERMINATING", s.etag()
	for _, a := range s.attachments {
		if a.val.InstanceID == id && a.val.LifecycleState == "ATTACHED" {
			a.val.LifecycleState, a.etag = "DETACHING", s.etag()
		}
	}
	bv := s.bootVolumeOf(&e.val)
	if bv != nil && !preserve {
		bv.pending.Finish()
		bv.val.LifecycleState, bv.etag = "TERMINATING", s.etag()
	}
	e.pending.Begin(s.settleAfter, func() {
		if c.Fail != nil {
			e.val.LifecycleState, e.etag = was, s.etag()
			for _, a := range s.attachments {
				if a.val.InstanceID == id && a.val.LifecycleState == "DETACHING" {
					a.val.LifecycleState, a.etag = "ATTACHED", s.etag()
				}
			}
			if bv != nil && bv.val.LifecycleState == "TERMINATING" {
				bv.val.LifecycleState, bv.etag = "AVAILABLE", s.etag()
			}
			return
		}
		s.terminated(e, preserve)
	})
	return oci.Reply{Status: http.StatusNoContent}, nil
}

func (s *Server) listVnicAttachments(c *oci.Call) (oci.Reply, *oci.Error) {
	lq, err := parseList(c, nil, "availabilityDomain", "instanceId", "vnicId")
	if err != nil {
		return oci.Reply{}, err
	}
	q := c.R.URL.Query()
	ad, instance, vnic := q.Get("availabilityDomain"), q.Get("instanceId"), q.Get("vnicId")
	s.mu.Lock()
	defer s.mu.Unlock()
	return list(s, c, lq, s.attachments, func(e *entry[VnicAttachment]) {
		if inst, ok := s.instances[e.val.InstanceID]; ok {
			inst.pending.Observe()
		}
	}, func(a *VnicAttachment) bool {
		return (ad == "" || equalFold(a.AvailabilityDomain, ad)) && (instance == "" || a.InstanceID == instance) && (vnic == "" || a.vnic == vnic)
	})
}

// Instances returns every instance, sorted by OCID, as a get would show it
// now.
func (s *Server) Instances() []Instance { return snapshot(s, s.instances) }

// VnicAttachments returns every VNIC attachment, sorted by OCID.
func (s *Server) VnicAttachments() []VnicAttachment { return snapshot(s, s.attachments) }

// Vcns returns every VCN, sorted by OCID.
func (s *Server) Vcns() []Vcn { return snapshot(s, s.vcns) }

// InternetGateways returns every internet gateway, sorted by OCID.
func (s *Server) InternetGateways() []InternetGateway { return snapshot(s, s.internetGateways) }

// NatGateways returns every NAT gateway, sorted by OCID.
func (s *Server) NatGateways() []NatGateway { return snapshot(s, s.natGateways) }

// RouteTables returns every route table, sorted by OCID.
func (s *Server) RouteTables() []RouteTable { return snapshot(s, s.routeTables) }

// SecurityLists returns every security list, sorted by OCID.
func (s *Server) SecurityLists() []SecurityList { return snapshot(s, s.securityLists) }

// DhcpOptions returns every set of DHCP options, sorted by OCID.
func (s *Server) DhcpOptions() []DhcpOptions { return snapshot(s, s.dhcpOptions) }
