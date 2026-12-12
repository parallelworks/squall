package ec2

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
)

const (
	statusAvailable  = "available"
	statusInUse      = "in-use"
	statusAssociated = "associated"

	minResults = 5
	maxResults = 1000
)

var interfaceStatuses = []string{statusAvailable, statusAssociated, attachmentAttaching, statusInUse, attachmentDetaching}

// NetworkInterface is an elastic network interface.
type NetworkInterface struct {
	// Region is where the interface is. The server sets it.
	Region             string
	NetworkInterfaceID string
	SubnetID           string
	// VPCID is the subnet's VPC. The server sets it, and the availability
	// zone, when it holds the subnet.
	VPCID            string
	AvailabilityZone string
	Description      string
	// Status is "available", or while the interface is attached "attaching",
	// "in-use" or "detaching". An interface the test sets up may also be
	// "associated", which no call makes one.
	Status           string
	MACAddress       string
	PrivateIPAddress string
	SecurityGroupIDs []string
	Tags             map[string]string
	// AttachmentID and InstanceID are set while the interface is attached.
	AttachmentID string
	InstanceID   string
	// DeleteOnTermination is whether terminating the instance deletes the interface.
	DeleteOnTermination bool
	// InterfaceType is "interface", the default, "efa" or "efa-only". An
	// efa-only interface has no IP address.
	InterfaceType string
	// NetworkCardIndex and DeviceIndex are where the interface is attached
	// to its instance.
	NetworkCardIndex int
	DeviceIndex      int

	wait int
}

func (ni *NetworkInterface) clone() NetworkInterface {
	c := *ni
	c.SecurityGroupIDs = slices.Clone(ni.SecurityGroupIDs)
	c.Tags = maps.Clone(ni.Tags)
	return c
}

func (ni *NetworkInterface) transitional() bool {
	return ni.Status == attachmentAttaching || ni.Status == attachmentDetaching
}

// attachmentStatus is the status of ni's attachment, which follows the
// interface's.
func (ni *NetworkInterface) attachmentStatus() string {
	if ni.transitional() {
		return ni.Status
	}
	return attachmentAttached
}

// attach starts attaching ni to instanceID. It completes at once unless
// WithSettleAfter holds it. The caller holds s.mu.
func (s *Server) attach(ni *NetworkInterface, instanceID string) {
	ni.InstanceID, ni.AttachmentID = instanceID, s.newID("eni-attach")
	s.attaching(ni)
}

// attaching marks the attached ni as attaching while WithSettleAfter holds
// attachments, and in use otherwise. The caller holds s.mu.
func (s *Server) attaching(ni *NetworkInterface) {
	ni.Status, ni.wait = statusInUse, 0
	if s.settleAfter != 0 {
		ni.Status, ni.wait = attachmentAttaching, max(s.settleAfter, 0)
	}
}

func (ni *NetworkInterface) release() {
	ni.Status, ni.InstanceID, ni.AttachmentID, ni.DeleteOnTermination, ni.wait = statusAvailable, "", "", false, 0
}

// settle completes ni's attachment or detachment.
func (ni *NetworkInterface) settle() {
	switch ni.Status {
	case attachmentAttaching:
		ni.Status = statusInUse
	case attachmentDetaching:
		ni.release()
	}
	ni.wait = 0
}

// advanceInterface counts a describe of ni, settling it once enough have
// seen it attaching or detaching. The caller holds s.mu.
func (s *Server) advanceInterface(ni *NetworkInterface) {
	if !ni.transitional() || s.settleAfter < 0 {
		return
	}
	if ni.wait > 0 {
		ni.wait--
		return
	}
	ni.settle()
}

type interfaceXML struct {
	NetworkInterfaceID string          `xml:"networkInterfaceId"`
	SubnetID           string          `xml:"subnetId"`
	VPCID              string          `xml:"vpcId,omitempty"`
	AvailabilityZone   string          `xml:"availabilityZone"`
	Description        string          `xml:"description"`
	RequesterManaged   bool            `xml:"requesterManaged"`
	Status             string          `xml:"status"`
	MACAddress         string          `xml:"macAddress"`
	PrivateIPAddress   string          `xml:"privateIpAddress,omitempty"`
	SourceDestCheck    bool            `xml:"sourceDestCheck"`
	Groups             []groupXML      `xml:"groupSet>item,omitempty"`
	Attachment         *attachmentXML  `xml:"attachment,omitempty"`
	Association        *associationXML `xml:"association,omitempty"`
	Tags               []tagXML        `xml:"tagSet>item,omitempty"`
	PrivateIPAddresses []privateIPXML  `xml:"privateIpAddressesSet>item"`
	InterfaceType      string          `xml:"interfaceType"`
}

type groupXML struct {
	GroupID string `xml:"groupId"`
}

type attachmentXML struct {
	AttachmentID        string `xml:"attachmentId"`
	InstanceID          string `xml:"instanceId,omitempty"`
	DeviceIndex         int    `xml:"deviceIndex"`
	NetworkCardIndex    int    `xml:"networkCardIndex"`
	Status              string `xml:"status"`
	DeleteOnTermination bool   `xml:"deleteOnTermination"`
}

type associationXML struct {
	PublicIP      string `xml:"publicIp"`
	IPOwnerID     string `xml:"ipOwnerId,omitempty"`
	AllocationID  string `xml:"allocationId,omitempty"`
	AssociationID string `xml:"associationId,omitempty"`
}

type privateIPXML struct {
	PrivateIPAddress string          `xml:"privateIpAddress"`
	Primary          bool            `xml:"primary"`
	Association      *associationXML `xml:"association,omitempty"`
}

// xml renders ni with the address a associated with it, if any.
func (ni *NetworkInterface) xml(a *Address) interfaceXML {
	out := interfaceXML{
		NetworkInterfaceID: ni.NetworkInterfaceID,
		SubnetID:           ni.SubnetID,
		VPCID:              ni.VPCID,
		AvailabilityZone:   ni.AvailabilityZone,
		Description:        ni.Description,
		Status:             ni.Status,
		MACAddress:         ni.MACAddress,
		PrivateIPAddress:   ni.PrivateIPAddress,
		SourceDestCheck:    true,
		Tags:               tagSet(ni.Tags),
		InterfaceType:      cmp.Or(ni.InterfaceType, interfaceTypeDefault),
		RequesterManaged:   ni.InterfaceType == interfaceTypeNAT,
	}
	for _, g := range ni.SecurityGroupIDs {
		out.Groups = append(out.Groups, groupXML{g})
	}
	if ni.InstanceID != "" {
		out.Attachment = &attachmentXML{
			AttachmentID: ni.AttachmentID, InstanceID: ni.InstanceID, DeviceIndex: ni.DeviceIndex, NetworkCardIndex: ni.NetworkCardIndex,
			Status: ni.attachmentStatus(), DeleteOnTermination: ni.DeleteOnTermination,
		}
	}
	out.Association = a.association()

	if ni.PrivateIPAddress != "" {
		out.PrivateIPAddresses = []privateIPXML{{PrivateIPAddress: ni.PrivateIPAddress, Primary: true, Association: out.Association}}
	}
	return out
}

// interfaceFields returns the values of ni's DescribeNetworkInterfaces
// filters, where a is the address associated with it, if any.
func interfaceFields(ni *NetworkInterface, a *Address) func(string) ([]string, bool) {
	var assoc Address
	if a != nil {
		assoc = *a
	}
	return func(name string) ([]string, bool) {
		switch name {
		case "association.allocation-id":
			return one(assoc.AllocationID), true
		case "association.association-id":
			return one(assoc.AssociationID), true
		case "association.public-ip":
			return one(assoc.PublicIP), true
		case "attachment.attachment-id":
			return one(ni.AttachmentID), true
		case "attachment.instance-id":
			return one(ni.InstanceID), true
		case "attachment.status":
			if ni.InstanceID == "" {
				return nil, true
			}
			return []string{ni.attachmentStatus()}, true
		case "availability-zone":
			return one(ni.AvailabilityZone), true
		case "description":
			return one(ni.Description), true
		case "group-id":
			return ni.SecurityGroupIDs, true
		case "mac-address":
			return one(ni.MACAddress), true
		case "network-interface-id":
			return one(ni.NetworkInterfaceID), true
		case "private-ip-address", "addresses.private-ip-address":
			return one(ni.PrivateIPAddress), true
		case "status":
			return one(ni.Status), true
		case "subnet-id":
			return one(ni.SubnetID), true
		case "vpc-id":
			return one(ni.VPCID), true
		}
		return tagFilter(ni.Tags, name)
	}
}

func privateKey(region, subnet, ip string) string { return region + "/" + subnet + "/" + ip }

// storeInterface fills in what ni leaves empty and stores it in region,
// replacing an interface with the same ID. The caller holds s.mu.
func (s *Server) storeInterface(region string, ni NetworkInterface) (*NetworkInterface, *apiError) {
	if ni.SubnetID == "" {
		return nil, missing("SubnetId")
	}
	if err := validateTags(ni.Tags); err != nil {
		return nil, err
	}
	switch ni.Status {
	case "":
		ni.Status = statusAvailable
		if ni.InstanceID != "" {
			ni.Status = statusInUse
		}
	case statusAvailable, statusAssociated:
		if ni.InstanceID != "" {
			return nil, invalidValue("A network interface attached to instance '%s' cannot be %s.", ni.InstanceID, ni.Status)
		}
	case attachmentAttaching, attachmentDetaching:
		if ni.InstanceID == "" {
			return nil, invalidValue("A network interface that is %s needs the instance it is attached to.", ni.Status)
		}
	case statusInUse:
	default:
		return nil, invalidValue("Invalid network interface status '%s'; valid values are %s.", ni.Status, strings.Join(interfaceStatuses, ", "))
	}
	efaOnly := ni.InterfaceType == interfaceTypeEFAOnly
	switch {
	case ni.InterfaceType != "" && !efaOnly && !slices.Contains(interfaceTypes, ni.InterfaceType):
		return nil, invalidValue("Invalid network interface type '%s'.", ni.InterfaceType)
	case efaOnly && ni.PrivateIPAddress != "":
		return nil, invalidValue("An efa-only network interface cannot have a private IP address.")
	}
	if ni.NetworkInterfaceID != "" && !strings.HasPrefix(ni.NetworkInterfaceID, "eni-") {
		return nil, invalidValue("Invalid network interface ID '%s'.", ni.NetworkInterfaceID)
	}
	rs := s.region(region)
	if ni.NetworkInterfaceID == "" {
		ni.NetworkInterfaceID = unusedID(s, "eni", rs.interfaces)
	}
	sub := rs.subnets[ni.SubnetID]
	if sub != nil {
		ni.VPCID, ni.AvailabilityZone = sub.VPCID, sub.AvailabilityZone
	}
	if ni.PrivateIPAddress != "" {
		ip, err := netip.ParseAddr(ni.PrivateIPAddress)
		if err != nil || !ip.Is4() {
			return nil, invalidValue("Invalid private IP address '%s'.", ni.PrivateIPAddress)
		}
		if sub != nil && !sub.usable(ip) {
			return nil, invalidValue("Address %s does not fall within the subnet's address range", ip)
		}
		ni.PrivateIPAddress = ip.String()
		if holder, taken := s.privateIPs[privateKey(region, ni.SubnetID, ni.PrivateIPAddress)]; taken && holder != ni.NetworkInterfaceID {
			return nil, clientError("InvalidIPAddress.InUse", "The specified address %s is already in use.", ni.PrivateIPAddress)
		}
	}
	if sub != nil && ni.PrivateIPAddress == "" && !efaOnly {
		ip, ok := s.allocateInSubnet(sub)
		if !ok {
			return nil, insufficientAddresses(sub.SubnetID)
		}
		ni.PrivateIPAddress = ip
	}
	if old, ok := rs.interfaces[ni.NetworkInterfaceID]; ok {
		delete(s.privateIPs, privateKey(region, old.SubnetID, old.PrivateIPAddress))
	}
	if ni.PrivateIPAddress == "" && !efaOnly {
		ni.PrivateIPAddress = s.allocatePrivate(region, ni.SubnetID)
	}
	if !efaOnly {
		s.privateIPs[privateKey(region, ni.SubnetID, ni.PrivateIPAddress)] = ni.NetworkInterfaceID
	}
	ni.Region = region
	if ni.AvailabilityZone == "" {
		ni.AvailabilityZone = region + "a"
	}
	if ni.MACAddress == "" {
		ni.MACAddress = s.newMAC()
	}
	if ni.InstanceID != "" && ni.AttachmentID == "" {
		ni.AttachmentID = s.newID("eni-attach")
	}
	if ni.InstanceID == "" {
		ni.AttachmentID, ni.DeleteOnTermination = "", false
	}
	ni.wait = 0
	if ni.transitional() {
		ni.wait = max(s.settleAfter, 0)
	}
	stored := ni.clone()
	rs.interfaces[ni.NetworkInterfaceID] = &stored
	if a := rs.addressOn(ni.NetworkInterfaceID); a != nil {
		a.PrivateIPAddress = ni.PrivateIPAddress
	}
	return &stored, nil
}

// allocatePrivate returns the next private IP address free in subnet. The caller holds s.mu.
func (s *Server) allocatePrivate(region, subnet string) string {
	ip := s.nextLocal
	for s.privateIPs[privateKey(region, subnet, ip.String())] != "" {
		ip = ip.Next()
	}
	s.nextLocal = ip.Next()
	return ip.String()
}

// allocateInSubnet returns the lowest address of sub that EC2 does not keep
// and no interface holds. The caller holds s.mu.
func (s *Server) allocateInSubnet(sub *Subnet) (string, bool) {
	p := sub.prefix()
	for ip := p.Addr(); p.Contains(ip); ip = ip.Next() {
		if sub.usable(ip) && s.privateIPs[privateKey(sub.Region, sub.SubnetID, ip.String())] == "" {
			return ip.String(), true
		}
	}
	return "", false
}

func insufficientAddresses(subnetID string) *apiError {
	return clientError("InsufficientFreeAddressesInSubnet",
		"There are not enough free addresses in subnet '%s' to satisfy the requested number of instances.", subnetID)
}

// newMAC returns a fresh, locally administered MAC address. The caller holds s.mu.
func (s *Server) newMAC() string {
	s.nextID++
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], s.nextID)
	return fmt.Sprintf("02:%02x:%02x:%02x:%02x:%02x", b[3], b[4], b[5], b[6], b[7])
}

type createNetworkInterfaceResponse struct {
	meta
	NetworkInterface interfaceXML `xml:"networkInterface"`
	ClientToken      string       `xml:"clientToken,omitempty"`
}

func (s *Server) createInterfaceTarget(c *call) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.tokenTarget(c, "interfaces"); ok {
		return c.region + "/" + id
	}
	c.id = unusedID(s, "eni", s.lookupRegion(c.region).interfaces)
	return c.region + "/" + c.id
}

func (s *Server) createNetworkInterface(c *call) (response, *apiError) {
	subnet, err := c.p.required("SubnetId")
	if err != nil {
		return nil, err
	}
	want := NetworkInterface{
		NetworkInterfaceID: c.id,
		SubnetID:           subnet,
		Description:        c.p.get("Description"),
		PrivateIPAddress:   c.p.get("PrivateIpAddress"),
		SecurityGroupIDs:   c.p.list("SecurityGroupId"),
	}
	if want.Tags, err = c.p.tags("network-interface"); err != nil {
		return nil, err
	}
	token := c.p.get("ClientToken")
	if err := c.p.done(); err != nil {
		return nil, err
	}
	fingerprint := c.p.fingerprint()
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.replay(c.region, "interfaces", token, fingerprint)
	if err != nil {
		return nil, err
	}
	if t != nil {
		created := t.created.(NetworkInterface)
		return &createNetworkInterfaceResponse{NetworkInterface: created.xml(nil), ClientToken: token}, nil
	}
	if want.SecurityGroupIDs, err = s.lookupRegion(c.region).groupsFor(subnet, want.SecurityGroupIDs); err != nil {
		return nil, err
	}
	ni, err := s.storeInterface(c.region, want)
	if err != nil {
		return nil, err
	}
	s.remember(c.region, "interfaces", token, fingerprint, ni.NetworkInterfaceID, ni.clone())
	return &createNetworkInterfaceResponse{NetworkInterface: ni.xml(nil), ClientToken: token}, nil
}

type describeNetworkInterfacesResponse struct {
	meta
	NetworkInterfaces []interfaceXML `xml:"networkInterfaceSet>item"`
	NextToken         string         `xml:"nextToken,omitempty"`
}

func (s *Server) describeNetworkInterfaces(c *call) (response, *apiError) {
	ids := c.p.list("NetworkInterfaceId")
	filters, err := c.p.filters(interfaceFields(&NetworkInterface{}, nil))
	if err != nil {
		return nil, err
	}
	limit, after, err := c.p.page("NetworkInterfaceIds", len(ids) > 0, maxResults, "eni")
	if err != nil {
		return nil, err
	}
	if err := c.p.done(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	for _, id := range ids {
		if _, ok := rs.interfaces[id]; !ok {
			return nil, interfaceNotFound(id)
		}
	}
	associated := rs.publicAddresses()
	var matched []*NetworkInterface
	for _, id := range slices.Sorted(maps.Keys(rs.interfaces)) {
		ni := rs.interfaces[id]
		if len(ids) > 0 && !slices.Contains(ids, id) {
			continue
		}
		s.advanceInterface(ni)
		if matchFilters(filters, interfaceFields(ni, associated[id])) {
			matched = append(matched, ni)
		}
	}
	page, next := paginate(matched, func(ni *NetworkInterface) string { return ni.NetworkInterfaceID }, after, limit)
	resp := &describeNetworkInterfacesResponse{NextToken: next}
	for _, ni := range page {
		resp.NetworkInterfaces = append(resp.NetworkInterfaces, ni.xml(associated[ni.NetworkInterfaceID]))
	}
	return resp, nil
}

func (s *Server) deleteNetworkInterface(c *call) (response, *apiError) {
	id, err := c.p.required("NetworkInterfaceId")
	if err != nil {
		return nil, err
	}
	if err := c.p.done(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	ni, ok := rs.interfaces[id]
	if !ok {
		return nil, interfaceNotFound(id)
	}
	if ni.Status != statusAvailable {
		return nil, clientError("InvalidNetworkInterface.InUse", "The network interface '%s' is currently in use.", id)
	}
	s.removeInterface(rs, ni)
	return &returnResponse{Return: true}, nil
}

// removeInterface deletes ni, disassociating its address. The caller holds s.mu.
func (s *Server) removeInterface(rs *regionState, ni *NetworkInterface) {
	if a := rs.addressOn(ni.NetworkInterfaceID); a != nil {
		a.disassociate()
	}
	delete(rs.interfaces, ni.NetworkInterfaceID)
	delete(s.privateIPs, privateKey(ni.Region, ni.SubnetID, ni.PrivateIPAddress))
}

// NetworkInterfaces returns every network interface the server holds,
// ordered by region and ID.
func (s *Server) NetworkInterfaces() []NetworkInterface {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []NetworkInterface
	for _, region := range slices.Sorted(maps.Keys(s.regions)) {
		rs := s.regions[region]
		for _, id := range slices.Sorted(maps.Keys(rs.interfaces)) {
			out = append(out, rs.interfaces[id].clone())
		}
	}
	return out
}

// LookupNetworkInterface returns the network interface with id in region.
func (s *Server) LookupNetworkInterface(region, id string) (NetworkInterface, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ni, ok := s.lookupRegion(region).interfaces[id]
	if !ok {
		return NetworkInterface{}, false
	}
	return ni.clone(), true
}

// PutNetworkInterface stores ni in region as if it had been created,
// replacing an interface with the same ID, and returns it as stored. It
// requires a subnet ID and fills in what ni leaves empty, such as the ID,
// private IP address and MAC address. An interface with an InstanceID is in
// use unless its Status says it is attaching or detaching, which settles as
// an attachment a call made would. An "associated" interface has no
// InstanceID. Use it to set up state, such as an interface another owner
// holds.
func (s *Server) PutNetworkInterface(region string, ni NetworkInterface) (NetworkInterface, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, err := s.storeInterface(region, ni)
	if err != nil {
		return NetworkInterface{}, err
	}
	return stored.clone(), nil
}

// ErrNotFound is returned by the server's methods for a resource it does not hold.
var ErrNotFound = errors.New("ec2: resource not found")

// AttachNetworkInterface attaches the interface with id in region to
// instanceID, as attaching it to an instance would: its status becomes
// "in-use", or "attaching" while [WithSettleAfter] holds the attachment, so
// it cannot be deleted until [Server.DetachNetworkInterface]. An instance the
// server holds lists the interface, and releases it when it terminates.
func (s *Server) AttachNetworkInterface(region, id, instanceID string) error {
	if instanceID == "" {
		return errors.New("ec2: attaching a network interface needs an instance ID")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(region)
	ni, ok := rs.interfaces[id]
	if !ok {
		return fmt.Errorf("network interface %s in %s: %w", id, region, ErrNotFound)
	}
	s.attach(ni, instanceID)
	if inst, ok := rs.instances[instanceID]; ok && !slices.Contains(inst.NetworkInterfaceIDs, id) {
		inst.NetworkInterfaceIDs = append(inst.NetworkInterfaceIDs, id)
	}
	return nil
}

// DetachNetworkInterface detaches the interface with id in region: its
// status becomes "available", or "detaching" while [WithSettleAfter] holds
// the detachment.
func (s *Server) DetachNetworkInterface(region, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ni, ok := s.lookupRegion(region).interfaces[id]
	if !ok {
		return fmt.Errorf("network interface %s in %s: %w", id, region, ErrNotFound)
	}
	if s.settleAfter == 0 || ni.InstanceID == "" {
		ni.release()
		return nil
	}
	ni.Status, ni.wait = attachmentDetaching, max(s.settleAfter, 0)
	return nil
}
