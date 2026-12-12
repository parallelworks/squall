package ec2

import (
	"cmp"
	"encoding/base64"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	statePending      = "pending"
	stateRunning      = "running"
	stateShuttingDown = "shutting-down"
	stateTerminated   = "terminated"
	stateStopping     = "stopping"
	stateStopped      = "stopped"

	defaultInstanceType = "m1.small"
	timeFormat          = "2006-01-02T15:04:05.000Z"
)

var stateCodes = map[string]int{
	statePending: 0, stateRunning: 16, stateShuttingDown: 32, stateTerminated: 48, stateStopping: 64, stateStopped: 80,
}

// settledState is the state each transitional state settles in.
var settledState = map[string]string{
	statePending: stateRunning, stateStopping: stateStopped, stateShuttingDown: stateTerminated,
}

// Instance is an EC2 instance.
type Instance struct {
	// Region is where the instance is. The server sets it.
	Region        string
	InstanceID    string
	ReservationID string
	ImageID       string
	InstanceType  string
	Architecture  string
	// State is pending, running, stopping, stopped, shutting-down or terminated.
	State            string
	AvailabilityZone string
	PlacementGroup   string
	PlacementGroupID string
	// NetworkInterfaceID, SubnetID and PrivateIPAddress are the primary
	// interface's, until the instance is terminated.
	NetworkInterfaceID string
	SubnetID           string
	PrivateIPAddress   string
	// NetworkInterfaceIDs are every interface attached to the instance, the
	// primary first, then the others it launched with and any
	// [Server.AttachNetworkInterface] attached, until it is terminated.
	NetworkInterfaceIDs []string
	// PublicIPAddress is the public IP address EC2 assigned the instance at
	// launch. It is released while the instance is stopped or has an Elastic
	// IP address.
	PublicIPAddress string
	RootDeviceName  string
	KeyName         string
	ClientToken     string
	// UserData is the user data, decoded.
	UserData     string
	EBSOptimized bool
	LaunchIndex  int
	LaunchTime   time.Time
	Tags         map[string]string
	// MetadataOptions, PrivateDNSNameOptions and CPUOptions are as launched,
	// with EC2's defaults for what the launch left out.
	MetadataOptions       MetadataOptions
	PrivateDNSNameOptions PrivateDNSNameOptions
	CPUOptions            CPUOptions

	assignPublic    bool
	metadataApplied bool
	wait            int
}

func (inst *Instance) clone() Instance {
	c := *inst
	c.NetworkInterfaceIDs = slices.Clone(inst.NetworkInterfaceIDs)
	c.Tags = maps.Clone(inst.Tags)
	return c
}

type instanceStateXML struct {
	Code int    `xml:"code"`
	Name string `xml:"name"`
}

func stateXML(state string) instanceStateXML {
	return instanceStateXML{stateCodes[state], state}
}

type placementXML struct {
	AvailabilityZone string `xml:"availabilityZone"`
	GroupName        string `xml:"groupName"`
	GroupID          string `xml:"groupId,omitempty"`
	Tenancy          string `xml:"tenancy"`
}

type stateReasonXML struct {
	Code    string `xml:"code"`
	Message string `xml:"message"`
}

type monitoringXML struct {
	State string `xml:"state"`
}

type instanceBlockDeviceXML struct {
	DeviceName string `xml:"deviceName"`
	EBS        struct {
		VolumeID            string `xml:"volumeId"`
		Status              string `xml:"status"`
		AttachTime          string `xml:"attachTime"`
		DeleteOnTermination bool   `xml:"deleteOnTermination"`
	} `xml:"ebs"`
}

type instanceXML struct {
	InstanceID         string                   `xml:"instanceId"`
	ImageID            string                   `xml:"imageId"`
	State              instanceStateXML         `xml:"instanceState"`
	PrivateDNSName     string                   `xml:"privateDnsName"`
	DNSName            string                   `xml:"dnsName"`
	Reason             string                   `xml:"reason"`
	KeyName            string                   `xml:"keyName,omitempty"`
	AmiLaunchIndex     int                      `xml:"amiLaunchIndex"`
	InstanceType       string                   `xml:"instanceType"`
	LaunchTime         string                   `xml:"launchTime"`
	Placement          placementXML             `xml:"placement"`
	Monitoring         monitoringXML            `xml:"monitoring"`
	SubnetID           string                   `xml:"subnetId,omitempty"`
	VPCID              string                   `xml:"vpcId,omitempty"`
	PrivateIPAddress   string                   `xml:"privateIpAddress,omitempty"`
	IPAddress          string                   `xml:"ipAddress,omitempty"`
	Groups             []groupXML               `xml:"groupSet>item"`
	StateReason        *stateReasonXML          `xml:"stateReason,omitempty"`
	Architecture       string                   `xml:"architecture"`
	RootDeviceType     string                   `xml:"rootDeviceType"`
	RootDeviceName     string                   `xml:"rootDeviceName,omitempty"`
	BlockDevices       []instanceBlockDeviceXML `xml:"blockDeviceMapping>item"`
	VirtualizationType string                   `xml:"virtualizationType"`
	ClientToken        string                   `xml:"clientToken"`
	Tags               []tagXML                 `xml:"tagSet>item,omitempty"`
	Hypervisor         string                   `xml:"hypervisor"`
	NetworkInterfaces  []interfaceXML           `xml:"networkInterfaceSet>item"`
	EBSOptimized       bool                     `xml:"ebsOptimized"`
	CPUOptions         cpuOptionsXML            `xml:"cpuOptions"`
	MetadataOptions    metadataOptionsXML       `xml:"metadataOptions"`
	PrivateDNSOptions  privateDNSNameOptionsXML `xml:"privateDnsNameOptions"`
}

type reservationXML struct {
	ReservationID string        `xml:"reservationId"`
	Instances     []instanceXML `xml:"instancesSet>item"`
}

// regionView answers what rendering and filtering instances need to know
// about the rest of a region. The caller holds s.mu while using it.
type regionView struct {
	rs      *regionState
	public  map[string]*Address
	volumes map[string][]*Volume
}

func (rs *regionState) view() *regionView {
	v := &regionView{rs: rs, public: rs.publicAddresses(), volumes: map[string][]*Volume{}}
	for _, id := range slices.Sorted(maps.Keys(rs.volumes)) {
		if vol := rs.volumes[id]; vol.InstanceID != "" {
			v.volumes[vol.InstanceID] = append(v.volumes[vol.InstanceID], vol)
		}
	}
	for _, vols := range v.volumes {
		slices.SortFunc(vols, func(a, b *Volume) int { return cmp.Compare(a.Device, b.Device) })
	}
	return v
}

// primary returns inst's primary interface while it is attached.
func (v *regionView) primary(inst *Instance) *NetworkInterface {
	if ni, ok := v.rs.interfaces[inst.NetworkInterfaceID]; ok && ni.InstanceID == inst.InstanceID {
		return ni
	}
	return nil
}

// attached returns the interfaces inst launched with that are still
// attached to it, the primary first.
func (rs *regionState) attached(inst *Instance) []*NetworkInterface {
	var out []*NetworkInterface
	for _, id := range inst.NetworkInterfaceIDs {
		if ni, ok := rs.interfaces[id]; ok && ni.InstanceID == inst.InstanceID {
			out = append(out, ni)
		}
	}
	return out
}

// vpcOf returns the VPC of inst's subnet, when the server holds the subnet.
func (v *regionView) vpcOf(inst *Instance) string {
	if sub, ok := v.rs.subnets[inst.SubnetID]; ok {
		return sub.VPCID
	}
	return ""
}

func (v *regionView) publicIP(inst *Instance) string {
	if a := v.public[inst.NetworkInterfaceID]; a != nil && v.primary(inst) != nil {
		return a.PublicIP
	}
	return ""
}

func (v *regionView) instanceXML(inst *Instance) instanceXML {
	out := instanceXML{
		InstanceID:     inst.InstanceID,
		ImageID:        inst.ImageID,
		State:          stateXML(inst.State),
		KeyName:        inst.KeyName,
		AmiLaunchIndex: inst.LaunchIndex,
		InstanceType:   inst.InstanceType,
		LaunchTime:     inst.LaunchTime.UTC().Format(timeFormat),
		Placement: placementXML{
			AvailabilityZone: inst.AvailabilityZone, GroupName: inst.PlacementGroup,
			GroupID: inst.PlacementGroupID, Tenancy: "default",
		},
		Monitoring:         monitoringXML{"disabled"},
		SubnetID:           inst.SubnetID,
		VPCID:              v.vpcOf(inst),
		PrivateIPAddress:   inst.PrivateIPAddress,
		IPAddress:          v.publicIP(inst),
		Architecture:       inst.Architecture,
		RootDeviceType:     "ebs",
		RootDeviceName:     inst.RootDeviceName,
		VirtualizationType: "hvm",
		ClientToken:        inst.ClientToken,
		Tags:               tagSet(inst.Tags),
		Hypervisor:         "xen",
		EBSOptimized:       inst.EBSOptimized,
		CPUOptions:         cpuOptionsXML(inst.CPUOptions),
		MetadataOptions:    inst.MetadataOptions.xml(inst.metadataApplied),
		PrivateDNSOptions:  privateDNSNameOptionsXML(inst.PrivateDNSNameOptions),
	}
	switch {
	case inst.PrivateIPAddress == "":
	case inst.PrivateDNSNameOptions.HostnameType == hostnameResourceName:
		out.PrivateDNSName = privateDNSName(inst.Region, inst.InstanceID)
	default:
		out.PrivateDNSName = privateDNSName(inst.Region, "ip-"+strings.ReplaceAll(inst.PrivateIPAddress, ".", "-"))
	}
	switch inst.State {
	case statePending:
		out.StateReason = &stateReasonXML{"pending", "pending"}
	case stateStopping, stateStopped, stateShuttingDown, stateTerminated:
		out.StateReason = &stateReasonXML{"Client.UserInitiatedShutdown", "Client.UserInitiatedShutdown: User initiated shutdown"}
	}
	if ni := v.primary(inst); ni != nil {
		for _, g := range ni.SecurityGroupIDs {
			out.Groups = append(out.Groups, groupXML{g})
		}
	}
	for _, ni := range v.rs.attached(inst) {
		out.NetworkInterfaces = append(out.NetworkInterfaces, ni.xml(v.public[ni.NetworkInterfaceID]))
	}
	for _, vol := range v.volumes[inst.InstanceID] {
		var d instanceBlockDeviceXML
		d.DeviceName = vol.Device
		d.EBS.VolumeID, d.EBS.Status, d.EBS.DeleteOnTermination = vol.VolumeID, vol.AttachmentState, vol.DeleteOnTermination
		d.EBS.AttachTime = vol.AttachTime.UTC().Format(timeFormat)
		out.BlockDevices = append(out.BlockDevices, d)
	}
	return out
}

func privateDNSName(region, host string) string {
	if region == "us-east-1" {
		return host + ".ec2.internal"
	}
	return host + "." + region + ".compute.internal"
}

// instanceFields returns the values of inst's DescribeInstances filters.
func (v *regionView) instanceFields(inst *Instance) func(string) ([]string, bool) {
	return func(name string) ([]string, bool) {
		switch name {
		case "architecture":
			return one(inst.Architecture), true
		case "availability-zone":
			return one(inst.AvailabilityZone), true
		case "block-device-mapping.volume-id":
			var ids []string
			for _, vol := range v.volumes[inst.InstanceID] {
				ids = append(ids, vol.VolumeID)
			}
			return ids, true
		case "client-token":
			return one(inst.ClientToken), true
		case "image-id":
			return one(inst.ImageID), true
		case "instance-id":
			return one(inst.InstanceID), true
		case "instance-state-code":
			return []string{strconv.Itoa(stateCodes[inst.State])}, true
		case "instance-state-name":
			return one(inst.State), true
		case "instance-type":
			return one(inst.InstanceType), true
		case "ip-address":
			return one(v.publicIP(inst)), true
		case "key-name":
			return one(inst.KeyName), true
		case "network-interface.network-interface-id":
			var ids []string
			for _, ni := range v.rs.attached(inst) {
				ids = append(ids, ni.NetworkInterfaceID)
			}
			return ids, true
		case "placement-group-name":
			return one(inst.PlacementGroup), true
		case "private-ip-address":
			return one(inst.PrivateIPAddress), true
		case "reservation-id":
			return one(inst.ReservationID), true
		case "subnet-id":
			return one(inst.SubnetID), true
		case "vpc-id":
			return one(v.vpcOf(inst)), true
		}
		return tagFilter(inst.Tags, name)
	}
}

// validID reports whether id is prefix, a hyphen and 8 or 17 hex digits.
func validID(prefix, id string) bool {
	rest, ok := strings.CutPrefix(id, prefix+"-")
	if !ok || len(rest) != 8 && len(rest) != 17 {
		return false
	}
	return strings.Trim(rest, "0123456789abcdef") == ""
}

func checkInstanceIDs(ids []string) *apiError {
	for _, id := range ids {
		if !validID("i", id) {
			return clientError("InvalidInstanceID.Malformed", "Invalid id: %q", id)
		}
	}
	return nil
}

func instanceNotFound(ids ...string) *apiError {
	if len(ids) == 1 {
		return clientError("InvalidInstanceID.NotFound", "The instance ID '%s' does not exist", ids[0])
	}
	return clientError("InvalidInstanceID.NotFound", "The instance IDs '%s' do not exist", strings.Join(ids, ", "))
}

// instance returns the instance with id. The caller holds s.mu.
func (rs *regionState) instance(id string) (*Instance, *apiError) {
	if err := checkInstanceIDs([]string{id}); err != nil {
		return nil, err
	}
	inst, ok := rs.instances[id]
	if !ok {
		return nil, instanceNotFound(id)
	}
	return inst, nil
}

// instancesNamed returns the instances with ids, in order. The caller holds s.mu.
func (rs *regionState) instancesNamed(ids []string) ([]*Instance, *apiError) {
	var out []*Instance
	var missing []string
	for _, id := range ids {
		if inst, ok := rs.instances[id]; ok {
			out = append(out, inst)
		} else {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return nil, instanceNotFound(missing...)
	}
	return out, nil
}

// transition starts inst toward the state it settles in. The caller holds s.mu.
func (s *Server) transition(inst *Instance, state string) {
	inst.State, inst.wait = state, max(s.settleAfter, 0)
}

// advance counts a describe of inst, settling it once enough have seen it in
// a transitional state. The caller holds s.mu.
func (s *Server) advance(rs *regionState, inst *Instance) {
	if _, ok := settledState[inst.State]; !ok || s.settleAfter < 0 {
		return
	}
	if inst.wait > 0 {
		inst.wait--
		return
	}
	s.settle(rs, inst)
}

// settle completes inst's transition. A terminated instance lets go of its
// interface and volumes, deleting those marked to delete on termination. The
// caller holds s.mu.
func (s *Server) settle(rs *regionState, inst *Instance) {
	next, ok := settledState[inst.State]
	if !ok {
		return
	}
	inst.State, inst.wait = next, 0
	inst.metadataApplied = true
	if next == stateRunning {
		for _, ni := range rs.attached(inst) {
			if ni.Status == attachmentAttaching {
				ni.settle()
			}
		}
	}
	if next != stateTerminated {
		return
	}
	s.releasePublicIP(inst)
	for _, ni := range rs.attached(inst) {
		if ni.DeleteOnTermination {
			s.removeInterface(rs, ni)
		} else {
			ni.release()
		}
	}
	inst.NetworkInterfaceID, inst.NetworkInterfaceIDs, inst.SubnetID, inst.PrivateIPAddress = "", nil, "", ""
	for _, vol := range rs.volumes {
		if vol.InstanceID != inst.InstanceID {
			continue
		}
		deleted := vol.DeleteOnTermination
		vol.detach()
		if deleted {
			s.finishDelete(rs, vol)
		}
	}
}

// releasePublicIP returns inst's public IP address to the pool. The caller holds s.mu.
func (s *Server) releasePublicIP(inst *Instance) {
	if inst.PublicIPAddress != "" {
		delete(s.publicIPs, inst.PublicIPAddress)
		inst.PublicIPAddress = ""
	}
}

// assignPublicIP gives inst a public IP address if it launched with one and
// has none, nor an Elastic IP address. The caller holds s.mu.
func (s *Server) assignPublicIP(rs *regionState, inst *Instance) {
	if !inst.assignPublic || inst.PublicIPAddress != "" || inst.State != statePending && inst.State != stateRunning ||
		rs.addressOn(inst.NetworkInterfaceID) != nil {
		return
	}
	inst.PublicIPAddress = s.allocatePublic()
	s.publicIPs[inst.PublicIPAddress] = inst.Region + "/" + inst.InstanceID
}

// launch is what a RunInstances call asks for.
type launch struct {
	image, instanceType     string
	count                   int
	subnet, privateIP       string
	interfaceID, desc       string
	groups, groupNames      []string
	public, deleteInterface bool
	// publicSet is whether the launch says whether to assign a public IP
	// address, rather than leaving it to the subnet.
	publicSet            bool
	zone, group, groupID string
	devices              []deviceOverride
	userData, keyName    string
	ebsOptimized         bool
	tags                 map[string]map[string]string
	token                string
	interfaceType        string
	// secondary are the network interfaces the launch creates beside the primary one.
	secondary []launchInterface
	metadata  MetadataOptions
	dnsName   PrivateDNSNameOptions
	cpu       CPUOptions
}

// launchInterface is a network interface a launch creates beside the primary one.
type launchInterface struct {
	subnet, privateIP, desc string
	groups                  []string
	interfaceType           string
	card, device            int
	deleteOnTermination     bool
}

// deviceOverride is a RunInstances block device mapping; the set fields say
// which of the image's settings it replaces.
type deviceOverride struct {
	BlockDeviceMapping
	setDelete, setEncrypted bool
}

type runRecord struct {
	reservationID string
	instanceIDs   []string
}

type runInstancesResponse struct {
	meta
	ReservationID string        `xml:"reservationId"`
	Instances     []instanceXML `xml:"instancesSet>item"`
}

func (s *Server) runTarget(c *call) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.tokenTarget(c, "instances"); ok {
		return c.region + "/" + id
	}
	c.id = unusedID(s, "i", s.lookupRegion(c.region).instances)
	return c.region + "/" + c.id
}

func parseLaunch(p *params) (*launch, *apiError) {
	l := &launch{instanceType: cmp.Or(p.get("InstanceType"), defaultInstanceType)}
	var err *apiError
	if l.image, err = p.required("ImageId"); err != nil {
		return nil, err
	}
	minCount, err := requiredInt(p, "MinCount")
	if err != nil {
		return nil, err
	}
	if l.count, err = requiredInt(p, "MaxCount"); err != nil {
		return nil, err
	}
	if minCount < 1 || l.count < minCount {
		return nil, invalidValue("Invalid value '%d' for minCount. Must be between 1 and maxCount (%d).", minCount, l.count)
	}
	l.subnet, l.privateIP, l.groups = p.get("SubnetId"), p.get("PrivateIpAddress"), p.list("SecurityGroupId")
	l.groupNames = p.list("SecurityGroup")
	if err := l.readInterface(p); err != nil {
		return nil, err
	}
	l.zone, l.group, l.groupID = p.get("Placement.AvailabilityZone"), p.get("Placement.GroupName"), p.get("Placement.GroupId")
	if t := p.get("Placement.Tenancy"); t != "" && t != "default" {
		return nil, invalidValue("squall: tenancy '%s' is not supported.", t)
	}
	if l.devices, err = readDevices(p); err != nil {
		return nil, err
	}
	if v := p.get("UserData"); v != "" {
		b, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			return nil, invalidValue("Invalid BASE64 encoding of user data.")
		}
		l.userData = string(b)
	}
	l.keyName = p.get("KeyName")
	if l.ebsOptimized, err = p.bool("EbsOptimized", false); err != nil {
		return nil, err
	}
	if l.tags, err = p.tagSpecs("instance", "volume", "network-interface"); err != nil {
		return nil, err
	}
	if l.metadata, err = readMetadataOptions(p); err != nil {
		return nil, err
	}
	if l.dnsName, err = readPrivateDNSNameOptions(p); err != nil {
		return nil, err
	}
	if l.cpu, err = readCPUOptions(p); err != nil {
		return nil, err
	}
	l.token = p.get("ClientToken")
	return l, p.done()
}

func requiredInt(p *params, key string) (int, *apiError) {
	if p.values.Get(key) == "" {
		return 0, missing(key)
	}
	return p.int(key)
}

func (l *launch) readInterface(p *params) *apiError {
	specs := p.indexes("NetworkInterface")
	if len(specs) == 0 {
		l.deleteInterface = true
		return nil
	}
	switch {
	case l.subnet != "":
		return clientError("InvalidParameterCombination", "Network interfaces and an instance-level subnet ID may not be specified on the same request")
	case len(l.groups) > 0 || len(l.groupNames) > 0:
		return clientError("InvalidParameterCombination", "Network interfaces and an instance-level security groups may not be specified on the same request")
	case l.privateIP != "":
		return clientError("InvalidParameterCombination", "Network interfaces and an instance-level private IP address may not be specified on the same request")
	}
	primary, otherCard := false, -1
	for _, n := range specs {
		k := "NetworkInterface." + n + "."
		if p.values.Get(k+"DeviceIndex") == "" {
			return invalidValue("Each network interface requires a device index.")
		}
		device, err := p.int(k + "DeviceIndex")
		if err != nil {
			return err
		}
		card, err := p.int(k + "NetworkCardIndex")
		if err != nil {
			return err
		}
		if device < 0 || card < 0 {
			return invalidValue("Invalid device index %d or network card index %d.", device, card)
		}
		switch {
		case device == 0 && card == 0 && !primary:
			primary = true
			if err := l.readPrimary(p, k); err != nil {
				return err
			}
			continue
		case device == 0 && otherCard < 0:
			otherCard = card
		}
		li, err := readSecondaryInterface(p, k)
		if err != nil {
			return err
		}
		li.device, li.card = device, card
		if device == 0 && card == 0 || slices.ContainsFunc(l.secondary, func(o launchInterface) bool { return o.card == card && o.device == device }) {
			return invalidValue("Each network interface requires a unique device index on its network card: %d is used more than once on network card %d.", device, card)
		}
		l.secondary = append(l.secondary, li)
	}
	switch {
	case !primary && otherCard > 0:
		return invalidValue("Invalid network card index %d. The primary network interface must be assigned to network card index 0.", otherCard)
	case !primary:
		return invalidValue("A primary network interface, at device index 0 on network card 0, is required.")
	case len(l.secondary) > 0 && l.public:
		return clientError("InvalidParameterCombination", "The associatePublicIPAddress parameter cannot be specified when launching with multiple network interfaces.")
	case len(l.secondary) > 0 && l.interfaceID != "":
		return invalidValue("squall: an existing network interface can only be the one network interface of a launch.")
	}
	return nil
}

// readPrimary reads the network interface at k, the primary one.
func (l *launch) readPrimary(p *params, k string) *apiError {
	l.interfaceID, l.subnet, l.privateIP = p.get(k+"NetworkInterfaceId"), p.get(k+"SubnetId"), p.get(k+"PrivateIpAddress")
	l.desc, l.groups = p.get(k+"Description"), p.list(k+"SecurityGroupId")
	var err *apiError
	if p.get(k+"InterfaceType") == interfaceTypeEFAOnly {
		return invalidValue("An efa-only network interface cannot be the primary network interface (device index 0).")
	}
	if l.interfaceType, err = p.enum(k+"InterfaceType", "", interfaceTypes...); err != nil {
		return err
	}
	l.publicSet = p.values.Has(k + "AssociatePublicIpAddress")
	if l.public, err = p.bool(k+"AssociatePublicIpAddress", false); err != nil {
		return err
	}
	if l.deleteInterface, err = p.bool(k+"DeleteOnTermination", l.interfaceID == ""); err != nil {
		return err
	}
	if l.interfaceID != "" && (l.subnet != "" || l.privateIP != "" || l.desc != "" || len(l.groups) > 0 || l.public) {
		return clientError("InvalidParameterCombination", "A network interface ID cannot be specified with a subnet, private IP address, description, security groups or public IP address.")
	}
	return nil
}

// readSecondaryInterface reads the network interface at k, one beside the primary.
func readSecondaryInterface(p *params, k string) (launchInterface, *apiError) {
	li := launchInterface{subnet: p.get(k + "SubnetId"), privateIP: p.get(k + "PrivateIpAddress"), desc: p.get(k + "Description"), groups: p.list(k + "SecurityGroupId")}
	if p.get(k+"NetworkInterfaceId") != "" {
		return li, invalidValue("squall: an existing network interface can only be the one network interface of a launch.")
	}
	var err *apiError
	if li.interfaceType, err = p.enum(k+"InterfaceType", "", append(slices.Clone(interfaceTypes), interfaceTypeEFAOnly)...); err != nil {
		return li, err
	}
	if li.interfaceType == interfaceTypeEFAOnly && li.privateIP != "" {
		return li, invalidValue("An efa-only network interface cannot have a private IP address.")
	}
	if public, err := p.bool(k+"AssociatePublicIpAddress", false); err != nil {
		return li, err
	} else if public {
		return li, clientError("InvalidParameterCombination", "The associatePublicIPAddress parameter cannot be specified when launching with multiple network interfaces.")
	}
	if li.deleteOnTermination, err = p.bool(k+"DeleteOnTermination", true); err != nil {
		return li, err
	}
	return li, nil
}

func readDevices(p *params) ([]deviceOverride, *apiError) {
	var out []deviceOverride
	for _, n := range p.indexes("BlockDeviceMapping") {
		k := "BlockDeviceMapping." + n + "."
		var d deviceOverride
		var err *apiError
		if d.DeviceName, err = p.required(k + "DeviceName"); err != nil {
			return nil, err
		}
		d.SnapshotID, d.VolumeType = p.get(k+"Ebs.SnapshotId"), p.get(k+"Ebs.VolumeType")
		if d.VolumeSize, err = p.int(k + "Ebs.VolumeSize"); err != nil {
			return nil, err
		}
		if d.Iops, err = p.int(k + "Ebs.Iops"); err != nil {
			return nil, err
		}
		if d.Throughput, err = p.int(k + "Ebs.Throughput"); err != nil {
			return nil, err
		}
		d.setDelete, d.setEncrypted = p.values.Has(k+"Ebs.DeleteOnTermination"), p.values.Has(k+"Ebs.Encrypted")
		if d.DeleteOnTermination, err = p.bool(k+"Ebs.DeleteOnTermination", true); err != nil {
			return nil, err
		}
		if d.Encrypted, err = p.bool(k+"Ebs.Encrypted", false); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// devicesFor merges l's block device mappings into image's.
func (l *launch) devicesFor(image *Image) ([]BlockDeviceMapping, *apiError) {
	out := slices.Clone(image.BlockDeviceMappings)
	for _, d := range l.devices {
		i := slices.IndexFunc(out, func(m BlockDeviceMapping) bool { return m.DeviceName == d.DeviceName })
		if i < 0 {
			if d.VolumeSize == 0 && d.SnapshotID == "" {
				return nil, clientError("InvalidBlockDeviceMapping", "The device '%s' needs a volume size or a snapshot ID.", d.DeviceName)
			}
			m := d.BlockDeviceMapping
			if err := checkVolume(m); err != nil {
				return nil, err
			}
			if m.VolumeSize == 0 {
				m.VolumeSize = defaultVolumeSize
			}
			out = append(out, m)
			continue
		}
		m := &out[i]
		if d.VolumeSize != 0 {
			if d.VolumeSize < m.VolumeSize {
				return nil, clientError("InvalidBlockDeviceMapping", "Volume of size %dGB is smaller than snapshot '%s', expect size >= %dGB",
					d.VolumeSize, m.SnapshotID, m.VolumeSize)
			}
			m.VolumeSize = d.VolumeSize
		}
		if d.VolumeType != "" && d.VolumeType != m.VolumeType {
			m.VolumeType, m.Iops, m.Throughput = d.VolumeType, 0, 0
		}
		given := BlockDeviceMapping{VolumeType: m.VolumeType, Iops: d.Iops, Throughput: d.Throughput}
		if m.VolumeType == "io1" || m.VolumeType == "io2" {
			given.Iops = cmp.Or(d.Iops, m.Iops)
		}
		if err := checkVolume(given); err != nil {
			return nil, err
		}
		if m.VolumeType == "gp2" {
			m.Iops = 0
		}
		m.Iops, m.Throughput = cmp.Or(d.Iops, m.Iops), cmp.Or(d.Throughput, m.Throughput)
		if d.setDelete {
			m.DeleteOnTermination = d.DeleteOnTermination
		}
		if d.setEncrypted {
			m.Encrypted = d.Encrypted
		}
	}
	for i := range out {
		fillVolume(&out[i])
	}
	return out, nil
}

func (s *Server) runInstances(c *call) (response, *apiError) {
	l, err := parseLaunch(c.p)
	if err != nil {
		return nil, err
	}
	fingerprint := c.p.fingerprint()
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.replay(c.region, "instances", l.token, fingerprint)
	if err != nil {
		return nil, err
	}
	if t != nil {
		run := t.created.(runRecord)
		rs := s.lookupRegion(c.region)
		v := rs.view()
		resp := &runInstancesResponse{ReservationID: run.reservationID}
		for _, id := range run.instanceIDs {
			if inst, ok := rs.instances[id]; ok {
				resp.Instances = append(resp.Instances, v.instanceXML(inst))
			}
		}
		return resp, nil
	}
	rs := s.lookupRegion(c.region)
	image, devices, ni, err := s.checkLaunch(rs, c.region, l)
	if err != nil {
		return nil, err
	}
	rs = s.region(c.region)
	reservation := s.newID("r")
	now := time.Now()
	zone := l.zone
	run := runRecord{reservationID: reservation}
	undo := &launchUndo{}
	primaryID, secondaryIDs := s.reserveAddresses(rs, c.region, l, ni, undo)
	for i := range l.count {
		id := c.id
		if i > 0 || id == "" {
			id = unusedID(s, "i", rs.instances)
		}
		attached := ni
		if attached == nil {
			created, err := s.storeInterface(c.region, NetworkInterface{
				NetworkInterfaceID: primaryID, SubnetID: l.subnet, AvailabilityZone: zone, Description: l.desc,
				PrivateIPAddress: l.privateIP, SecurityGroupIDs: l.groups, Tags: maps.Clone(l.tags["network-interface"]),
				InstanceID: id, InterfaceType: l.interfaceType,
			})
			if err != nil {
				return nil, s.undoLaunch(rs, undo, err)
			}
			undo.interfaces = append(undo.interfaces, created.NetworkInterfaceID)
			attached = created
			s.attaching(attached)
		} else {
			s.attach(attached, id)
			undo.attached = attached
		}
		attached.DeleteOnTermination = l.deleteInterface
		interfaceIDs := []string{attached.NetworkInterfaceID}
		for j, li := range l.secondary {
			created, err := s.storeInterface(c.region, NetworkInterface{
				NetworkInterfaceID: secondaryIDs[j], SubnetID: li.subnet, AvailabilityZone: zone, Description: li.desc,
				PrivateIPAddress: li.privateIP, SecurityGroupIDs: li.groups, Tags: maps.Clone(l.tags["network-interface"]),
				InstanceID: id, InterfaceType: li.interfaceType, DeviceIndex: li.device, NetworkCardIndex: li.card,
			})
			if err != nil {
				return nil, s.undoLaunch(rs, undo, err)
			}
			undo.interfaces = append(undo.interfaces, created.NetworkInterfaceID)
			s.attaching(created)
			created.DeleteOnTermination = li.deleteOnTermination
			interfaceIDs = append(interfaceIDs, created.NetworkInterfaceID)
		}
		for _, m := range devices {
			vol := s.newVolume(rs, "", c.region, zone, m, l.tags["volume"], now)
			vol.State, vol.InstanceID, vol.Device, vol.AttachmentState = statusInUse, id, m.DeviceName, attachmentAttached
			vol.DeleteOnTermination, vol.AttachTime = m.DeleteOnTermination, now
			undo.volumes = append(undo.volumes, vol.VolumeID)
		}
		inst := &Instance{
			Region: c.region, InstanceID: id, ReservationID: reservation, ImageID: image.ImageID,
			InstanceType: l.instanceType, Architecture: image.Architecture, AvailabilityZone: zone,
			PlacementGroup: l.group, PlacementGroupID: l.groupID, NetworkInterfaceID: attached.NetworkInterfaceID,
			NetworkInterfaceIDs: interfaceIDs, SubnetID: attached.SubnetID,
			PrivateIPAddress: attached.PrivateIPAddress, RootDeviceName: image.RootDeviceName, KeyName: l.keyName,
			ClientToken: l.token, UserData: l.userData, EBSOptimized: l.ebsOptimized, LaunchIndex: i, LaunchTime: now,
			Tags: maps.Clone(l.tags["instance"]), MetadataOptions: l.metadata, PrivateDNSNameOptions: l.dnsName,
			CPUOptions: l.cpu, assignPublic: l.public,
		}
		s.transition(inst, statePending)
		rs.instances[id] = inst
		undo.instances = append(undo.instances, id)
		s.assignPublicIP(rs, inst)
		run.instanceIDs = append(run.instanceIDs, id)
	}
	s.remember(c.region, "instances", l.token, fingerprint, run.instanceIDs[0], run)
	v := rs.view()
	resp := &runInstancesResponse{ReservationID: reservation}
	for _, id := range run.instanceIDs {
		resp.Instances = append(resp.Instances, v.instanceXML(rs.instances[id]))
	}
	return resp, nil
}

// launchUndo is what a launch has changed so far: what it created, the
// addresses it reserved and the existing interface it attached.
type launchUndo struct {
	interfaces, volumes, instances, reserved []string
	attached                                 *NetworkInterface
}

// reserveAddresses holds the private IP addresses l asks for, under the IDs
// of the interfaces that will take them, so an interface that takes the next
// free address cannot take one another interface of the launch asked for.
// It returns the primary interface's ID and the secondary interfaces' IDs
// by index, each empty for an interface that asks for no address. The caller
// holds s.mu.
func (s *Server) reserveAddresses(rs *regionState, region string, l *launch, ni *NetworkInterface, undo *launchUndo) (string, map[int]string) {
	reserve := func(subnet, ip string) string {
		id := unusedID(s, "eni", rs.interfaces)
		key := privateKey(region, subnet, ip)
		s.privateIPs[key] = id
		undo.reserved = append(undo.reserved, key)
		return id
	}
	var primary string
	if ni == nil && l.privateIP != "" {
		primary = reserve(l.subnet, l.privateIP)
	}
	secondary := map[int]string{}
	for j, li := range l.secondary {
		if li.privateIP != "" {
			secondary[j] = reserve(li.subnet, li.privateIP)
		}
	}
	return primary, secondary
}

// undoLaunch reverts what a launch that failed with err changed, so it
// leaves nothing behind, and returns err. The caller holds s.mu.
func (s *Server) undoLaunch(rs *regionState, undo *launchUndo, err *apiError) *apiError {
	for _, id := range undo.instances {
		if inst, ok := rs.instances[id]; ok {
			s.releasePublicIP(inst)
			delete(rs.instances, id)
		}
	}
	for _, id := range undo.volumes {
		delete(rs.volumes, id)
	}
	for _, id := range undo.interfaces {
		if ni, ok := rs.interfaces[id]; ok {
			s.removeInterface(rs, ni)
		}
	}
	if undo.attached != nil {
		undo.attached.release()
	}
	for _, key := range undo.reserved {
		delete(s.privateIPs, key)
	}
	return err
}

// checkLaunch checks everything a launch could fail on before it changes
// anything, and returns the image, the block devices and the existing
// interface to attach, if any. It fills in l's CPU options with the instance
// type's defaults. The caller holds s.mu.
func (s *Server) checkLaunch(rs *regionState, region string, l *launch) (*Image, []BlockDeviceMapping, *NetworkInterface, *apiError) {
	image, err := rs.image(l.image)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := s.checkInstanceType(l.instanceType, image.Architecture, "InvalidParameterValue"); err != nil {
		return nil, nil, nil, err
	}
	if l.cpu, err = cpuOptionsFor(l.cpu, s.instanceTypes[l.instanceType]); err != nil {
		return nil, nil, nil, err
	}
	if l.group != "" || l.groupID != "" {
		pg, err := rs.placementGroup(l.group, l.groupID)
		if err != nil {
			return nil, nil, nil, err
		}
		if pg.State == stateDeleting {
			return nil, nil, nil, placementGroupUnknown(cmp.Or(l.group, l.groupID))
		}
		l.group, l.groupID = pg.GroupName, pg.GroupID
	}
	if l.zone != "" && !strings.HasPrefix(l.zone, region) {
		return nil, nil, nil, invalidValue("Invalid availability zone: [%s]", l.zone)
	}
	if l.count > 1 && (l.interfaceID != "" || l.privateIP != "") {
		return nil, nil, nil, clientError("InvalidParameterCombination", "A network interface ID or private IP address cannot be specified when launching more than one instance.")
	}
	var ni *NetworkInterface
	switch {
	case l.interfaceID != "":
		var ok bool
		if ni, ok = rs.interfaces[l.interfaceID]; !ok {
			return nil, nil, nil, interfaceNotFound(l.interfaceID)
		}
		if ni.Status != statusAvailable {
			return nil, nil, nil, clientError("InvalidNetworkInterface.InUse", "Interface: [%s] in use.", l.interfaceID)
		}
		if l.interfaceType != "" && l.interfaceType != cmp.Or(ni.InterfaceType, interfaceTypeDefault) {
			return nil, nil, nil, clientError("InvalidParameterCombination", "The network interface '%s' is of type %s, not %s.", ni.NetworkInterfaceID, cmp.Or(ni.InterfaceType, interfaceTypeDefault), l.interfaceType)
		}
		if l.zone != "" && l.zone != ni.AvailabilityZone {
			return nil, nil, nil, clientError("InvalidParameterCombination", "The network interface '%s' is in %s, not %s.", ni.NetworkInterfaceID, ni.AvailabilityZone, l.zone)
		}
	case l.subnet == "":
		sub, err := rs.defaultSubnet(s.availabilityZones(region), l.zone)
		if err != nil {
			return nil, nil, nil, err
		}
		l.subnet = sub.SubnetID
	case len(l.groupNames) > 0:
		return nil, nil, nil, clientError("InvalidParameterCombination", "The parameter groupName cannot be used with the parameter subnet")
	}
	if len(l.groupNames) > 0 {
		named, err := rs.groupsNamed(l.groupNames)
		if err != nil {
			return nil, nil, nil, err
		}
		l.groups = append(l.groups, named...)
	}
	if ni == nil {
		if l.groups, err = rs.groupsFor(l.subnet, l.groups); err != nil {
			return nil, nil, nil, err
		}
	}
	if sub, ok := rs.subnets[l.subnet]; ok && ni == nil {
		if l.zone != "" && l.zone != sub.AvailabilityZone {
			return nil, nil, nil, invalidValue("The subnet '%s' is in %s, not %s.", sub.SubnetID, sub.AvailabilityZone, l.zone)
		}
		if !l.publicSet && len(l.secondary) == 0 {
			l.public = sub.MapPublicIPOnLaunch
		}
	}
	l.zone = cmp.Or(l.zone, region+"a")
	if sub, ok := rs.subnets[l.subnet]; ok {
		l.zone = sub.AvailabilityZone
	}
	if ni != nil {
		l.zone = ni.AvailabilityZone
	}
	if err := s.checkNetwork(rs, region, l, ni); err != nil {
		return nil, nil, nil, err
	}
	devices, err := l.devicesFor(image)
	if err != nil {
		return nil, nil, nil, err
	}
	return image, devices, ni, nil
}

// cardInterface is an interface of an instance, by network card and whether
// it is an EFA interface.
type cardInterface struct {
	card int
	efa  bool
}

func isEFA(interfaceType string) bool {
	return interfaceType == interfaceTypeEFA || interfaceType == interfaceTypeEFAOnly
}

// fitsNetworkCards checks interfaces against the network cards and EFA
// support of t.
func fitsNetworkCards(t InstanceType, interfaces []cardInterface) *apiError {
	perCard := make([]int, len(t.NetworkCards))
	efa := 0
	for _, ci := range interfaces {
		if ci.card >= len(t.NetworkCards) {
			return invalidValue("Invalid network card index %d. The instance type %s has network cards 0 to %d.", ci.card, t.InstanceType, len(t.NetworkCards)-1)
		}
		perCard[ci.card]++
		if ci.efa {
			efa++
		}
	}
	for card, n := range perCard {
		if limit := t.NetworkCards[card].MaximumNetworkInterfaces; n > limit {
			return clientError("AttachmentLimitExceeded", "The network card %d of instance type %s takes at most %d network interfaces.", card, t.InstanceType, limit)
		}
	}
	switch {
	case efa > 0 && !t.EFASupported:
		return clientError("InvalidParameterCombination", "The instance type %s does not support Elastic Fabric Adapter (EFA) network interfaces.", t.InstanceType)
	case efa > t.MaximumEFAInterfaces:
		return clientError("InvalidParameterCombination", "The instance type %s takes at most %d EFA network interfaces.", t.InstanceType, t.MaximumEFAInterfaces)
	}
	return nil
}

// checkNetwork checks l's network interfaces against the network cards of
// its instance type and the subnets they go in, in l.zone, and fills in each
// secondary interface's subnet and security groups. ni is the existing
// interface the launch attaches, if any. The caller holds s.mu.
func (s *Server) checkNetwork(rs *regionState, region string, l *launch, ni *NetworkInterface) *apiError {
	primaryType := l.interfaceType
	if ni != nil {
		primaryType = ni.InterfaceType
	}
	interfaces := []cardInterface{{0, isEFA(primaryType)}}
	for _, li := range l.secondary {
		interfaces = append(interfaces, cardInterface{li.card, isEFA(li.interfaceType)})
	}
	if err := fitsNetworkCards(s.instanceTypes[l.instanceType], interfaces); err != nil {
		return err
	}
	need := map[string]int{}
	if ni == nil {
		need[l.subnet] += l.count
	}
	requested := map[string]bool{}
	claim := func(subnet, ip string) (string, *apiError) {
		addr, err := netip.ParseAddr(ip)
		if err != nil || !addr.Is4() {
			return "", invalidValue("Invalid private IP address '%s'.", ip)
		}
		ip = addr.String()
		key := privateKey(region, subnet, ip)
		if _, taken := s.privateIPs[key]; taken || requested[key] {
			return "", clientError("InvalidIPAddress.InUse", "Address %s is in use.", ip)
		}
		if sub, ok := rs.subnets[subnet]; ok && !sub.usable(addr) {
			return "", invalidValue("Address %s does not fall within the subnet's address range", ip)
		}
		requested[key] = true
		return ip, nil
	}
	if ni == nil && l.privateIP != "" {
		var err *apiError
		if l.privateIP, err = claim(l.subnet, l.privateIP); err != nil {
			return err
		}
	}
	for i := range l.secondary {
		li := &l.secondary[i]
		li.subnet = cmp.Or(li.subnet, l.subnet)
		var err *apiError
		if li.groups, err = rs.groupsFor(li.subnet, li.groups); err != nil {
			return err
		}
		if sub, held := rs.subnets[li.subnet]; held && sub.AvailabilityZone != l.zone {
			return invalidValue("The subnet '%s' is in %s, not %s.", sub.SubnetID, sub.AvailabilityZone, l.zone)
		}
		if li.privateIP != "" {
			if l.count > 1 {
				return clientError("InvalidParameterCombination", "A network interface ID or private IP address cannot be specified when launching more than one instance.")
			}
			if li.privateIP, err = claim(li.subnet, li.privateIP); err != nil {
				return err
			}
		}
		if li.interfaceType != interfaceTypeEFAOnly {
			need[li.subnet] += l.count
		}
	}
	for _, id := range slices.Sorted(maps.Keys(need)) {
		if sub, ok := rs.subnets[id]; ok && rs.free(sub) < need[id] {
			return insufficientAddresses(id)
		}
	}
	return nil
}

type describeInstancesResponse struct {
	meta
	Reservations []reservationXML `xml:"reservationSet>item"`
	NextToken    string           `xml:"nextToken,omitempty"`
}

func (s *Server) describeInstances(c *call) (response, *apiError) {
	ids := c.p.list("InstanceId")
	if err := checkInstanceIDs(ids); err != nil {
		return nil, err
	}
	empty := &regionView{rs: &regionState{}}
	filters, err := c.p.filters(empty.instanceFields(&Instance{}))
	if err != nil {
		return nil, err
	}
	limit, after, err := c.p.page("instancesSet", len(ids) > 0, maxResults, "i")
	if err != nil {
		return nil, err
	}
	if err := c.p.done(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	if _, err := rs.instancesNamed(ids); err != nil {
		return nil, err
	}
	var asked []*Instance
	for _, id := range slices.Sorted(maps.Keys(rs.instances)) {
		if len(ids) == 0 || slices.Contains(ids, id) {
			inst := rs.instances[id]
			s.advance(rs, inst)
			asked = append(asked, inst)
		}
	}
	v := rs.view()
	asked = slices.DeleteFunc(asked, func(inst *Instance) bool { return !matchFilters(filters, v.instanceFields(inst)) })
	page, next := paginate(asked, func(inst *Instance) string { return inst.InstanceID }, after, limit)
	resp := &describeInstancesResponse{NextToken: next}
	index := map[string]int{}
	for _, inst := range page {
		i, ok := index[inst.ReservationID]
		if !ok {
			i = len(resp.Reservations)
			index[inst.ReservationID] = i
			resp.Reservations = append(resp.Reservations, reservationXML{ReservationID: inst.ReservationID})
		}
		resp.Reservations[i].Instances = append(resp.Reservations[i].Instances, v.instanceXML(inst))
	}
	return resp, nil
}

type stateChangeXML struct {
	InstanceID    string           `xml:"instanceId"`
	CurrentState  instanceStateXML `xml:"currentState"`
	PreviousState instanceStateXML `xml:"previousState"`
}

type stateChangeResponse struct {
	meta
	Instances []stateChangeXML `xml:"instancesSet>item"`
}

// changeStates checks every instance the call names with check and only then
// changes each with change, so a call that fails changes nothing.
func (s *Server) changeStates(c *call, check func(*Instance) *apiError, change func(*regionState, *Instance)) (response, *apiError) {
	ids := c.p.list("InstanceId")
	if len(ids) == 0 {
		return nil, missing("InstanceId")
	}
	if err := checkInstanceIDs(ids); err != nil {
		return nil, err
	}
	if err := c.p.done(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	insts, err := rs.instancesNamed(ids)
	if err != nil {
		return nil, err
	}
	for _, inst := range insts {
		if err := check(inst); err != nil {
			return nil, err
		}
	}
	resp := &stateChangeResponse{}
	for _, inst := range insts {
		previous := inst.State
		change(rs, inst)
		resp.Instances = append(resp.Instances, stateChangeXML{inst.InstanceID, stateXML(inst.State), stateXML(previous)})
	}
	return resp, nil
}

func incorrectState(inst *Instance, verb string) *apiError {
	return clientError("IncorrectInstanceState", "The instance '%s' is not in a state from which it can be %s.", inst.InstanceID, verb)
}

func (s *Server) startInstances(c *call) (response, *apiError) {
	return s.changeStates(c, func(inst *Instance) *apiError {
		switch inst.State {
		case stateStopped, statePending, stateRunning:
			return nil
		}
		return incorrectState(inst, "started")
	}, func(rs *regionState, inst *Instance) {
		if inst.State == stateStopped {
			s.transition(inst, statePending)
			s.assignPublicIP(rs, inst)
		}
	})
}

// readShutdownFlags reads the Force and SkipOsShutdown flags of a stop or
// terminate, which change nothing here: no instance runs an OS to shut down.
func readShutdownFlags(p *params) *apiError {
	for _, key := range []string{"Force", "SkipOsShutdown"} {
		if _, err := p.bool(key, false); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) stopInstances(c *call) (response, *apiError) {
	if err := readShutdownFlags(c.p); err != nil {
		return nil, err
	}
	return s.changeStates(c, func(inst *Instance) *apiError {
		switch inst.State {
		case stateRunning, stateStopping, stateStopped:
			return nil
		}
		return incorrectState(inst, "stopped")
	}, func(_ *regionState, inst *Instance) {
		if inst.State == stateRunning {
			s.transition(inst, stateStopping)
			s.releasePublicIP(inst)
		}
	})
}

func (s *Server) terminateInstances(c *call) (response, *apiError) {
	if err := readShutdownFlags(c.p); err != nil {
		return nil, err
	}
	return s.changeStates(c, func(*Instance) *apiError { return nil }, func(_ *regionState, inst *Instance) {
		if inst.State != stateShuttingDown && inst.State != stateTerminated {
			s.transition(inst, stateShuttingDown)
			s.releasePublicIP(inst)
		}
	})
}

// deleteOnTermination is a block device mapping of ModifyInstanceAttribute:
// whether terminating the instance deletes the volume at device.
type deleteOnTermination struct {
	device   string
	volumeID string
	delete   bool
}

func readDeleteOnTermination(p *params) ([]deleteOnTermination, *apiError) {
	var out []deleteOnTermination
	for _, n := range p.indexes("BlockDeviceMapping") {
		k := "BlockDeviceMapping." + n + "."
		device, err := p.required(k + "DeviceName")
		if err != nil {
			return nil, err
		}
		d := deleteOnTermination{device: device, volumeID: p.get(k + "Ebs.VolumeId")}
		if d.delete, err = p.bool(k+"Ebs.DeleteOnTermination", true); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

func (s *Server) modifyInstanceAttribute(c *call) (response, *apiError) {
	id, err := c.p.required("InstanceId")
	if err != nil {
		return nil, err
	}
	instanceType := c.p.get("InstanceType.Value")
	attribute := c.p.get("Attribute")
	switch attribute {
	case "", "blockDeviceMapping":
	case "instanceType":
		instanceType = c.p.get("Value")
	default:
		return nil, invalidValue("squall: only the instanceType and blockDeviceMapping attributes can be modified.")
	}
	mappings, err := readDeleteOnTermination(c.p)
	if err != nil {
		return nil, err
	}
	switch {
	case instanceType != "" && len(mappings) > 0:
		return nil, clientError("InvalidParameterCombination", "Fields for multiple attribute types specified: instanceType, blockDeviceMapping")
	case instanceType == "" && len(mappings) == 0 && attribute == "blockDeviceMapping":
		return nil, missing("BlockDeviceMapping")
	case instanceType == "" && len(mappings) == 0:
		return nil, missing("InstanceType")
	}
	if err := c.p.done(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	inst, err := rs.instance(id)
	if err != nil {
		return nil, err
	}
	if len(mappings) > 0 {
		return setDeleteOnTermination(rs, id, mappings)
	}
	if err := s.checkInstanceType(instanceType, inst.Architecture, "InvalidInstanceAttributeValue"); err != nil {
		return nil, err
	}
	if inst.State != stateStopped {
		return nil, clientError("IncorrectInstanceState", "The instance '%s' is not in the 'stopped' state.", id)
	}
	var interfaces []cardInterface
	for _, ni := range rs.attached(inst) {
		interfaces = append(interfaces, cardInterface{ni.NetworkCardIndex, isEFA(ni.InterfaceType)})
	}
	if err := fitsNetworkCards(s.instanceTypes[instanceType], interfaces); err != nil {
		return nil, err
	}
	cpu := s.instanceTypes[instanceType].defaultCPUOptions()
	cpu.AmdSevSnp = inst.CPUOptions.AmdSevSnp
	inst.InstanceType, inst.CPUOptions = instanceType, cpu
	return &returnResponse{Return: true}, nil
}

// setDeleteOnTermination applies mappings to the volumes attached to the
// instance id, or to none unless every mapping names one. The caller holds s.mu.
func setDeleteOnTermination(rs *regionState, id string, mappings []deleteOnTermination) (response, *apiError) {
	vols := make([]*Volume, len(mappings))
	for i, m := range mappings {
		for _, vol := range rs.volumes {
			if vol.InstanceID == id && vol.Device == m.device {
				vols[i] = vol
			}
		}
		switch {
		case vols[i] == nil:
			return nil, clientError("InvalidBlockDeviceMapping", "No device is attached to instance %s at %s", id, m.device)
		case m.volumeID != "" && m.volumeID != vols[i].VolumeID:
			return nil, clientError("InvalidBlockDeviceMapping", "The volume %s is not attached to instance %s at %s", m.volumeID, id, m.device)
		}
	}
	for i, m := range mappings {
		vols[i].DeleteOnTermination = m.delete
	}
	return &returnResponse{Return: true}, nil
}

// Instances returns every instance the server holds, terminated ones
// included, ordered by region and ID.
func (s *Server) Instances() []Instance {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Instance
	for _, region := range slices.Sorted(maps.Keys(s.regions)) {
		rs := s.regions[region]
		for _, id := range slices.Sorted(maps.Keys(rs.instances)) {
			out = append(out, rs.instances[id].clone())
		}
	}
	return out
}

// LookupInstance returns the instance with id in region.
func (s *Server) LookupInstance(region, id string) (Instance, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, ok := s.lookupRegion(region).instances[id]
	if !ok {
		return Instance{}, false
	}
	return inst.clone(), true
}

// Settle completes every transition in progress, as enough describes would:
// pending instances run, stopping ones stop, shutting-down ones terminate,
// volumes finish creating, deleting, attaching and detaching, snapshots
// complete or fail, network interfaces finish attaching and detaching,
// placement groups finish creating or deleting, and NAT gateways and transit
// gateway attachments finish creating or deleting.
func (s *Server) Settle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rs := range s.regions {
		for _, inst := range rs.instances {
			s.settle(rs, inst)
		}
		for _, vol := range rs.volumes {
			s.settleVolume(rs, vol)
		}
		for _, snap := range rs.snapshots {
			snap.settle()
		}
		for _, ni := range rs.interfaces {
			ni.settle()
		}
		for _, pg := range rs.placementGroups {
			s.settlePlacementGroup(rs, pg)
		}
		for _, nat := range rs.natGateways {
			s.settleNAT(rs, nat)
		}
		for _, a := range rs.transitGatewayAttachments {
			a.settle()
		}
	}
}

// ForgetInstance removes the terminated instance with id in region, as EC2
// does some time after it terminates.
func (s *Server) ForgetInstance(region, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(region)
	inst, ok := rs.instances[id]
	if !ok {
		return fmt.Errorf("instance %s in %s: %w", id, region, ErrNotFound)
	}
	if inst.State != stateTerminated {
		return fmt.Errorf("ec2: instance %s is %s, not terminated", id, inst.State)
	}
	delete(rs.instances, id)
	return nil
}
