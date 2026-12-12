// Package compute is a stand-in for the Compute Engine API, for testing code
// that calls it through the official client libraries.
//
// [Server] is an [http.Handler] that keeps Compute Engine resources in memory
// and answers the REST calls the Go client library makes. Serve it with
// [net/http/httptest] and point a client at it with option.WithEndpoint and
// option.WithoutAuthentication. A [fault.Injector] makes chosen calls fail,
// including after they took effect, so tests can check that code which
// retries converges.
//
// It covers:
//
//   - regional addresses: get, list, insert, delete, setLabels;
//   - zones: list, get;
//   - accelerator types: aggregatedList, list, get;
//   - instances: bulkInsert, insert, get, list, aggregatedList, delete, stop,
//     start, suspend, resume, setLabels, setMachineType, addAccessConfig,
//     attachDisk, detachDisk;
//   - region instances: bulkInsert;
//   - disks: get, list, aggregatedList, insert, delete;
//   - snapshots: insert, get, list, delete;
//   - resource policies, on the beta API: list, get, insert, delete;
//   - instance templates: list, get, insert, delete;
//   - zonal instance group managers: list, aggregatedList, get, insert,
//     delete, createInstances, deleteInstances, listManagedInstances,
//     setInstanceTemplate;
//   - instance group manager resize requests: list, get, insert, cancel,
//     delete;
//   - routes: list, get, insert, delete;
//   - networks: list, get, insert, delete;
//   - subnetworks: list, aggregatedList, get, insert, delete;
//   - routers, with their Cloud NAT gateways: list, aggregatedList, get,
//     insert, patch, delete;
//   - firewalls: list, get, insert, delete;
//   - global addresses: list, get, insert, delete, setLabels;
//   - zone, region and global operations: get and wait.
//
// Other methods answer 404. Where it differs from Compute Engine:
//
//   - Changes to instances, disks, snapshots and addresses finish before the
//     call that makes them returns, so the SDK's Operation.Wait returns at
//     once. [WithSettleAfter] holds them in progress, with their operation
//     RUNNING, for more reads or until [Server.Settle]: a new instance is
//     PROVISIONING and then STAGING, a stopping or deleted one STOPPING,
//     after PENDING_STOP if it shuts down gracefully, a starting or resuming
//     one STAGING, a suspending one SUSPENDING, a new snapshot CREATING and a
//     deleted one DELETING, and a new address, regional or global, RESERVING
//     with no address field until it is RESERVED with its IP. Addresses have
//     no state for deletion, so a deleted address keeps its status until its
//     delete finishes. The IP a RESERVING address will hold is taken already:
//     no other address or instance can have it. [Server.PutAddress] sets up
//     an address another caller is reserving, RESERVING until [Server.Settle]
//     whatever the reads. A change to an instance or address that has
//     another in progress finishes that one first. Every other change
//     finishes before its call returns.
//   - An instance whose scheduling.gracefulShutdown is enabled shuts down
//     gracefully when a stop or delete finds it RUNNING, unless the call sets
//     noGracefulShutdown: it is PENDING_STOP and then STOPPING, with
//     resourceStatus.shutdownDetails giving the stopState, the targetState,
//     STOPPED or DELETED, and while PENDING_STOP the maxDuration, 10 minutes
//     unless set. The maxDuration, from 1 second to 6 hours, is not timed:
//     the shutdown lasts as long as [WithSettleAfter] holds the change, and
//     the last read in progress shows STOPPING. While PENDING_STOP, an
//     instance refuses start, suspend and resume, whose operations fail with
//     resourceNotReady, as Compute Engine refuses to restart or suspend it; a
//     stop or delete, with noGracefulShutdown or without, finishes the change
//     in progress first, as it does for a STOPPING instance. Instances a
//     group deletes do not shut down gracefully.
//   - [Server.PutInstance] sets up an instance RUNNING, or as another
//     caller's change left it, until [Server.Settle] or a change to the
//     instance finishes that change: PENDING_STOP, ending TERMINATED or
//     deleted, or DEPROVISIONING, ending TERMINATED. Compute Engine reports
//     DEPROVISIONING for an instance halted while its network, quota, IP and
//     disks are torn down, but documents no transition through it, so no
//     call leads to it.
//   - A call that repeats an earlier call's requestId in the same project, for
//     the same method, gets that call's operation back without taking effect
//     again. The server keeps the last 10,000 operations.
//   - Images must be registered with [Server.PutImage], and snapshots taken
//     with snapshots.insert or registered with [Server.PutSnapshot]; a disk
//     or instance made from any other fails as the API fails one made from an
//     image that does not exist, and one made from a snapshot that is not
//     READY fails with resourceNotReady. A snapshot records its source disk's
//     size, not its data, and is stored in the multi-region its disk's zone
//     is in, such as "us", unless storageLocations says otherwise. It is
//     taken only of a READY disk, and the disk can be deleted while snapshots
//     of it remain. Snapshot fields other than name, description,
//     sourceDisk, storageLocations and labels are rejected. Machine and
//     disk types are any well-formed name, in the zone of the call; nothing
//     checks that they exist or fit together.
//   - A disk is CREATING, READY or DELETING. One that is FAILED, as Compute
//     Engine leaves a disk whose creation failed, is set up with
//     [Server.PutDisk], since a fault that fails an insert's operation
//     creates nothing. A FAILED disk can be read, listed and deleted, but not
//     attached or snapshotted.
//   - Zones come from a fixed set per region, which [WithZones] changes.
//     Regional calls take any region, except a regional bulkInsert, which
//     needs one with zones. Every zone offers the accelerator types
//     nvidia-l4 and nvidia-tesla-t4, unless [WithAcceleratorTypes] says
//     otherwise; a type the server has no description for is described by
//     its name and takes up to 8 cards.
//   - Networks are custom mode only: an insert must set autoCreateSubnetworks
//     to false, and legacy and auto mode networks are rejected with 400. Each
//     network gets the default route to 0.0.0.0/0 the API creates with it,
//     which goes when the network does; routes for subnetworks are not
//     listed. A network's get and delete also take its ID. A subnetwork, router, firewall or global
//     address must name a network that exists, or its insert fails with 404.
//     Deleting a network that a subnetwork, router, firewall, static route,
//     global address, instance or peering still uses fails with 400
//     resourceInUseByAnotherResource, naming the first such user, as does
//     deleting a subnetwork an instance or address uses. A peering is added
//     by another stand-in, such as a private services access connection, or
//     with [Server.AddPeering].
//   - A subnetwork's primary and secondary ranges are IPv4 CIDR ranges from
//     /8 to /29 with no host bits set, which must not overlap each other, any
//     other subnetwork's in the network in any region, or a range allocated
//     on the network for private services access. Its gateway is the range's
//     first address. Only PRIVATE, IPV4_ONLY subnetworks are supported.
//   - A router patch is a JSON merge patch: the nats it sends replace the
//     router's. A NAT must say which subnetwork ranges it serves and how its
//     IPs are allocated; MANUAL_ONLY takes regional addresses that exist and
//     AUTO_ONLY none. Only PUBLIC NATs are supported. BGP settings, peers and
//     interfaces keep the JSON the caller sent.
//   - Global addresses are external, from the same pool as regional ones, or
//     internal with purpose VPC_PEERING, a range for private services access
//     with a network and a prefixLength from 8 to 29. Without an address, such
//     a range is the first free one of its size in 10.0.0.0/8 that overlaps
//     no subnetwork or other range on its network.
//   - Instances, routes and regional addresses may name networks and
//     subnetworks the server does not hold, which are not checked. Service
//     accounts, accelerators and other referenced resources are not checked
//     either, and fields the server only
//     records, such as guestAccelerators or reservationAffinity, keep the
//     JSON the caller sent. Fields it does not know are rejected with 400.
//     Deletion protection and resource policies other than group placement
//     are not supported.
//   - A group creates each instance from its template as a bulk insertion
//     would, and adds "created-by" and "instance-template" metadata naming
//     the group and template by project ID. A createInstances or
//     deleteInstances operation finishes at once while its instances are
//     created or deleted in the background, which [WithSettleAfter] holds in
//     progress as it holds any instance change; listManagedInstances then
//     reports them CREATING or DELETING. An instance the template cannot
//     make, such as one naming a resource policy that does not exist, stays a
//     member, CREATING with no instance, whose lastAttempt holds the error. A
//     createInstances naming an instance that exists in the zone, or a
//     member, fails with 409 alreadyExists; one with a change in progress
//     counts a read of it first. A group's targetSize is its number of
//     members: an instance deleted other than through its group leaves it,
//     and the group does not replace it. Deleting a group deletes its
//     instances and resize requests, and deleting a template a group uses
//     fails with 400 resourceInUseByAnotherResource. Groups are zonal only;
//     versions, autohealing, target pools and stateful policies are
//     rejected, and instanceLifecyclePolicy, resourcePolicies, updatePolicy,
//     targetSizePolicy and namedPorts keep the JSON the caller sent, unchecked.
//   - A resize request is ACCEPTED when its insert finishes, CREATING while
//     its instances are created and SUCCEEDED once they run, all before the
//     insert returns unless [WithSettleAfter] holds it: then each read of the
//     request or its instances counts, it is CREATING on the last read in
//     progress, and with a negative count it stays ACCEPTED until
//     [Server.Settle]. A queued request makes no instances, and the group's
//     targetSize grows when it does. A request naming an instance that exists,
//     or one another ACCEPTED request names, fails in its operation with 400.
//     Only an ACCEPTED request can be cancelled, and it stays CANCELLED until
//     deleted; only a SUCCEEDED, FAILED or CANCELLED one can be deleted.
//     Either call otherwise fails with 412 conditionNotMet, saying the request
//     "has reached a final state" when it has. Capacity never runs out on its
//     own: [Server.FailResizeRequest] ends a request in FAILED, deleting what
//     it created, and [Server.FailResizeAttempt] records a failed attempt in
//     its lastAttempt while it waits. requestedRunDuration is recorded, not
//     enforced.
//   - A bulkInsert skips each instance whose name, or a disk it would
//     create, already exists, and creates the rest when they number at least
//     minCount: its operation succeeds, counting both in its
//     perLocationStatus, with no warning for what it skipped. With fewer, its
//     operation fails with VM_MIN_COUNT_NOT_REACHED and a
//     RESOURCE_ALREADY_EXISTS error per conflict and creates nothing. It
//     takes no fixed IP addresses or disk names, as the API does not. A name
//     pattern numbers new names after the highest existing match. A disk
//     created with an instance is named after it: the boot disk takes the
//     instance's name, the others the instance's name and their index.
//   - A zonal bulkInsert ignores locationPolicy. A regional one places every
//     instance in the first zone, in name order, that its locationPolicy does
//     not deny, or with targetShape BALANCED spreads them across those zones
//     in turn; it ignores location constraints, and does not weigh machine
//     types, accelerators or capacity. Its names must be free in every zone of
//     the region, and its name pattern numbers after the matches in all of
//     them.
//   - IP addresses come from 100.64.0.0/10 (external) and 10.0.0.0/8
//     (internal), never from routable ranges. An external address is unique
//     across every project and region; an internal one is unique within its
//     region, which stands in for its subnetwork. An instance's ephemeral
//     external address is released when it stops and replaced when it starts.
//     An instance may take a reserved address by its IP, which makes the
//     address IN_USE until the instance goes. Deleting the address then
//     leaves the IP with the instance until it goes, as the API does.
//   - List filters support the comparisons field = value, field != value, and
//     the regular expressions field eq re and field ne re, on each
//     resource's name, description, id, status and labels, among others. The
//     = form joins with AND, OR and parentheses, with OR binding tighter than
//     AND; the eq form joins only by juxtaposition, in parentheses. Lists are
//     ordered by name. Anything else, such as a wildcard or
//     orderBy=creationTimestamp desc, is rejected with 400 rather than
//     ignored. An aggregatedList lists only the scopes that have items.
//   - A fault rule's Resource for an insert is the resource being created, so
//     a rule can target the insert of one name. For a bulkInsert, zonal or
//     regional, it is the first instance it names in perInstanceProperties,
//     such as "projects/p/regions/us-east1/instances/node-1", or the zone's or
//     region's instances when it names none. For a group's createInstances,
//     deleteInstances, setInstanceTemplate or listManagedInstances it is the
//     group, and for a resize request's cancel the request.
//   - Compute Engine's operations and errors carry an HTTP status, not a
//     google.rpc.Code, so a fault's [fault.Fault.RPCCode] is ignored: a
//     failed operation reports its fault's Status, from which the client
//     derives the code, as for 409 ABORTED. Give
//     [fault.Fault.WithRPCCode] a fault without a Status to take the one
//     Google sends the code as.
//
// [WithPolicy] grants the caller a set of IAM permissions and refuses a call
// that needs one it lacks with 403 forbidden, "Required '<permission>'
// permission for '<resource>'", before any fault. A call needs its method's
// permission and those the fields of its request add, as each method's
// reference lists them: an instance insert that creates a boot disk from an
// image needs compute.disks.create and compute.images.useReadOnly, one with
// metadata compute.instances.setMetadata, and one with a service account
// compute.instances.setServiceAccount and iam.serviceAccounts.actAs. Where
// the reference names either of two permissions, as for an address insert
// that may be external or internal, either suffices. Polling an operation
// needs its scope's operations get permission. Permissions are not checked
// against the resource they act on: a grant covers every project.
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
package compute

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/stub"
)

// maxBody bounds a request body the server reads.
const maxBody = 1 << 20

// selfLinkBase prefixes every selfLink, as the real API does.
const selfLinkBase = "https://www.googleapis.com/compute/v1/"

// betaSelfLinkBase prefixes the selfLinks of resources the beta API answers with.
const betaSelfLinkBase = "https://www.googleapis.com/compute/beta/"

// Server is a stand-in for the Compute Engine API. Create one with [New]. It is
// safe for concurrent use.
type Server struct {
	mux    *http.ServeMux
	faults *fault.Injector
	policy *access.Policy
	now    func() time.Time

	settleAfter  int
	regionZones  map[string][]string
	accelerators map[string][]string
	zoneRegion   map[string]string
	zoneIDs      map[string]uint64

	mu         sync.Mutex
	nextID     uint64
	addresses  map[string]*collection[*Address]
	ipHolders  map[string]string
	operations map[string]*operation
	opOrder    []string
	opNext     int
	requests   map[string]*operation
	pending    map[*operation]struct{}
	nextIP     map[string]netip.Addr
	instances  map[string]*collection[*Instance]
	disks      map[string]*collection[*Disk]
	images     map[string]*Image
	snapshots  map[string]*collection[*Snapshot]
	policies   map[string]*collection[*ResourcePolicy]
	templates  map[string]*collection[*InstanceTemplate]
	groups     map[string]*collection[*InstanceGroupManager]
	routes     map[string]*collection[*Route]

	networks        map[string]*collection[*Network]
	subnetworks     map[string]*collection[*Subnetwork]
	routers         map[string]*collection[*Router]
	firewalls       map[string]*collection[*Firewall]
	globalAddresses map[string]*collection[*Address]
}

// Option configures a [Server].
type Option func(*Server)

// WithFaults makes the server ask in which calls to fail.
func WithFaults(in *fault.Injector) Option {
	return func(s *Server) { s.faults = in }
}

// WithClock sets the clock for creation and operation times. The default is time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *Server) { s.now = now }
}

// WithSettleAfter sets how many reads see a change to an instance, disk,
// snapshot or address in progress before it finishes: gets and lists that
// return the resource, and gets of its operation. The default, 0, finishes
// every change before the call that makes it returns, so the operation it
// answers with is already done. A negative n finishes changes only on [Server.Settle]. An
// operations.wait finishes the operation it waits for unless n is negative.
func WithSettleAfter(n int) Option {
	return func(s *Server) { s.settleAfter = n }
}

// WithZones sets the zones of region, such as "us-east1" with "us-east1-b"
// and "us-east1-c", in place of the built-in ones. With no zones it removes
// the region. Zonal calls to a zone the server does not have fail as the API
// fails them for an unknown zone.
func WithZones(region string, zones ...string) Option {
	return func(s *Server) {
		if len(zones) == 0 {
			delete(s.regionZones, region)
			return
		}
		s.regionZones[region] = slices.Clone(zones)
	}
}

// New returns an empty server.
func New(opts ...Option) *Server {
	s := &Server{
		mux:          http.NewServeMux(),
		now:          time.Now,
		regionZones:  defaultZones(),
		accelerators: map[string][]string{},
		nextID:       1_000_000_000_000_000_000,
		addresses:    map[string]*collection[*Address]{},
		ipHolders:    map[string]string{},
		operations:   map[string]*operation{},
		requests:     map[string]*operation{},
		pending:      map[*operation]struct{}{},
		instances:    map[string]*collection[*Instance]{},
		disks:        map[string]*collection[*Disk]{},
		images:       map[string]*Image{},
		snapshots:    map[string]*collection[*Snapshot]{},
		policies:     map[string]*collection[*ResourcePolicy]{},
		templates:    map[string]*collection[*InstanceTemplate]{},
		groups:       map[string]*collection[*InstanceGroupManager]{},
		routes:       map[string]*collection[*Route]{},

		networks:        map[string]*collection[*Network]{},
		subnetworks:     map[string]*collection[*Subnetwork]{},
		routers:         map[string]*collection[*Router]{},
		firewalls:       map[string]*collection[*Firewall]{},
		globalAddresses: map[string]*collection[*Address]{},
		nextIP: map[string]netip.Addr{
			// Neither range is routable on the internet, so a test cannot reach a real host by mistake.
			addressExternal: netip.MustParseAddr("100.64.0.1"),
			addressInternal: netip.MustParseAddr("10.0.0.2"),
		},
	}
	for _, opt := range opts {
		opt(s)
	}
	s.indexZones()
	s.registerRoutes()
	return s
}

func (s *Server) registerRoutes() {
	const (
		project = "/compute/v1/projects/{project}"
		region  = project + "/regions/{region}"
		zone    = project + "/zones/{zone}"
		global  = project + "/global"
		beta    = "/compute/beta/projects/{project}/regions/{region}"
	)
	s.route("GET "+region+"/addresses", "compute.addresses.list", "", s.listAddresses, nil)
	s.route("POST "+region+"/addresses", "compute.addresses.insert", "", s.insertAddress, withNameFromBody)
	s.route("GET "+region+"/addresses/{name}", "compute.addresses.get", "", s.getAddress, nil)
	s.route("DELETE "+region+"/addresses/{name}", "compute.addresses.delete", "", s.deleteAddress, nil)
	s.route("POST "+region+"/addresses/{name}/setLabels", "compute.addresses.setLabels", "/setLabels", s.setAddressLabels, nil)

	s.route("GET "+project+"/zones", "compute.zones.list", "", s.listZones, nil)
	s.route("GET "+zone, "compute.zones.get", "", s.getZone, nil)

	s.route("GET "+project+"/aggregated/acceleratorTypes", "compute.acceleratorTypes.aggregatedList", "", s.aggregatedAcceleratorTypes, nil)
	s.route("GET "+zone+"/acceleratorTypes", "compute.acceleratorTypes.list", "", s.listAcceleratorTypes, nil)
	s.route("GET "+zone+"/acceleratorTypes/{name}", "compute.acceleratorTypes.get", "", s.getAcceleratorType, nil)

	s.route("POST "+zone+"/instances/bulkInsert", "compute.instances.bulkInsert", "/bulkInsert", s.bulkInsertInstances, withBulkTarget)
	s.route("POST "+region+"/instances/bulkInsert", "compute.regionInstances.bulkInsert", "/bulkInsert", s.bulkInsertInstances, withBulkTarget)
	s.route("POST "+zone+"/instances", "compute.instances.insert", "", s.insertInstance, withNameFromBody)
	s.route("GET "+zone+"/instances", "compute.instances.list", "", s.listInstances, nil)
	s.route("GET "+project+"/aggregated/instances", "compute.instances.aggregatedList", "", s.aggregatedInstances, nil)
	s.route("GET "+zone+"/instances/{name}", "compute.instances.get", "", s.getInstance, nil)
	s.route("DELETE "+zone+"/instances/{name}", "compute.instances.delete", "", s.deleteInstance, nil)
	for _, verb := range []string{"stop", "start", "suspend", "resume", "setLabels", "setMachineType", "addAccessConfig", "attachDisk", "detachDisk"} {
		s.route("POST "+zone+"/instances/{name}/"+verb, "compute.instances."+verb, "/"+verb, s.instanceVerb(verb), nil)
	}

	s.route("GET "+zone+"/disks", "compute.disks.list", "", s.listDisks, nil)
	s.route("GET "+project+"/aggregated/disks", "compute.disks.aggregatedList", "", s.aggregatedDisks, nil)
	s.route("POST "+zone+"/disks", "compute.disks.insert", "", s.insertDisk, withNameFromBody)
	s.route("GET "+zone+"/disks/{name}", "compute.disks.get", "", s.getDisk, nil)
	s.route("DELETE "+zone+"/disks/{name}", "compute.disks.delete", "", s.deleteDisk, nil)

	s.route("GET "+global+"/snapshots", "compute.snapshots.list", "", s.listSnapshots, nil)
	s.route("POST "+global+"/snapshots", "compute.snapshots.insert", "", s.insertSnapshot, withNameFromBody)
	s.route("GET "+global+"/snapshots/{name}", "compute.snapshots.get", "", s.getSnapshot, nil)
	s.route("DELETE "+global+"/snapshots/{name}", "compute.snapshots.delete", "", s.deleteSnapshot, nil)

	s.route("GET "+beta+"/resourcePolicies", "compute.resourcePolicies.list", "", s.listPolicies, nil)
	s.route("POST "+beta+"/resourcePolicies", "compute.resourcePolicies.insert", "", s.insertPolicy, withNameFromBody)
	s.route("GET "+beta+"/resourcePolicies/{name}", "compute.resourcePolicies.get", "", s.getPolicy, nil)
	s.route("DELETE "+beta+"/resourcePolicies/{name}", "compute.resourcePolicies.delete", "", s.deletePolicy, nil)

	s.route("GET "+global+"/instanceTemplates", "compute.instanceTemplates.list", "", s.listTemplates, nil)
	s.route("POST "+global+"/instanceTemplates", "compute.instanceTemplates.insert", "", s.insertTemplate, withNameFromBody)
	s.route("GET "+global+"/instanceTemplates/{name}", "compute.instanceTemplates.get", "", s.getTemplate, nil)
	s.route("DELETE "+global+"/instanceTemplates/{name}", "compute.instanceTemplates.delete", "", s.deleteTemplate, nil)

	const (
		groups  = zone + "/instanceGroupManagers"
		resizes = groups + "/{group}/resizeRequests"
	)
	s.route("GET "+groups, "compute.instanceGroupManagers.list", "", s.listGroupManagers, nil)
	s.route("GET "+project+"/aggregated/instanceGroupManagers", "compute.instanceGroupManagers.aggregatedList", "", s.aggregatedGroupManagers, nil)
	s.route("POST "+groups, "compute.instanceGroupManagers.insert", "", s.insertGroupManager, withNameFromBody)
	s.route("GET "+groups+"/{name}", "compute.instanceGroupManagers.get", "", s.getGroupManager, nil)
	s.route("DELETE "+groups+"/{name}", "compute.instanceGroupManagers.delete", "", s.deleteGroupManager, nil)
	s.route("POST "+groups+"/{name}/createInstances", "compute.instanceGroupManagers.createInstances", "/createInstances", s.createGroupInstances, nil)
	s.route("POST "+groups+"/{name}/deleteInstances", "compute.instanceGroupManagers.deleteInstances", "/deleteInstances", s.deleteGroupInstances, nil)
	s.route("POST "+groups+"/{name}/setInstanceTemplate", "compute.instanceGroupManagers.setInstanceTemplate", "/setInstanceTemplate", s.setGroupTemplate, nil)
	s.route("POST "+groups+"/{name}/listManagedInstances", "compute.instanceGroupManagers.listManagedInstances", "/listManagedInstances", s.listManagedInstances, nil)

	s.route("GET "+resizes, "compute.instanceGroupManagerResizeRequests.list", "", s.listResizeRequests, nil)
	s.route("POST "+resizes, "compute.instanceGroupManagerResizeRequests.insert", "", s.insertResizeRequest, withNameFromBody)
	s.route("GET "+resizes+"/{name}", "compute.instanceGroupManagerResizeRequests.get", "", s.getResizeRequest, nil)
	s.route("DELETE "+resizes+"/{name}", "compute.instanceGroupManagerResizeRequests.delete", "", s.deleteResizeRequest, nil)
	s.route("POST "+resizes+"/{name}/cancel", "compute.instanceGroupManagerResizeRequests.cancel", "/cancel", s.cancelResizeRequest, nil)

	s.route("GET "+global+"/routes", "compute.routes.list", "", s.listRoutes, nil)
	s.route("POST "+global+"/routes", "compute.routes.insert", "", s.insertRoute, withNameFromBody)
	s.route("GET "+global+"/routes/{name}", "compute.routes.get", "", s.getRoute, nil)
	s.route("DELETE "+global+"/routes/{name}", "compute.routes.delete", "", s.deleteRoute, nil)

	s.route("GET "+global+"/networks", "compute.networks.list", "", s.listNetworks, nil)
	s.route("POST "+global+"/networks", "compute.networks.insert", "", s.insertNetwork, withNameFromBody)
	s.route("GET "+global+"/networks/{name}", "compute.networks.get", "", s.getNetwork, nil)
	s.route("DELETE "+global+"/networks/{name}", "compute.networks.delete", "", s.deleteNetwork, nil)

	s.route("GET "+region+"/subnetworks", "compute.subnetworks.list", "", s.listSubnetworks, nil)
	s.route("GET "+project+"/aggregated/subnetworks", "compute.subnetworks.aggregatedList", "", s.aggregatedSubnetworks, nil)
	s.route("POST "+region+"/subnetworks", "compute.subnetworks.insert", "", s.insertSubnetwork, withNameFromBody)
	s.route("GET "+region+"/subnetworks/{name}", "compute.subnetworks.get", "", s.getSubnetwork, nil)
	s.route("DELETE "+region+"/subnetworks/{name}", "compute.subnetworks.delete", "", s.deleteSubnetwork, nil)

	s.route("GET "+region+"/routers", "compute.routers.list", "", s.listRouters, nil)
	s.route("GET "+project+"/aggregated/routers", "compute.routers.aggregatedList", "", s.aggregatedRouters, nil)
	s.route("POST "+region+"/routers", "compute.routers.insert", "", s.insertRouter, withNameFromBody)
	s.route("GET "+region+"/routers/{name}", "compute.routers.get", "", s.getRouter, nil)
	s.route("PATCH "+region+"/routers/{name}", "compute.routers.patch", "", s.patchRouter, nil)
	s.route("DELETE "+region+"/routers/{name}", "compute.routers.delete", "", s.deleteRouter, nil)

	s.route("GET "+global+"/firewalls", "compute.firewalls.list", "", s.listFirewalls, nil)
	s.route("POST "+global+"/firewalls", "compute.firewalls.insert", "", s.insertFirewall, withNameFromBody)
	s.route("GET "+global+"/firewalls/{name}", "compute.firewalls.get", "", s.getFirewall, nil)
	s.route("DELETE "+global+"/firewalls/{name}", "compute.firewalls.delete", "", s.deleteFirewall, nil)

	s.route("GET "+global+"/addresses", "compute.globalAddresses.list", "", s.listAddresses, nil)
	s.route("POST "+global+"/addresses", "compute.globalAddresses.insert", "", s.insertGlobalAddress, withNameFromBody)
	s.route("GET "+global+"/addresses/{name}", "compute.globalAddresses.get", "", s.getAddress, nil)
	s.route("DELETE "+global+"/addresses/{name}", "compute.globalAddresses.delete", "", s.deleteAddress, nil)
	s.route("POST "+global+"/addresses/{name}/setLabels", "compute.globalAddresses.setLabels", "/setLabels", s.setAddressLabels, nil)

	for _, scope := range []struct{ path, kind string }{{zone, "zone"}, {region, "region"}, {beta, "region"}, {global, "global"}} {
		s.route("GET "+scope.path+"/operations/{name}", "compute."+scope.kind+"Operations.get", "", s.getOperation, nil)
		s.route("POST "+scope.path+"/operations/{name}/wait", "compute."+scope.kind+"Operations.wait", "/wait", s.waitOperation, nil)
	}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, notFound(resourcePath(r)))
	})
}

// resourcePath is r's path without its API version prefix.
func resourcePath(r *http.Request) string {
	if p, ok := strings.CutPrefix(r.URL.Path, "/compute/beta/"); ok {
		return p
	}
	return strings.TrimPrefix(r.URL.Path, "/compute/v1/")
}

// ServeHTTP answers a Compute Engine REST call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

// handler answers one method. It returns the response body, or an error.
// A non-nil opFault means the call's operation must fail without the call
// taking effect.
type handler func(r *http.Request, opFault *apiError) (any, *apiError)

// withNameFromBody makes a call that creates a resource name the resource it
// creates, from the request body, so a fault rule can target one name.
func withNameFromBody(r *http.Request, collection string) string {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	r.Body = io.NopCloser(bytes.NewReader(body))
	var named struct {
		Name string `json:"name"`
	}
	if err != nil || json.Unmarshal(body, &named) != nil || named.Name == "" {
		return collection
	}
	return collection + "/" + named.Name
}

// route registers h for pattern as method. A non-nil target names the call's
// resource from the request, in place of its path.
func (s *Server) route(pattern, method, verb string, h handler, target func(*http.Request, string) string) {
	startsOperation := !strings.HasPrefix(pattern, http.MethodGet+" ") && verb != "/wait" && verb != "/listManagedInstances"
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		resource := strings.TrimSuffix(resourcePath(r), verb)
		if target != nil {
			resource = target(r, resource)
		}
		if s.policy != nil {
			if missing := s.policy.Check(access.Call{Method: method, Resource: resource, Needs: needs(method, r)}); missing != nil {
				writeError(w, permissionDenied(missing, resource))
				return
			}
		}
		f, _ := s.faults.Decide(fault.Call{Method: method, Resource: resource})
		reject := f.Mode == fault.ModeReject || f.Mode == fault.ModeFailOperation && !startsOperation
		stub.Serve(w, r, f, reject, "", func() { writeError(w, faultError(f)) }, func() (func(), bool) {
			var opFault *apiError
			if f.Mode == fault.ModeFailOperation {
				opFault = faultError(f)
			}
			var body any
			err := s.checkZone(r)
			if err == nil {
				body, err = h(r, opFault)
			}
			if err != nil {
				return func() { writeError(w, err) }, false
			}
			return func() { writeJSON(w, http.StatusOK, body) }, true
		})
	})
}

// decodeBody reads a JSON request body into v.
func decodeBody(r *http.Request, v any) *apiError {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		return invalid("reading the request body: %v", err)
	}
	if err := json.Unmarshal(body, v); err != nil {
		if _, ok := errors.AsType[*json.SyntaxError](err); ok {
			return invalid("Invalid JSON payload received: %v", err)
		}
		return invalid("Invalid value in the request body: %v", err)
	}
	return nil
}

// decodeStrict reads a JSON request body into v, rejecting fields v does not
// have, as the API rejects fields it does not know.
func decodeStrict(r *http.Request, v any) *apiError {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		return invalid("reading the request body: %v", err)
	}
	return unmarshalStrict(body, v)
}

// unmarshalStrict decodes data into v, rejecting fields v does not have.
func unmarshalStrict(data []byte, v any) *apiError {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			return invalid("Invalid JSON payload received. Unknown name %s: Cannot find field.", name)
		}
		if _, ok := errors.AsType[*json.SyntaxError](err); ok {
			return invalid("Invalid JSON payload received: %v", err)
		}
		return invalid("Invalid value in the request body: %v", err)
	}
	return nil
}

// newID returns a fresh resource or operation ID. The caller holds s.mu.
func (s *Server) newID() uint64 {
	s.nextID++
	return s.nextID
}

// timestamp formats t as the API does.
func timestamp(t time.Time) string { return t.Format("2006-01-02T15:04:05.000-07:00") }

// requestID returns the key a call's requestId replays under, scoped to its
// project and method, or "" when the call has none. The API requires the ID to
// be a non-zero UUID.
func requestID(r *http.Request) (string, *apiError) {
	id := r.URL.Query().Get("requestId")
	if id == "" {
		return "", nil
	}
	if !validUUID(id) {
		return "", invalid("Invalid value for field 'requestId': '%s'. The request ID must be a valid UUID other than the zero UUID.", id)
	}
	return r.PathValue("project") + " " + r.Pattern + " " + id, nil
}

func validUUID(id string) bool {
	if len(id) != 36 || id == "00000000-0000-0000-0000-000000000000" {
		return false
	}
	for i, c := range []byte(id) {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !strings.ContainsRune("0123456789abcdefABCDEF", rune(c)) {
				return false
			}
		}
	}
	return true
}

func regionPath(r *http.Request) string {
	return fmt.Sprintf("projects/%s/regions/%s", r.PathValue("project"), r.PathValue("region"))
}
