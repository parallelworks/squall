// Package core is a stand-in for the Oracle Cloud Infrastructure Core
// Services API's Compute, Virtual Network and Block Volume services, for
// testing code that launches instances, builds networks and keeps volumes
// through the official OCI Go SDK's ComputeClient, VirtualNetworkClient and
// BlockstorageClient.
//
// [Server] is an [http.Handler] that keeps instances, VCNs, volumes and what
// they hold in memory and answers the REST calls the SDK makes under
// /20160918, the path the clients use at the iaas endpoint. Serve it with
// [net/http/httptest] and point the clients at srv.URL. A [fault.Injector]
// makes chosen calls fail, including after they took effect, so tests can
// check that code which retries converges and cleans up.
//
// It covers:
//
//   - instances: launch, which makes the instance's boot volume, get, list,
//     the START, STOP, SOFTSTOP, RESET and SOFTRESET actions, terminate; and
//     their VNIC attachments: list;
//   - VCNs: create, with a default route table, security list and DHCP
//     options, get, list, delete;
//   - subnets: create, get, list, delete;
//   - internet gateways and NAT gateways: create, get, list, delete;
//   - route tables: create, get, list, delete;
//   - security lists: create, get, list, update, delete;
//   - DHCP options: get, update;
//   - VNICs and private IPs: get; public IPs: get, update;
//   - block volumes, volume backups and boot volume backups: create, get,
//     list, update, delete; boot volumes: get, list, update, delete.
//
// Other methods, such as images, shapes, VCN and subnet updates, network
// security groups, other gateways, CreateBootVolume, volume and boot volume
// attachments, volume groups, backup policies, KMS keys, replicas, backup
// copies and compartment moves, answer 404. Where it differs from OCI:
//
//   - [WithIdentity] makes the server accept only requests signed with an
//     API key an [identity.Server] holds, as OCI does, answer others with
//     401 NotAuthenticated, and refuse a compartment the identity server does
//     not hold with 404 NotAuthorizedOrNotFound. The signed Date header is
//     not checked against the server's clock, where OCI refuses one more
//     than five minutes off. Without it, signatures are not checked and any
//     compartment exists. Availability domains are the identity server's;
//     without one, three in the server's region, named as OCI names them,
//     such as Sqll:US-ASHBURN-AD-1 to -3 in us-ashburn-1.
//   - Shapes are a few common ones, VM.Standard.E4.Flex, VM.Standard.E5.Flex,
//     VM.Standard3.Flex, VM.Standard.A1.Flex, VM.Standard2.1, VM.Standard2.2,
//     VM.Standard2.4 and VM.Standard.E2.1.Micro, and those [WithShape] adds.
//     A flex shape takes a shape config, 1 to 64 OCPUs and 1 to 64 GB of
//     memory per OCPU, and defaults to 1 OCPU; a fixed shape refuses one with
//     400. Images are those [WithImage] adds; a launch from another answers
//     404 NotAuthorizedOrNotFound. Capacity, quotas and service limits are
//     not modeled.
//   - A launch gives the instance a primary VNIC in its subnet, with the
//     lowest private IP that is free, past the two addresses OCI reserves at
//     the start of the subnet, and, unless the subnet prohibits it or the
//     request says otherwise, an ephemeral public IP from 150.136.0.0/16. A
//     hostname label must be unique among the subnet's VNICs, as OCI
//     requires, and a taken one answers 409 Conflict; a launch whose
//     hostnameLabel and createVnicDetails.hostnameLabel differ answers 400. A
//     launch into, or an address taken in, a subnet that is not AVAILABLE
//     answers 409 IncorrectState.
//   - A launch also makes the instance's boot volume, as OCI does, in its
//     compartment and availability domain, named "{instance name} (Boot
//     Volume)" and without the instance's tags. Its size is the launch's
//     bootVolumeSizeInGBs, 50 to 32768 GB, or the image's [Image.SizeInMBs],
//     and its performance the launch's bootVolumeVpusPerGB, 10 to 120 in
//     tens, or 10. A delete of it answers 409 Conflict until its instance is
//     TERMINATED. Terminating the instance deletes it too, TERMINATING
//     while the instance is and then TERMINATED, unless preserveBootVolume
//     is true, when it stays AVAILABLE. OCI does not document a boot
//     volume's states while its instance launches or terminates; these are
//     the stand-in's.
//   - A block volume takes 50 to 32768 GB, as sizeInGBs or the deprecated
//     sizeInMBs, 1024 by default, as OCI documents, and 0 to 120 VPUs per GB
//     in tens, 10 by default. A backup goes in the compartment of the volume
//     it backs up, which must be AVAILABLE, or the create answers 409
//     IncorrectState, and outlives it. It is MANUAL and of the type asked
//     for, INCREMENTAL by default, and its size is the volume's. OCI
//     documents a backup REQUEST_RECEIVED when asked for, CREATING while its
//     data is imaged and uploaded and AVAILABLE after: here its create
//     answers REQUEST_RECEIVED and the reads [WithSettleAfter] holds see it
//     CREATING. Updates take displayName, freeformTags and definedTags. An
//     update of a TERMINATING volume, boot volume or backup answers 409
//     IncorrectState, and of a TERMINATED one 404, as a delete does. Not
//     modeled, and refused with 400: resizes and performance changes, clones
//     and restores (sourceDetails, volumeBackupId), customer-managed keys,
//     backup policies, volume groups, replicas, autotuning, cluster placement
//     groups, SCSI reservations, backup retention and locks, and listing
//     backups by the backup they were copied from.
//   - [WithSettleAfter] sets how many reads see a change in progress: a
//     launched instance PROVISIONING with its VNIC attachment ATTACHING and
//     no vnicId yet, an instance STOPPING, STARTING or TERMINATING, a
//     network resource PROVISIONING or TERMINATING, a volume or boot volume
//     PROVISIONING, a backup CREATING, and a volume, boot volume or backup
//     TERMINATING. Every get of the resource and every list that would show
//     it is a read; a list of VNIC attachments or a get of a VNIC reads its
//     instance, and a get or list of a boot volume reads the instance it
//     boots too. The default, 0, finishes each change before the next read,
//     though the call that makes it answers with the state in progress, as
//     OCI does. [Server.Settle] finishes every change in progress.
//   - A terminated instance, volume, boot volume or backup stays listed,
//     TERMINATED, for an hour of the server's clock, as OCI keeps a
//     terminated instance a while, and is gone after. A deleted
//     network resource is gone once its delete finishes, and a get answers
//     404. OCI shows a deleted VCN or subnet TERMINATED for a while first
//     but does not say how long; [WithTerminatedNetworksVisible] keeps one
//     TERMINATED to gets and lists, the lifecycleState filter included, for
//     a number of reads or until [Server.Settle]. Such a subnet holds no
//     CIDR block, DNS label, route table or security list and keeps nothing
//     from being deleted, and such a VCN's default route table, security
//     list and DHCP options are gone, as once they are removed. OCI
//     documents none of this, nor calls on a TERMINATED VCN or subnet: here
//     a delete answers 404, as for a TERMINATED instance, and a create in
//     the VCN or a launch into the subnet answers 409 IncorrectState, as
//     while it is TERMINATING.
//     Terminating a TERMINATING instance, or deleting a TERMINATING network
//     resource, is accepted again; terminating a TERMINATED instance answers
//     404. An action an instance's state does not allow answers 409
//     IncorrectState; one that would not change it, such as STOP on a
//     STOPPED or stopping instance, is accepted, but a STOP or RESET of an
//     instance that is resetting answers 409.
//   - Deletes are refused with 409 Conflict while something depends on the
//     resource, as OCI refuses them: a VCN with subnets, gateways, or route
//     tables or security lists other than its defaults; a subnet with VNICs
//     or private IPs, such as a mount target's; a gateway a route rule
//     targets; a route table or security list a subnet uses. A VCN's default
//     route table and security list cannot be deleted. Only one internet
//     gateway and one NAT gateway may be made in a VCN.
//   - VCNs and subnets are IPv4 only, /16 to /30. A subnet's CIDR must lie in
//     its VCN's CIDR blocks and not overlap another of its subnets, and its
//     DNS label needs a VCN with one, as OCI requires. Security rules take
//     protocol all or a number, CIDR sources and destinations, and TCP, UDP
//     and ICMP options; route rules take CIDR destinations with an internet
//     or NAT gateway of the VCN as target.
//   - Lists take compartmentId, which they require, and the filters the SDK
//     sends for each, sorted by TIMECREATED, newest first, or DISPLAYNAME,
//     and paged with limit, at most 1000, and page; opc-next-page is set
//     while more remain. Another parameter answers 400 InvalidParameter.
//     OCI lists volumes and boot volumes by volumeGroupId as well as by
//     compartmentId; volume groups not being modeled, these lists require
//     compartmentId too.
//   - Creates and instance actions honor opc-retry-token: a retry with the
//     same token and request answers as the first call did without acting
//     again, and one with another request answers 409. Updates and deletes
//     honor If-Match, answering 412 NoEtagMatch, "The ETag specified in the
//     request does not match the ETag for the resource.", as OCI's API
//     reference words it, when it is not the resource's etag.
//   - Freeform tags are limited to 10 and defined tags to 64. With
//     [WithIdentity], a defined tag whose namespace or key does not exist,
//     or one the policy does not grant TAG_NAMESPACE_USE for, answers 400
//     RelatedResourceNotAuthorizedOrNotFound, as OCI answers.
//   - Request fields OCI does not know, and those the stand-in does not
//     model, answer 400 InvalidParameter. Error codes are OCI's; messages are
//     OCI's where quoted here and the stand-in's own otherwise.
//
// Fault method names are "core.{resource}.{action}", where resource is the
// path segment of the API, such as instances, vnicAttachments, vcns,
// subnets, internetGateways, natGateways, routeTables, securityLists,
// dhcps, vnics, privateIps, publicIps, volumes, bootVolumes, volumeBackups
// or bootVolumeBackups, and action is create (launch for instances), get,
// list, update, delete (terminate for instances) or action for instance
// actions. A call's resource is its path below /20160918/, such as
// "instances" or "vcns/{id}". [fault.FailOperation] accepts a launch,
// create or delete and lets the change fail once it settles: a launched
// instance ends TERMINATED, with its boot volume, a network resource is
// gone, a VCN with what was made in it while it provisioned, a volume or
// backup ends FAULTY, and a deleted one returns to the state it was in; it
// accepts an instance action that then leaves the instance as it was. It
// rejects other calls.
//
// [WithPolicy] grants the caller a set of OCI permissions and refuses a call
// that needs one it lacks with 404 NotAuthorizedOrNotFound, as OCI does. The
// permissions are those OCI documents for each API operation, such as
// INSTANCE_CREATE, IMAGE_READ, VNIC_CREATE, VNIC_ATTACH and SUBNET_ATTACH to
// launch an instance or VCN_CREATE to create a VCN; a route table that
// targets a gateway also needs INTERNET_GATEWAY_ATTACH or
// NAT_GATEWAY_ATTACH. OCI documents boot volumes' gets, lists, updates and
// deletes under the volume permissions, such as VOLUME_INSPECT and
// VOLUME_UPDATE, and a backup's create as needing VOLUME_WRITE as well as
// VOLUME_BACKUP_CREATE or BOOT_VOLUME_BACKUP_CREATE.
//
// A lost response breaks the connection before the response header is
// complete, whatever the method, so the client gets an error rather than an
// answer even if it ignores the body. Over HTTP/2 it resets the stream.
// Middleware that wraps the ResponseWriter must let [http.ResponseController]
// reach the connection with an Unwrap method; otherwise the connection closes
// with nothing written, and the client may silently retry an idempotent call
// on a reused connection, applying it twice. Given a ResponseWriter with no
// connection to break, such as the [net/http/httptest.ResponseRecorder] an
// in-process transport uses, ServeHTTP panics with [http.ErrAbortHandler]
// after the call took effect; the transport should recover it and return a
// transport error.
package core

import (
	"encoding/binary"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/oci"
	"github.com/parallelworks/squall/oci/identity"
)

const service = 2

// Server is a stand-in for OCI Compute, Virtual Network and Block Volume,
// safe for concurrent use. Create one with [New].
type Server struct {
	svc         *oci.Service
	faults      *fault.Injector
	policy      *access.Policy
	identity    *identity.Server
	now         func() time.Time
	region      string
	settleAfter int
	// terminatedReads is how many reads see a VCN or subnet TERMINATED; see
	// WithTerminatedNetworksVisible.
	terminatedReads int
	shapes          map[string]Shape
	images          map[string]Image

	mu                sync.Mutex
	nextID            uint64
	etags             uint64
	macs              uint32
	publicAddrs       uint32
	instances         map[string]*entry[Instance]
	attachments       map[string]*entry[VnicAttachment]
	vnics             map[string]*entry[Vnic]
	privateIPs        map[string]*entry[PrivateIP]
	publicIPs         map[string]*entry[PublicIP]
	vcns              map[string]*entry[Vcn]
	subnets           map[string]*entry[Subnet]
	internetGateways  map[string]*entry[InternetGateway]
	natGateways       map[string]*entry[NatGateway]
	routeTables       map[string]*entry[RouteTable]
	securityLists     map[string]*entry[SecurityList]
	dhcpOptions       map[string]*entry[DhcpOptions]
	volumes           map[string]*entry[Volume]
	bootVolumes       map[string]*entry[BootVolume]
	volumeBackups     map[string]*entry[VolumeBackup]
	bootVolumeBackups map[string]*entry[BootVolumeBackup]
	// used holds each subnet's allocated private addresses.
	used map[string]map[netip.Addr]bool
}

// Option configures a [Server].
type Option func(*Server)

// WithFaults makes the server ask in which calls to fail.
func WithFaults(in *fault.Injector) Option {
	return func(s *Server) { s.faults = in }
}

// WithPolicy makes the server refuse calls that need a permission p lacks,
// and records what each call needed. Without it every call is allowed.
func WithPolicy(p *access.Policy) Option {
	return func(s *Server) { s.policy = p }
}

// WithIdentity makes the server accept only requests signed with an API key
// id holds, and check compartments, availability domains and defined tags
// against it.
func WithIdentity(id *identity.Server) Option {
	return func(s *Server) { s.identity = id }
}

// WithRegion sets the region the server answers for, which instances show
// and OCIDs carry. The default is the identity server's, or us-ashburn-1.
func WithRegion(name string) Option {
	return func(s *Server) { s.region = name }
}

// WithClock sets the clock for creation times. The default is time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *Server) { s.now = now }
}

// WithSettleAfter sets how many reads see a change in progress before it
// finishes. The default, 0, finishes every change before the next read. A
// negative n finishes changes only on [Server.Settle].
func WithSettleAfter(n int) Option {
	return func(s *Server) { s.settleAfter = n }
}

// WithTerminatedNetworksVisible keeps a VCN or subnet visible once its delete
// finishes, TERMINATED, to n more reads, gets of it and lists that would show
// it, or with a negative n until [Server.Settle]. Then it is gone. The
// default, 0, removes it as its delete finishes, so a get answers 404. OCI
// keeps a deleted VCN or subnet TERMINATED for a while but does not document
// how long.
func WithTerminatedNetworksVisible(n int) Option {
	return func(s *Server) { s.terminatedReads = n }
}

// WithShape adds sh, or replaces the shape with its name.
func WithShape(sh Shape) Option {
	return func(s *Server) { s.shapes[sh.Name] = sh }
}

// WithImage adds im.
func WithImage(im Image) Option {
	return func(s *Server) { s.images[im.ID] = im }
}

// New returns a server with the default shapes and no images or resources.
func New(opts ...Option) *Server {
	s := &Server{
		now:               time.Now,
		shapes:            map[string]Shape{},
		images:            map[string]Image{},
		instances:         map[string]*entry[Instance]{},
		attachments:       map[string]*entry[VnicAttachment]{},
		vnics:             map[string]*entry[Vnic]{},
		privateIPs:        map[string]*entry[PrivateIP]{},
		publicIPs:         map[string]*entry[PublicIP]{},
		vcns:              map[string]*entry[Vcn]{},
		subnets:           map[string]*entry[Subnet]{},
		internetGateways:  map[string]*entry[InternetGateway]{},
		natGateways:       map[string]*entry[NatGateway]{},
		routeTables:       map[string]*entry[RouteTable]{},
		securityLists:     map[string]*entry[SecurityList]{},
		dhcpOptions:       map[string]*entry[DhcpOptions]{},
		volumes:           map[string]*entry[Volume]{},
		bootVolumes:       map[string]*entry[BootVolume]{},
		volumeBackups:     map[string]*entry[VolumeBackup]{},
		bootVolumeBackups: map[string]*entry[BootVolumeBackup]{},
		used:              map[string]map[netip.Addr]bool{},
	}
	for _, sh := range defaultShapes {
		s.shapes[sh.Name] = sh
	}
	for _, opt := range opts {
		opt(s)
	}
	if s.region == "" {
		s.region = oci.DefaultRegion
		if s.identity != nil {
			s.region = s.identity.Region()
		}
	}
	var keys oci.Keys
	if s.identity != nil {
		keys = s.identity
	}
	s.svc = oci.NewService("/20160918/", s.faults, keys, s.now)
	s.registerRoutes()
	return s
}

// ServeHTTP answers a Compute, Virtual Network or Block Volume REST call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.sweep()
	s.svc.ServeHTTP(w, r)
}

// sweep drops the instances, volumes, boot volumes and backups that have
// been TERMINATED longer than OCI lists them, and the instances' VNIC
// attachments.
func (s *Server) sweep() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
}

// expire drops what sweep drops. The caller holds s.mu.
func (s *Server) expire() {
	now := s.now()
	for id, e := range s.instances {
		if oci.Expired(e.gone, now) {
			delete(s.instances, id)
			maps.DeleteFunc(s.attachments, func(_ string, a *entry[VnicAttachment]) bool { return a.val.InstanceID == id })
		}
	}
	expireAll(s.volumes, now)
	expireAll(s.bootVolumes, now)
	expireAll(s.volumeBackups, now)
	expireAll(s.bootVolumeBackups, now)
}

func expireAll[T any](m map[string]*entry[T], now time.Time) {
	maps.DeleteFunc(m, func(_ string, e *entry[T]) bool { return oci.Expired(e.gone, now) })
}

// Region returns the region the server answers for.
func (s *Server) Region() string { return s.region }

// Host is the hostname the SDK's ComputeClient, VirtualNetworkClient and
// BlockstorageClient call in the server's region after SetRegion, such as
// iaas.us-ashburn-1.oraclecloud.com, for a test that routes OCI hostnames to
// the stand-ins.
func (s *Server) Host() string { return "iaas." + s.region + ".oraclecloud.com" }

func (s *Server) registerRoutes() {
	const v = "/20160918/"
	routes := []oci.Route{
		{Pattern: "POST " + v + "instances", Method: "core.instances.launch", Handle: s.launchInstance, Retry: true, Async: true},
		{Pattern: "GET " + v + "instances", Method: "core.instances.list", Handle: s.listInstances},
		{Pattern: "GET " + v + "instances/{id}", Method: "core.instances.get", Handle: s.getInstance},
		{Pattern: "POST " + v + "instances/{id}", Method: "core.instances.action", Handle: s.instanceAction, Retry: true, Async: true},
		{Pattern: "DELETE " + v + "instances/{id}", Method: "core.instances.terminate", Handle: s.terminateInstance, Async: true},
		{Pattern: "GET " + v + "vnicAttachments", Method: "core.vnicAttachments.list", Handle: s.listVnicAttachments},
		{Pattern: "GET " + v + "vnics/{id}", Method: "core.vnics.get", Handle: s.getVnic},
		{Pattern: "GET " + v + "privateIps/{id}", Method: "core.privateIps.get", Handle: s.getPrivateIP},
		{Pattern: "GET " + v + "publicIps/{id}", Method: "core.publicIps.get", Handle: s.getPublicIP},
		{Pattern: "PUT " + v + "publicIps/{id}", Method: "core.publicIps.update", Handle: s.updatePublicIP},
		{Pattern: "GET " + v + "dhcps/{id}", Method: "core.dhcps.get", Handle: s.getDhcpOptions},
		{Pattern: "PUT " + v + "dhcps/{id}", Method: "core.dhcps.update", Handle: s.updateDhcpOptions},
		{Pattern: "PUT " + v + "securityLists/{id}", Method: "core.securityLists.update", Handle: s.updateSecurityList},
	}
	for _, res := range []struct {
		name                      string
		create, get, list, delete func(*oci.Call) (oci.Reply, *oci.Error)
	}{
		{"vcns", s.createVcn, s.getVcn, s.listVcns, s.deleteVcn},
		{"subnets", s.createSubnet, s.getSubnet, s.listSubnets, s.deleteSubnet},
		{"internetGateways", s.createInternetGateway, s.getInternetGateway, s.listInternetGateways, s.deleteInternetGateway},
		{"natGateways", s.createNatGateway, s.getNatGateway, s.listNatGateways, s.deleteNatGateway},
		{"routeTables", s.createRouteTable, s.getRouteTable, s.listRouteTables, s.deleteRouteTable},
		{"securityLists", s.createSecurityList, s.getSecurityList, s.listSecurityLists, s.deleteSecurityList},
	} {
		base := v + res.name
		method := "core." + res.name + "."
		routes = append(routes,
			oci.Route{Pattern: "POST " + base, Method: method + "create", Handle: res.create, Retry: true, Async: true},
			oci.Route{Pattern: "GET " + base, Method: method + "list", Handle: res.list},
			oci.Route{Pattern: "GET " + base + "/{id}", Method: method + "get", Handle: res.get},
			oci.Route{Pattern: "DELETE " + base + "/{id}", Method: method + "delete", Handle: res.delete, Async: true},
		)
	}
	for _, res := range []struct {
		name                              string
		create, get, list, update, delete func(*oci.Call) (oci.Reply, *oci.Error)
	}{
		{"volumes", s.createVolume, s.getVolume, s.listVolumes, s.updateVolume, s.deleteVolume},
		{"bootVolumes", nil, s.getBootVolume, s.listBootVolumes, s.updateBootVolume, s.deleteBootVolume},
		{"volumeBackups", s.createVolumeBackup, s.getVolumeBackup, s.listVolumeBackups, s.updateVolumeBackup, s.deleteVolumeBackup},
		{"bootVolumeBackups", s.createBootVolumeBackup, s.getBootVolumeBackup, s.listBootVolumeBackups, s.updateBootVolumeBackup, s.deleteBootVolumeBackup},
	} {
		base := v + res.name
		method := "core." + res.name + "."
		if res.create != nil {
			routes = append(routes, oci.Route{Pattern: "POST " + base, Method: method + "create", Handle: res.create, Retry: true, Async: true})
		}
		routes = append(routes,
			oci.Route{Pattern: "GET " + base, Method: method + "list", Handle: res.list},
			oci.Route{Pattern: "GET " + base + "/{id}", Method: method + "get", Handle: res.get},
			oci.Route{Pattern: "PUT " + base + "/{id}", Method: method + "update", Handle: res.update},
			oci.Route{Pattern: "DELETE " + base + "/{id}", Method: method + "delete", Handle: res.delete, Async: true},
		)
	}
	s.svc.Handle(routes...)
}

// Settle finishes every change in progress and removes the VCNs and subnets
// [WithTerminatedNetworksVisible] keeps TERMINATED. One whose delete it
// finishes is then TERMINATED like any other, for the reads that option
// allows or until the next Settle.
func (s *Server) Settle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	settle(s.instances)
	settle(s.vcns)
	settle(s.subnets)
	settle(s.internetGateways)
	settle(s.natGateways)
	settle(s.routeTables)
	settle(s.securityLists)
	settle(s.volumes)
	settle(s.bootVolumes)
	settle(s.volumeBackups)
	settle(s.bootVolumeBackups)
}

func settle[T any](m map[string]*entry[T]) {
	for _, id := range slices.Sorted(maps.Keys(m)) {
		if e, ok := m[id]; ok {
			e.pending.Finish()
		}
	}
}

// newID returns a fresh OCID of kind in the server's region. The caller
// holds s.mu.
func (s *Server) newID(kind string) string {
	s.nextID++
	return oci.ID(kind, service, oci.RegionKey(s.region), s.nextID)
}

// etag returns a fresh etag. The caller holds s.mu.
func (s *Server) etag() string {
	s.etags++
	return fmt.Sprintf("%032x", s.etags)
}

// stamp is the server's time as OCI shows it. The caller holds s.mu.
func (s *Server) stamp() time.Time { return oci.Stamp(s.now()) }

// mac returns a fresh MAC address. The caller holds s.mu.
func (s *Server) mac() string {
	s.macs++
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], s.macs)
	return fmt.Sprintf("02:00:17:%02X:%02X:%02X", b[1], b[2], b[3])
}

// publicAddr returns a fresh public IPv4 address. The caller holds s.mu.
func (s *Server) publicAddr() netip.Addr {
	s.publicAddrs++
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], s.publicAddrs+9)
	return netip.AddrFrom4([4]byte{150, 136, b[2], b[3]})
}

// checkCompartment refuses a compartment the identity server does not hold.
func (s *Server) checkCompartment(id string) *oci.Error {
	if s.identity != nil && !s.identity.CompartmentExists(id) {
		return oci.NotFound()
	}
	return nil
}

// availabilityDomain returns the canonical name of the availability domain
// name, matched without regard to case.
func (s *Server) availabilityDomain(name string) (string, bool) {
	ads := oci.DefaultADs(s.region)
	if s.identity != nil {
		ads = s.identity.AvailabilityDomains()
	}
	for _, ad := range ads {
		if equalFold(ad, name) {
			return ad, true
		}
	}
	return "", false
}

// checkTags checks a request's tags, and that the caller may use its defined
// tags.
func (s *Server) checkTags(c *oci.Call, resource string, freeform map[string]string, defined oci.DefinedTags) *oci.Error {
	var ns oci.TagNamespaces
	if s.identity != nil {
		ns = s.identity
	}
	return oci.CheckTags(freeform, defined, ns, s.policy, c.Method, resource)
}
