// Package arm is a stand-in for Azure Resource Manager, for testing code that
// calls it through the official Azure SDK for Go.
//
// [Server] is an [http.Handler] that keeps resources in memory and answers the
// REST calls the SDK's arm* client packages make. Serve it with
// [net/http/httptest] and point a client at it by giving the client options a
// cloud configuration whose ResourceManager endpoint is the server's URL, with
// any token credential and InsecureAllowCredentialWithHTTP. A
// [fault.Injector] makes chosen calls fail, including after they took effect,
// so tests can check that code which retries converges.
//
// It covers:
//
//   - resource groups: get, check existence, create or update, list (with
//     tag filters), list the resources in one (with tag filters), delete,
//     which deletes everything in the group that nothing outside it uses, and
//     validate and move resources from one group to another;
//   - Microsoft.Resources tags: the tags at a group's or resource's scope
//     (get);
//   - Microsoft.Network: virtual networks, NAT gateways, load balancers,
//     network security groups, network interfaces, public IP addresses and
//     private endpoints (create or update, update tags, get, delete and list
//     in a subscription; virtual networks, NAT gateways, load balancers and
//     private endpoints also list in a group), subnets (create or update, get, list
//     and delete), and the IP configurations and public IP addresses of scale
//     set VMs (get);
//   - Microsoft.Network private DNS: zones and virtual network links in the
//     global location (create or update, get; another location fails with
//     MissingRegistrationForLocation), and A record sets (create or update,
//     get, delete);
//   - Microsoft.Compute virtual machines: create or update, update, get,
//     list in a group or a subscription, instance view, deallocate, power
//     off, start and delete, their data disks, and their extensions (create
//     or update, get, list on a VM and delete);
//   - Microsoft.Compute scale sets in the Uniform orchestration mode: create
//     or update, update, get, list in a group, delete and delete instances,
//     and their VMs (list, get, and update with their data disks); and in the
//     Flexible mode, with or without a scaling profile: create or update,
//     update tags, get, list in a group and delete, with VMs that join one
//     when they are created;
//   - Microsoft.Compute resource SKUs: list, as [WithResourceSKUs] sets them;
//   - Microsoft.Compute Marketplace VM images: a location's publishers, a
//     publisher's offers, an offer's SKUs and a SKU's versions (list), and a
//     version (get), as [Server.PutImage] sets them;
//   - Microsoft.Compute managed disks and snapshots: create or update, get,
//     list in a group and delete, and a snapshot's access (grant and revoke);
//   - Microsoft.Compute galleries, their image definitions and image
//     versions: create or update, get, list in their group, gallery or image
//     definition, and delete, and image versions also update;
//   - Microsoft.Storage: storage accounts (create, get, list in a group or
//     subscription, list keys and delete), name availability checks, the
//     blob, file, queue and table services' properties (set and get), blob
//     containers (create, get, list with soft-deleted ones and delete), their
//     legal holds (set and clear) and immutability policies (create or update
//     and lock), file shares (create, snapshot, get with usage stats or
//     as a snapshot, list with snapshots and soft-deleted ones, delete and
//     restore), and queues and tables (create, get, list and delete);
//   - the Blob service's data plane, which [Server.Blob] serves: List
//     Containers, Create Container, Delete Container, Get Container
//     Properties, List Blobs, Put Blob, Put Block, Put Block List, Snapshot
//     Blob, Get Blob Properties and Delete Blob, for block blobs;
//   - Microsoft.NetApp: accounts, capacity pools and volumes (create or
//     update, get, list in their group, account or pool, and delete), volume
//     snapshots (create, get, list and delete), an account's backup vaults,
//     backup policies, snapshot policies and volume groups and a pool's
//     caches (create or update, get, list and delete), and a backup vault's
//     backups (get, list and delete);
//   - Microsoft.StorageCache: Azure Managed Lustre file systems (create or
//     update, get, list in a group and delete), and subnet checks;
//   - Microsoft.CognitiveServices: accounts (create or update, get, list keys
//     and delete), their deployments (create or update, get, list and
//     delete), deleted accounts (get and purge) and model capacities (list,
//     as [WithModelCapacities] sets them);
//   - the Azure OpenAI data plane of Cognitive Services accounts, which
//     [Server.OpenAI] serves: On Your Data ingestion jobs (create and get)
//     and their runs (get and list), which fill the search service a job
//     names;
//   - Microsoft.Search: search services (create or update, get and delete)
//     and their admin keys (list);
//   - the Azure AI Search data plane, which [Server.Search] serves: indexes,
//     data sources and indexers (create or update, get and delete), indexer
//     runs and status, and documents (index, and search for all);
//   - Microsoft.KeyVault: vaults (create or update, get and list in a group);
//   - Microsoft.Insights: Application Insights components (create or update,
//     get and list in a group);
//   - Microsoft.OperationalInsights: Log Analytics workspaces (create or
//     update, which recovers a deleted one, get, list in a group and delete);
//   - Microsoft.MachineLearningServices: workspaces (create or update, get and
//     delete);
//   - Microsoft.Authorization: role assignments at a resource group's scope
//     (create and delete), and the caller's effective permissions at a
//     subscription's, group's or resource's scope (list);
//   - Microsoft.Resources resource providers: a subscription's registration
//     of a namespace (get and register);
//   - Microsoft.CostManagement: exports at a subscription's scope (create or
//     update, get, list and delete).
//
// Other calls answer 404. Every call needs an api-version, which may be any
// value, and a bearer token, which is not checked. Where it differs from
// Azure:
//
//   - Long-running operations finish before the call that starts them
//     returns: a create answers 201, an update 200, with provisioningState
//     Succeeded, and an action or delete answers 200 with no polling header,
//     so the SDK's pollers are done at once. [WithSettleAfter] holds changes in
//     progress instead: the call answers 200, 201 or 202 with an
//     Azure-AsyncOperation URL the server answers (and, for an action or
//     delete, a Location URL), and the resource shows Creating, Updating or
//     Deleting, for more reads of it or its operation, or until
//     [Server.Settle]. Polling URLs carry a retry-after-ms of 10, so the SDK
//     polls quickly. Deleting a resource group answers 202 with a Location
//     URL only, and a private DNS zone or link change in progress answers 202
//     with an empty object, as Azure does.
//   - A change to a resource that has another in progress is answered as its
//     provider answers it. Virtual networks, subnets, NAT gateways, load
//     balancers, network security groups, network interfaces and public IP
//     addresses fail it with 429 RetryableError
//     (RetryableErrorDueToAnotherOperation) and virtual network links with 409
//     Conflict, counting the call as a read of the change in progress. A VM
//     or scale set change preempts the one in progress, which takes effect
//     and ends Canceled with OperationPreempted, unless that one is a
//     deletion: then a delete answers with it and other changes fail with 409
//     OperationNotAllowed. Other changes in progress, such as a zone's, and
//     those to resources a call references, finish first. A change to a
//     resource group being deleted, or to anything in it, fails with
//     ResourceGroupBeingDeleted.
//   - Deleting a resource group deletes each resource in it once nothing uses
//     it. When something outside the group still uses a resource in it, such
//     as a VM in another group attached to one of its network interfaces, or
//     an interface elsewhere that references its network security group or
//     public IP address, the deletion deletes the rest and its operation fails
//     with 409 ResourceGroupDeletionBlocked, leaving the group Succeeded with
//     the resources in use and what they use. The error has a detail for each
//     resource left, whose target is its ID and whose message is the error
//     deleting it alone answers, such as NicInUse, as Azure reports it. The
//     status, and that everything else is deleted before the operation
//     fails, are inferred.
//   - Listing a group's resources lists those of the types ARM tracks, the
//     ones with a location, nested ones such as VM extensions, gallery image
//     versions and virtual network links included, ordered by ID. Proxy types
//     such as subnets, record sets, blob containers, Cognitive Services
//     deployments and role assignments are left out. Each entry shows the
//     id, type, location, tags, extendedLocation, kind, plan, sku, identity
//     and managedBy that a GET of the resource shows, and with $expand its
//     provisioningState, so an Application Insights component's id and type
//     are in lower case, as its GET shows them. It takes the tag $filter a
//     group list takes, and with a tagValue clause leaves out each entry's
//     tags, as Azure does, and an $expand of createdTime and
//     provisioningState. Other filters, such as on name, location or
//     resourceType, or with substringof or startswith, and changedTime fail
//     with 400.
//   - Lists answer every item on one page unless [WithPageSize] sets a page
//     size: then they answer that many at a time, with a nextLink to the rest,
//     as Azure pages them, where Azure chooses its own page size. A nextLink
//     repeats the call's parameters and adds a $skiptoken, which is opaque,
//     except that a storage account's containers, shares and queues take
//     $maxpagesize, as Azure does, and page with $skipToken=/{account}/{name}
//     as Azure's examples show. A $maxpagesize that is not a positive number
//     fails with 400 InvalidQueryParameterValue, which is inferred. Listing
//     groups or a group's resources with $top returns at most that many, with
//     no nextLink; Azure may page them instead. A list's skip token names the
//     last item it answered, by name, ID or a scale set VM's instance ID, and
//     the next page starts after it, so a list survives creates and deletes
//     between pages, where Azure's tokens may not; lists an option sets, such
//     as resource SKUs, are not changed by calls and page by place. Tables
//     page at [WithPageSize] but take no
//     $maxpagesize, which their API does not define. VM extensions, Cost
//     Management exports and Marketplace images answer one page, as their
//     clients do not page.
//   - A fault that fails an operation leaves no trace of the call, where
//     Azure may leave the resource Failed; [Server.FailProvisioning] sets up
//     a resource in that state.
//   - Resource names, subscription IDs and locations are not validated, and
//     names match without regard to case. Tags are not validated. Fields the
//     server only records keep the JSON the caller sent; fields it does not
//     know are rejected with InvalidRequestContent, and values it does not
//     model, such as a Flexible scale set's capacity, with BadRequest.
//   - A virtual network PUT replaces its subnets: properties.subnets creates
//     or updates those it lists and deletes the rest, failing with
//     InUseSubnetCannotBeDeleted when one holds an address. A subnet takes
//     addressPrefix or addressPrefixes, IPv4 only, which must lie in the
//     virtual network's address space (400 NetcfgSubnetRangeOutsideVnet), not
//     overlap another subnet's (400 NetcfgSubnetRangesOverlap) and be no
//     smaller than a /29, the smallest Microsoft documents; a smaller one fails
//     with 400 NetcfgInvalidSubnet, the code Azure answers for an invalid
//     subnet, which for this case is inferred. A prefix that is not a network
//     address in CIDR notation fails with 400 InvalidCIDRNotation, the code
//     Microsoft documents; its message is inferred. Changing the prefixes of a
//     subnet that holds an address fails with 400 InUseSubnetCannotBeUpdated.
//     A subnet's NAT gateway and network security group must exist in its
//     virtual network's location, or the write fails with
//     InvalidResourceReference, and a PUT that leaves one out detaches it.
//     Delegations and service endpoints are recorded: their actions and
//     locations are as the caller sent them, where Azure fills them in. A
//     subnet does not list the IP configurations, private endpoints or other
//     resources in it. Deleting a subnet, or the virtual network holding it,
//     while it holds an address fails with 400 InUseSubnetCannotBeDeleted,
//     naming what holds it; deleting a virtual network deletes its subnets.
//     A missing subnet answers 404 ResourceNotFound, as other types do, which
//     is inferred.
//   - A NAT gateway takes the Standard SKU, which it shows with the Regional
//     tier, and is Standard when the body names none, which is inferred; its
//     idleTimeoutInMinutes is 4 unless set. Its public IP addresses must exist
//     in its location, and each shows the NAT gateway as its natGateway. One
//     already used by an interface, a load balancer or another NAT gateway
//     fails with 400 PublicIPAddressInUse, and a public IP address a NAT
//     gateway uses cannot be deleted (PublicIPAddressCannotBeDeleted); both
//     are inferred from how Azure answers an interface's public IP address.
//     Public IP prefixes are recorded, not checked. The NAT gateway lists the
//     subnets that use it, and deleting it while one does fails with 400
//     InUseNatGatewayCannotBeDeleted; the code and message are inferred.
//   - A load balancer is public and takes the Standard SKU, which it shows
//     with the Regional tier, and is Standard when the body names none, which
//     is inferred. Each frontend IP configuration takes a public IP address in
//     its location, which shows the frontend as its ipConfiguration. One
//     already used by an interface, a NAT gateway or another frontend fails
//     with 400 PublicIPAddressInUse, inferred as for a NAT gateway, and one a
//     frontend uses cannot be deleted. Frontends, backend address pools and
//     outbound rules show as children, with IDs under the load balancer, its
//     etag and provisioningState, and the references between them. An
//     outbound rule's backendAddressPool and frontendIPConfigurations must
//     name children in the same body, or the write fails with
//     InvalidResourceReference, the code Azure answers for a reference that
//     does not resolve, which for one inside a load balancer is inferred. An
//     outbound rule needs protocol, as the API requires; its
//     idleTimeoutInMinutes is 4 and enableTcpReset false unless set. A scale
//     set's or interface's IP configuration joins a pool through
//     loadBalancerBackendAddressPools, which must name a pool a load balancer
//     in its location holds, or the write fails with InvalidResourceReference,
//     and the pool lists it in backendIPConfigurations. A scale set VM's entry
//     there, its IP configuration under
//     virtualMachines/{instance}/networkInterfaces, is inferred.
//   - Outbound rule ports are checked as Microsoft documents outbound rules,
//     with the codes it lists for them: allocatedOutboundPorts that is not a
//     multiple of 8 fails with 400
//     SpecifiedAllocatedOutboundPortsForOutboundRuleIsNotAMultipleOfEight,
//     more than 64,000 with
//     SpecifiedAllocatedOutboundPortsForOutboundRuleExceedsTotalNumberOfAllowedPortsPerRule,
//     and more than the rule's frontends give each member of its pool, 64,000
//     per public IP address, with
//     SpecifiedAllocatedOutboundPortsForOutboundRuleExceedsTotalNumberOfAvailablePorts,
//     naming the ports each member could have, in multiples of 8. The members
//     are the primary IP configurations in the pool, one for each VM of a
//     scale set; secondary ones do not count, as outbound rules do not apply
//     to them. The check fails whichever write would break it: the load
//     balancer's, or the scale set or interface write that grows the pool,
//     such as a capacity raise, as Azure fails a scale set operation with it.
//     The first two messages and the status of all three are inferred. A rule
//     with no ports, or 0, takes the default allocation, is not checked and
//     shows the ports Microsoft's default allocation table gives the pool's
//     size, times its frontends, up to 1,024; that an empty pool's shows 1,024
//     is recorded, the rest inferred.
//   - Deleting a load balancer whose pool a scale set uses fails with 400
//     LoadBalancerInUseByVirtualMachineScaleSet, as Azure answers it. Deleting
//     one whose pool an interface uses, or a PUT that leaves out a pool in
//     use, fails with 400 InUseBackendAddressPoolCannotBeDeleted, whose code
//     and message are inferred. Load balancing rules, probes, inbound NAT
//     rules and pools, internal frontends, public IP prefixes and backend
//     addresses given by IP address are not modeled, and a body that gives
//     one fails with BadRequest; nor are an outbound rule's allocationPolicy,
//     which is not shown, or the routes of a load balancer's children, such
//     as backendAddressPools/{name}. The operation name a change in progress
//     gives in RetryableErrorDueToAnotherOperation, PutLoadBalancerOperation,
//     is inferred.
//   - A subnet the server does not hold, such as one a network interface,
//     private endpoint or scale set names in a virtual network the server
//     never saw, is recorded, not checked. Private IP addresses in a subnet
//     the server holds come from its first prefix; in any other they come
//     from 10.0.0.0/8 ([WithPrivateRange]), unique within the subnet ID. Either
//     way the range's first four and last addresses, which Azure reserves in
//     a subnet, are left out. Public addresses come from 100.64.0.0/10
//     ([WithPublicRange]), unique across the server, assigned when the address
//     is created whatever its allocation method. A change that needs more
//     addresses than the range has free fails with SubnetIsFull or
//     PublicIPCountLimitReached, the codes Azure answers for a full subnet and
//     the public IP address quota. A static private address need not lie in
//     its subnet's prefix. Network security groups list no default rules.
//   - A virtual machine takes existing network interfaces only, not
//     networkInterfaceConfigurations. Its OS disk gets a name and a managed
//     disk ID, with the group's name upper-cased as Azure writes it. Deleting
//     it deletes the interfaces whose deleteOption is Delete and detaches the
//     rest.
//   - An update that changes a VM's osProfile.customData or its Linux SSH
//     public keys fails with 409 PropertyChangeNotAllowed, "Changing property
//     'customData' is not allowed." or naming
//     linuxConfiguration.ssh.publicKeys, as Azure refuses both; one that
//     leaves either out keeps it, as a GET leaves out customData.
//   - A VM create whose operation [fault.ModeFailOperation] fails leaves the
//     VM Failed, as Azure leaves a VM whose provisioning failed, such as with
//     AllocationFailed: it has its interfaces and OS disk, no power state, and
//     an instance view whose one status is
//     ProvisioningState/failed/{code} at level Error with the error's
//     message. A PUT over it provisions it again, as a retry does in Azure;
//     deleting it deletes it. A failed update leaves the VM as it was.
//   - Powering a VM off (powerOff, with or without skipShutdown) stops it,
//     showing PowerState/stopping while in progress and then
//     PowerState/stopped, VM stopped; it keeps its OS disk Attached and its
//     LastOwnershipUpdateTime, as a stopped VM keeps its resources allocated.
//     Start runs it again.
//   - A VM made from an image makes its OS disk a managed disk, Attached and
//     managed by the VM, and Reserved while the VM is deallocated, as Azure
//     documents those states. Its SKU is the OS disk's storageAccountType and
//     its size the OS disk's diskSizeGB, or Standard_LRS and 30 GB, which are
//     inferred. Deleting the VM deletes the disk when the OS disk's
//     deleteOption is Delete and detaches it otherwise. A VM that attaches an
//     OS disk the server holds (createOption Attach) attaches it, and fails
//     with 409 OperationNotAllowed when another VM has it, inferred from how
//     Azure refuses to delete an attached disk; one the server does not hold
//     is recorded, not checked. Deleting an attached disk fails with 409
//     OperationNotAllowed, naming the VM. A disk's LastOwnershipUpdateTime,
//     capitalized as Azure writes it, is when a VM last attached or released
//     it, or was last deallocated or started while holding it, and is absent
//     until then. A scale set VM's OS disk is not a disk the server holds;
//     its data disks are, as below.
//   - A VM's PATCH takes tags and storageProfile.dataDisks. The OS disk and
//     image reference it sends back are kept as they were, except that
//     renaming the OS disk fails with PropertyChangeNotAllowed; other
//     properties, identity, plan and zones fail with 400 as not supported,
//     so change them with a PUT. It answers 200, with an
//     Azure-AsyncOperation URL while it is in progress.
//   - A VM's data disks attach managed disks that exist (createOption
//     Attach), each at its own lun from 0 to 63. A lun outside that range,
//     which Azure narrows by VM size, or one two disks share ("A disk at LUN
//     0 already exists.") fails with InvalidParameter, which is inferred.
//     Other createOptions, image, vhd and sourceResource fail with 400 as
//     not supported. A PUT or PATCH that lists dataDisks replaces them: a
//     disk it leaves out, or marks toBeDetached, is detached and dropped from
//     the list, as Microsoft documents detaching a data disk. One that leaves
//     out dataDisks keeps them, which for a PUT is inferred, as one that
//     leaves out osProfile keeps it. Attaching a disk another VM holds fails
//     with 409 OperationNotAllowed, as for an OS disk; a disk the server does
//     not hold is recorded, not checked, and the location of one it holds is
//     not checked. A data disk shows its disk's name and diskSizeGB,
//     toBeDetached false, and deleteOption Detach unless set, the default
//     Microsoft documents. Its disk shows managedBy and diskState as an OS
//     disk does, and its LastOwnershipUpdateTime moves as an OS disk's does.
//     Deleting the VM detaches its data disks, deleting those whose
//     deleteOption is Delete, and deleting a group that holds a disk a VM
//     elsewhere has attached fails with ResourceGroupDeletionBlocked, as an
//     attached disk cannot be deleted. caching, writeAcceleratorEnabled and
//     detachOption are recorded, not modeled.
//   - A scale set VM's update (a PUT of the VM) attaches and detaches its
//     data disks as a VM's PUT does: the same luns, createOption Attach, a
//     disk another VM or scale set VM holds failing with 409
//     OperationNotAllowed, and a disk left out of dataDisks, or marked
//     toBeDetached, detached. Unlike a VM's, each data disk must be a disk
//     the server holds, or the update fails with 404 NotFound, and be in the
//     scale set's location, or it fails with 400 InvalidParameter; both codes
//     are inferred, from how a VM's network interface is refused for the same
//     reasons. A VM's data disks are recorded without these two checks, as
//     above. The disk shows the scale set VM's ID as its managedBy, and the
//     scale set VM shows each data disk in storageProfile.dataDisks with its
//     lun, managedDisk.id and createOption Attach, an empty list when it has
//     none. Deleting the scale set VM, or its scale set, releases its data
//     disks, deleting those whose deleteOption is Delete. The update takes
//     storageProfile, whose osDisk and imageReference are kept as they were
//     (renaming the OS disk fails with 409 PropertyChangeNotAllowed), and the
//     read-only properties a GET shows; the others, identity, plan and zones
//     fail with 400 as not supported, as do tags that differ from the scale
//     set's, which a scale set VM shows. It answers 200 at once, or 202 with
//     an Azure-AsyncOperation and a Location URL while in progress, the VM
//     showing Updating, as the API defines; a newer update preempts it, as
//     for a VM.
//   - Listing the VMs of a subscription takes the options the API documents
//     for it: statusOnly, true or false, which with true shows each VM's
//     instance view; a $filter of virtualMachineScaleSet/id eq '{id}', which
//     matches a VM's virtualMachineScaleSet; and $expand=instanceView, only
//     with that filter. Any other filter or value fails with 400. The VMs are
//     ordered by ID; scale set VMs are not listed.
//   - A VM extension create answers 201, and an update 200, with an
//     Azure-AsyncOperation URL under
//     Microsoft.Compute/locations/{location}/operations; a delete in progress
//     answers 202 with a Location URL as well, the same path with
//     monitor=true, which answers 200 with no body once it is done, as Azure
//     answers. The extension shows Creating while it is created, then
//     Succeeded, as Azure shows it; that an update shows Updating is
//     inferred. Its protectedSettings are recorded, not returned, as Azure
//     leaves them out. Its handler does not run, so it never ends Failed, and
//     its instance view is not served. A write under a VM that does not exist
//     fails with ParentResourceNotFound and the message Microsoft documents
//     for it; the status, 404, is inferred. A get or list under a missing VM
//     fails with 404 ResourceNotFound naming the VM, a get of a missing
//     extension with 404 ResourceNotFound naming it, and a delete of either
//     answers 204; all three are inferred. Deleting the VM, or its group,
//     deletes its extensions, as Microsoft documents deleting a parent
//     deleting its children. Its location is not checked against the VM's.
//   - A disk or snapshot change in progress answers 202 with the resource,
//     which shows Updating even while it is created, and an
//     Azure-AsyncOperation URL under
//     Microsoft.Compute/locations/{location}/DiskOperations with a Location
//     URL, the same path with monitor=true; one that finishes at once answers
//     200. Once a change succeeds its status carries the resource as
//     properties.output and the Location URL answers 200 with it, as Azure
//     answers. That a delete is polled the same way is inferred. A disk takes
//     createOption Empty, which needs diskSizeGB, Copy from a disk or
//     snapshot, or FromImage, which is recorded, not checked; a snapshot takes
//     Copy from a disk or snapshot, or CopyStart. A copy takes its source's
//     diskSizeGB, as Azure shows, and osType, hyperVGeneration and
//     supportedCapabilities, which is inferred, unless it gives them. A source
//     that does not exist or is in another location fails with 404 NotFound,
//     as Azure answers a copy from another region. Disks take the SKUs the API
//     lists and snapshots Standard_LRS, Premium_LRS and Standard_ZRS; another
//     fails with InvalidParameter, and none gives Standard_LRS, both inferred.
//     Azure gives an incremental snapshot Standard_ZRS in a region that offers
//     it; that, and which regions offer ZRS, are not modeled. The SKU's tier
//     is its first part, such as Premium for Premium_LRS. An update that
//     changes creationData fails with PropertyChangeNotAllowed, which is
//     inferred. Incremental snapshots of one disk share an
//     incrementalSnapshotFamilyId, and a CopyStart copy has its own.
//   - A CopyStart snapshot copies an incremental snapshot, in its location or
//     another, as Microsoft documents. It is incremental: leaving incremental
//     out makes it so, as Microsoft's example of the call leaves it out, and
//     false, or a full snapshot as the source, fails with InvalidParameter,
//     which is inferred. Its operation succeeds while its background copy
//     goes on: completionPercent reads 0, then 50, then 100, and
//     snapshotAccessState Pending, then Available at 100. The copy takes a
//     step on each get of the snapshot once its operation is done, unless
//     [WithSettleAfter] is negative, and on each [Server.Settle] that finds it
//     copying, so it completes two Settle calls after its operation; the
//     steps are inferred. A disk or snapshot copied from it before then fails
//     with 409 Conflict, "Source incremental snapshot {name} copy is still in
//     progress", as Azure answers a disk; for a snapshot it is inferred. A
//     second CopyStart of a snapshot of the same disk while one copies fails
//     with 409 Conflict, as Microsoft documents copying one at a time; its
//     message is inferred. That copies must follow the order the snapshots
//     were made in is not modeled. Deleting the source while it copies
//     succeeds and ends the copy with copyCompletionError CopySourceNotFound,
//     the code the API defines for it; the error message is inferred.
//   - Granting access to a snapshot (beginGetAccess) takes access Read and
//     durationInSeconds, and its operation's output is an accessSAS URL that
//     serves nothing; the snapshot shows diskState ActiveSAS until access is
//     revoked (endGetAccess), as Microsoft documents. Write access, the
//     duration running out, and what a SAS blocks are not modeled.
//   - A gallery, image definition or image version create answers 201, and an
//     update 200, with an Azure-AsyncOperation URL under
//     Microsoft.Compute/locations/{location}/capsOperations; a delete in
//     progress answers 202 with a Location URL as well, the same path with
//     monitor=true, which answers 200 with no body once it is done. A
//     gallery's identifier.uniqueName is {subscription}-{NAME}. An image
//     definition needs osType, osState and identifier, and its architecture
//     is x64 unless set; changing its osType, osState, hyperVGeneration or
//     identifier fails with 409 PropertyChangeNotAllowed, naming
//     galleryImage.properties.{name} as Microsoft documents. Deleting a
//     gallery or image definition that holds others fails with 409
//     CannotDeleteResource, with the message Microsoft documents; the code is
//     inferred.
//   - An image version's name must be Major.Minor.Patch. It takes either
//     storageProfile.source.id, a VM or another version that must exist, or a
//     managed image, recorded, not checked, or disks and snapshots in its
//     location as the sources of osDiskImage and dataDiskImages; its
//     targetRegions must include its location. Breaking these fails with 400
//     InvalidParameter and the messages Microsoft documents; the code is
//     inferred. A version is Creating until its operation is done, then
//     Succeeded, its osDiskImage showing its source's size. One whose source
//     snapshot's copy has not completed is accepted and ends Failed, its
//     operation failing with the Conflict a disk would get; with
//     $expand=ReplicationStatus each target region shows Failed with "Replication
//     failed in this region due to '{message}'.", as Microsoft documents
//     replication failures. That it is accepted rather than refused is
//     inferred. Its publishingProfile shows replicaCount 1, storageAccountType
//     Standard_LRS and excludeFromLatest false unless set, and each target
//     region regionalReplicaCount and storageAccountType from it, as Azure
//     shows them; target regions keep the names the caller sent, where Azure
//     shows display names such as West US. Replication between regions,
//     sharing, soft deletion, checking a version's source against its image
//     definition, and VMs made from a version are not modeled.
//   - An image version update (PATCH) takes tags and the publishingProfile
//     and safetyProfile properties, merging the members it gives into the
//     ones the version has, as an ARM PATCH does; storageProfile,
//     securityProfile and restore fail with 400, as the server rejects input it
//     does not model. It answers 200 with an Azure-AsyncOperation URL under
//     capsOperations while in progress, the version showing Updating, as a
//     PUT does. While safetyProfile.blockDeletionBeforeEndOfLife is true,
//     deleting the version, or its group, fails with 409 OperationNotAllowed
//     until its publishingProfile.endOfLifeDate has passed, as the API
//     describes the block; that a version with no end-of-life date stays
//     blocked, the code and the message are inferred, and its group's delete
//     fails with ResourceGroupDeletionBlocked naming it. A version that leaves
//     the property out is not blocked, whatever the api-version, where newer
//     API versions may make it true by default.
//   - [WithPolicyModify] stands for Azure Policy assignments with the modify
//     effect: before the call is handled, each PUT or PATCH of the assignment's
//     resource type has the field set to the assignment's value, as Microsoft
//     documents modify applying to the request at create or update time, so
//     the write succeeds and reads show the forced value. As Microsoft
//     documents, a field whose parent object the request leaves out is not
//     set, so a PATCH of tags alone leaves properties as they are. A tag is
//     added to or replaced in the tags the request gives, as addOrReplace
//     does, and a PATCH that gives none, whose tags would replace all the
//     resource's, gets the resource's tags with it, so the others stay. A
//     field matches keys without regard to case, the first in byte order
//     when several do, and replaces the others. Conditions, conflict effects, aliases'
//     Modifiable checks, remediation of existing resources and the append and
//     deny effects are not modeled. It is tested on gallery image versions'
//     safetyProfile.blockDeletionBeforeEndOfLife and public IP addresses'
//     tags.
//   - A scale set's VMs are numbered from 0 and never reuse a number. Raising
//     sku.capacity creates VMs, each with the network interfaces and public
//     IP addresses its profile describes; lowering it deletes the newest,
//     whatever the scaleInPolicy. Overprovisioning is not modeled. A new
//     Uniform scale set needs a sku with a name. One created without a capacity
//     starts with no VMs, as a Flexible one does in Azure; for Uniform, both
//     are inferred. A PUT to an existing one that leaves out sku keeps its
//     sku and capacity. One that gives a sku without a capacity fails, as
//     Azure answers one that changes the model, unless it repeats the create
//     of a scale set made without a capacity and nothing has changed its
//     model since: then it succeeds and changes nothing, so a retry after a
//     lost response converges. That exception is inferred from ARM PUTs being
//     idempotent. A PUT that changes the VM profile marks existing VMs
//     latestModelApplied false, and one that changes computerNamePrefix fails
//     with PropertyChangeNotAllowed. A PATCH takes sku and tags only.
//     Deleting instances that do not exist fails with InvalidParameter and
//     deletes nothing. Scale set VMs are always running.
//   - A scale set is Uniform unless its orchestrationMode is Flexible. A
//     Flexible one may leave out the scaling profile and sku, as Microsoft
//     documents and its vmss-flexible-orchestration-manual-add-vm quickstart
//     template does, and then shows no sku. One with a virtualMachineProfile
//     needs a sku with a name, as a Uniform one does, and shows the profile
//     and sku it was given, but its sku.capacity must be 0: the VMs a
//     capacity creates are not modeled, so a higher one, a PATCH of its sku,
//     adding or removing its profile, and the scale set VM API (its
//     virtualMachines, their IP configurations, and deleting instances) fail
//     with BadRequest. A Flexible scale set shows no default upgradePolicy,
//     as the REST API's Flexible examples show none. Its orchestrationMode
//     cannot change, as Microsoft documents: a PUT that changes it fails with
//     409 PropertyChangeNotAllowed naming orchestrationMode, the code,
//     status and message Compute answers for other properties that cannot
//     change, which for this one are inferred; a PUT that leaves it out keeps
//     it, which is inferred. overprovision true and a system-assigned
//     identity, which Microsoft lists as unsupported in the Flexible mode
//     without documenting the error, fail with BadRequest; the other
//     parameters it lists, such as singlePlacementGroup, are recorded, not
//     checked.
//   - A VM joins a Flexible scale set when it is created with a
//     virtualMachineScaleSet that names it, and shows it there. Of the
//     errors Microsoft documents for attaching a VM, a scale set the server
//     does not hold fails with 404 NotFound "The Virtual Machine Scale Set
//     '{id}' referenced by the Virtual Machine does not exist.", whose status
//     and code are inferred; a Uniform one with 409 OperationNotAllowed, whose
//     status is inferred; and one whose singlePlacementGroup is not false with
//     400 VmssDoesNotSupportAttachingWithSpg, with the message Microsoft
//     documents for attaching an existing VM; that a new VM gets it, and the
//     status, are inferred. A scale set in another group or location, zones
//     that do not fit its own (a regional VM joins a regional scale set, a
//     zonal one a scale set in its zone) and an availabilitySet alongside,
//     which Microsoft rules out without documenting the errors, fail with
//     BadRequest. platformFaultDomain is recorded, not checked. An update
//     that leaves out virtualMachineScaleSet keeps it, which is inferred, and
//     one that names another scale set fails with 409
//     PropertyChangeNotAllowed, as Microsoft documents; attaching an existing
//     VM and detaching one are not modeled and fail with BadRequest. A
//     Flexible scale set's sku.capacity does not count its VMs. Deleting one
//     while a VM is in it fails with BadRequest, as what Azure does with its
//     VMs is not modeled.
//   - Resource SKUs list those [WithResourceSKUs] sets, none by default, each
//     in one location, as Azure lists them. The list takes the one $filter
//     Azure supports, location eq '{location}', matching locations without
//     regard to case or spaces; any other filter fails with 400. Every SKU is
//     in the one page, with no nextLink, and includeExtendedLocations adds
//     nothing, as no SKU has extended locations. A restriction with zones is a
//     Zone restriction and one without a Location restriction, whose values
//     and restrictionInfo name the SKU's location. The SKUs a subscription is
//     offered are not checked when a VM or scale set is created.
//   - A storage account create that finishes at once answers 200, as Azure
//     Storage does, and one in progress answers 202 with an empty body and
//     only a Location URL, under Microsoft.Storage/operations, which answers
//     200 with the account once it is done. Account names are unique across
//     the server, as they are across Azure: taking one another group holds
//     fails with 409 StorageAccountInAnotherResourceGroup in the same
//     subscription and StorageAccountAlreadyTaken in another, and a name that
//     is not 3 to 24 lower-case letters and digits fails with
//     AccountNameInvalid. Setting blob or file service properties keeps the
//     ones the call leaves out, inferred from the data plane's Set Blob
//     Service Properties and Set File Service Properties ("If you omit a
//     root element, the existing settings for the service for that
//     functionality are preserved"). File service properties also merge
//     within objects, so a PUT of protocolSettings.smb.versions keeps
//     smb.multichannel and nfs, while arrays and values replace, so
//     corsRules [] clears the rules and enabled false disables a policy;
//     the merge within objects is inferred from Microsoft's
//     Update-AzStorageFileServiceProperty examples 2 to 4, whose output
//     keeps multichannel enabled after updates that leave it out. Account
//     keys are derived from the account and never change.
//     File data is not served: [Server.SetShareUsage] sets the
//     shareUsageBytes a share shows with $expand=stats. Queues show an
//     approximateMessageCount of 0. A PUT of a queue or table that exists
//     updates it and answers 200, and a DELETE answers 204 whether or not it
//     exists, which is inferred; a missing one answers 404 QueueNotFound or
//     TableNotFound, the data plane's codes, inferred for ARM. Listing
//     containers takes $include=deleted and a $filter that is a name prefix,
//     and containers, shares and queues take $maxpagesize, paging as
//     [WithPageSize] describes; containers and shares ignore the other
//     parameters, and queues and tables refuse $filter and $expand.
//   - Deleting a blob container through ARM or the Blob service, while the
//     blob service's containerDeleteRetentionPolicy is enabled, keeps it with
//     its blobs as deleted for that many days (7 when days is not set, which
//     is inferred). Deleted containers are listed, with deleted, deletedTime,
//     remainingRetentionDays and version, but not restored. Deleting a
//     storage account, or its group, deletes its containers and blobs,
//     deleted ones included.
//   - A create of a file share with $expand=snapshots snapshots the share,
//     which must exist (404 ShareNotFound otherwise, inferred), and answers
//     201 with the snapshot and its snapshotTime; the status, and showing
//     snapshotTime there, are inferred, as the spec documents snapshotTime
//     only for a list. The snapshot keeps the share's properties as they
//     were, with the body's metadata in place of the share's, as Microsoft
//     documents for share snapshots; other properties answer 400. It also
//     keeps the share's usage, which $expand=stats shows on it, which is
//     inferred, as Microsoft documents snapshots as incremental and says
//     nothing of their shareUsageBytes. A share holds up to 200 snapshots
//     (409 ShareSnapshotCountExceeded, the Files code, inferred for ARM).
//     Snapshot times have Azure's 100ns resolution, written with 7
//     fractional digits as Microsoft's examples show
//     (2024-12-09T17:44:51.0000000Z), and are unique per share: a snapshot
//     taken at or before the last one's time is given that time plus 100ns,
//     which is inferred. A GET with x-ms-snapshot answers that snapshot, or
//     404 ShareSnapshotNotFound (the Files code, inferred); an x-ms-snapshot
//     finer than 100ns answers 400 InvalidHeaderValue, also inferred. A list
//     with $expand=snapshots shows each snapshot as an item of its own,
//     with the share's ID and name and its snapshotTime, after the share, as
//     the spec's example does; a plain list leaves them out. Lists also take
//     $expand=deleted, comma-separated with snapshots, and a $filter that is
//     a name prefix, as documented; other $expand values, on a list, a GET
//     (which takes stats) or a create, answer 400. [Server.SnapshotShare]
//     takes a snapshot at a given time.
//   - A DELETE of a share deletes its snapshots too unless $include is none,
//     as Azure documents for ARM, where it fails with 409 ShareHasSnapshots
//     while the share has any (the Files code and message, inferred for ARM);
//     leases are not modeled, so leased-snapshots deletes as snapshots does,
//     and other values answer 400. A DELETE with x-ms-snapshot deletes that
//     snapshot only, and answers 204 when there is none, as for a missing
//     share (inferred). A new storage account's file service has
//     shareDeleteRetentionPolicy enabled for 7 days, as Microsoft documents
//     ("New storage accounts have soft delete enabled by default", and "Soft
//     delete for Azure file shares is now on by default for new storage
//     accounts", which tells anyone who automates creating accounts and
//     deleting shares to disable it explicitly); setting the file service's
//     properties without the policy keeps it. While the policy is enabled,
//     deleting a share keeps it, with its snapshots, as deleted for that many
//     days (7 when days is not set, Microsoft's documented default); one
//     deleted while the policy was off is gone. A share is kept for the days
//     set when it was deleted, and one deleted before the policy was turned
//     off can still be restored, as Microsoft documents ("Shares deleted
//     before the retention period update expire based on the retention period
//     that was configured when that data was deleted", "If you disable soft
//     delete, any file shares deleted before disabling soft delete can still
//     be undeleted"). A list with $expand=deleted shows each with deleted,
//     deletedTime, remainingRetentionDays and version, and an ID of the
//     share's ID, an underscore and the version, as the spec's example does;
//     its snapshots are not listed, which is inferred. A share can be created
//     under the name of a deleted one (inferred). Restore takes the deleted
//     share back, snapshots included, as Microsoft documents; it fails with
//     409 ShareAlreadyExists while a share has its name and 404 ShareNotFound
//     for a version that is not kept (both inferred), and restoring under
//     another name answers 400 as not supported. [Server.SoftDeleteShare]
//     deletes a share as if at a given time, kept for a given number of days.
//     Snapshots do not protect their account, as Microsoft documents ("Share
//     snapshots don't prevent accidental deletion of a file share or storage
//     account"), nor do soft-deleted shares, which is inferred, as for
//     containers; deleting the account or its group deletes both.
//   - A legal hold takes 1 or more tags of 3 to 23 letters and digits,
//     lower-cased as Azure does, so tags that differ only in case count
//     once, and a container holds at most 10, as Microsoft documents; the
//     errors for no tags or an 11th (400 InvalidParameter) are inferred, and
//     clearing a tag the container does not have answers 200, also
//     inferred. An immutability policy is default, takes 1 to 146,000 days
//     and is Unlocked until locked with its current ETag in If-Match (not
//     *); locking a locked policy answers it unchanged, which is inferred. A
//     GET answers it with its ETag, 412 for a stale If-Match, or 404
//     ResourceNotFound when there is none, which is inferred: Azure's spec
//     lists only 200 and a default error, so a caller should prefer the
//     container's hasImmutabilityPolicy. Changing a locked policy and
//     allowProtectedAppendWritesAll, on a policy or a legal hold, fail with
//     400 as not supported, and deleting or extending a policy is not served
//     (404). Legal holds on a container with version-level immutability,
//     its own or its account's, fail with 400 as not supported, since
//     Microsoft documents only time-based policies at that scope. While a
//     container has
//     a legal hold, its blobs can be created but not overwritten, snapshotted
//     or deleted (409 BlobImmutableDueToLegalHold). A policy blocks deletes
//     of a blob for its days since the blob was created, and overwrites and
//     snapshots for as long as the policy exists, even once those days are
//     over (409 BlobImmutableDueToPolicy), as Microsoft documents
//     container-level WORM. A container holds a blob when it has one that is
//     current, soft-deleted, a version or a snapshot; that soft-deleted
//     blobs count and uncommitted blocks alone do not is inferred, and
//     [Server.Blobs] leaves uncommitted blocks out too. Deleting a container
//     that has a legal hold always fails, even empty, until the hold is
//     cleared: the container-level WORM table says "Container deletion fails
//     if a container-level WORM policy is in effect" for a legal hold, while
//     its Deletion section says the container must be empty, so failing
//     closed is inferred. One with a policy fails through ARM while it holds
//     a blob, and always through the Blob service, as Microsoft documents,
//     with 409 ContainerHasLegalHold,
//     ContainerImmutabilityPolicyLocked or, for an unlocked policy,
//     BlobImmutableDueToPolicy; those codes are the Blob service's and are
//     inferred for ARM. Deleting a storage account that has a container with
//     a locked policy or a legal hold fails with 409
//     AccountProtectedFromDeletion, "{account} is protected from
//     deletion.The container(s) {names} have a locked immutability policy.",
//     as Azure answers; the status, and the message for a legal hold, are
//     inferred. A legal hold protects the account even on an empty
//     container, as Microsoft's data protection overview says ("While a
//     legal hold or a locked time-based retention policy is in effect at
//     container scope, the storage account is also protected from
//     deletion"), though its container-level WORM table adds "at least one
//     blob" and its note says "Unlocked policies don't provide delete
//     protection. This applies to both: Containers protected by an active,
//     unlocked time-based retention policy and/or legal hold (Scenario 1)";
//     failing closed is inferred. Soft-deleted containers do not
//     protect their account, which is inferred from the container soft
//     delete page: "Container soft delete doesn't protect against the
//     deletion of a storage account, but only against the deletion of
//     containers in that account." Deleting its group fails with
//     ResourceGroupDeletionBlocked with that error as the account's detail,
//     and leaves the account whole:
//     its containers, shares, queues, tables and services. A container with
//     version-level immutability (immutableStorageWithVersioning on it or
//     its account) can be deleted only through ARM, once it holds no blob,
//     and never through the Blob service, with 409
//     ContainerImmutableStorageWithVersioningEnabled, the code Azure answers
//     the Blob service with, and "The storage account {account} container
//     {container} is protected from deletion due to
//     ImmutableStorageWithVersioning.", the message Azure shows (Microsoft
//     Q&A 5656033 and 1300488); the code for ARM, and using that message for
//     the Blob service, are inferred. An account cannot be deleted while it has a container with
//     version-level immutability, or has it enabled itself and any container
//     at all (409 AccountProtectedFromDeletion, "{account} is protected from
//     deletion.The container(s) {names} have version-level immutability and
//     must be deleted first."), as Microsoft documents; the message is
//     inferred. An account with version-level immutability and no container
//     can be deleted: the version-level WORM page says "Once an account or
//     container is enabled for an immutable policy, it can't be deleted
//     until it's empty" and its table "Storage account deletion fails if
//     there is at least one container with version-level immutable storage
//     enabled, or if it's enabled for the account"; reading the second as
//     needing a container is inferred, as the setting cannot be turned off
//     and failing closed would leave the account undeletable. An account takes version-level immutability only when it is
//     created, and keeps it: an update that leaves it out keeps it, and one
//     that enables or disables it fails with 400 PropertyIsImmutable, which
//     is inferred. It turns on blob versioning, as the portal does. A
//     container takes it only when created, and only while the account has
//     versioning on, as Microsoft documents; migrating an existing one is not
//     served. Versioning cannot be turned off while the account or any of
//     its containers has version-level immutability, as Microsoft
//     documents; that a soft-deleted container's counts is inferred. Both
//     fail with 400 InvalidRequestPropertyValue, which is inferred; turning
//     versioning off answers "Conflicting feature 'VersionLevelWorm' is
//     enabled. Please disable it and retry.", the message Azure shows
//     (Microsoft Q&A 5656033).
//     Version-level immutability policies are not modeled: a non-empty
//     default policy in an account's immutableStorageWithVersioning (an
//     empty or null one is no policy and is not echoed), and an immutability
//     policy on a container with version-level immutability, its own or its
//     account's, fail with 400. An update whose immutableStorageWithVersioning
//     has no enabled leaves the setting as it was. Version-level
//     immutability with a hierarchical namespace fails with 400, whether the
//     account asks for both, an update turns on isHnsEnabled for an account
//     that has it or has a container with it, soft-deleted ones included,
//     or a container asks for it on an account with isHnsEnabled;
//     hierarchical namespaces are otherwise not modeled. ARM container gets
//     and lists, Get Container Properties and List Containers report
//     version-level immutability, the container's or its account's; that
//     ARM shows the account's on the container is inferred.
//     Blob-level immutability policies
//     and legal holds are not supported: Put Blob with
//     x-ms-immutability-policy-until-date, x-ms-immutability-policy-mode or
//     x-ms-legal-hold fails with 400 BadRequest.
//   - The Blob service takes the account from a host name such as
//     {account}.blob.core.windows.net or {account}.privatelink.blob.*, or
//     else from the first path segment,
//     as the storage emulator does, so an azblob client made with
//     {URL}/{account} for the URL [Server.Blob] is served at reaches it. Each
//     call needs a bearer token, which is not checked, or Shared Key, whose
//     signature is not checked and which an account with
//     allowSharedKeyAccess false refuses with 403
//     KeyBasedAuthenticationNotPermitted; one with neither fails with 401
//     NoAuthenticationInformation, and shared access signatures with 400. A
//     call to an account that does not exist fails with 404
//     ResourceNotFound, where Azure's host name would not resolve. An account
//     whose publicNetworkAccess is Disabled, or whose networkAcls deny by
//     default, refuses calls with 403 AuthorizationFailure unless an IP rule
//     allows the caller's address; virtual network rules and bypass are not
//     modeled. Errors are XML with the code in x-ms-error-code, and HEAD
//     errors carry only the header. Account names are matched in any case
//     and faults and the policy see them in lower case. Container names are
//     3 to 63 lower-case letters, digits and hyphens, through ARM as through
//     the Blob service, or $root or $web, which can be created as Azure
//     allows; $logs, which Azure makes itself for analytics logging, is
//     refused like any invalid name. The Blob service finds a container only
//     by its exact name and answers a differently cased one 404
//     ContainerNotFound, where Azure may answer otherwise. Addressing a blob
//     in the root container without $root in the path is not supported, and
//     answers 400 once the call is authenticated and its account found. A
//     blob name in $root cannot hold "/", as Microsoft documents (400
//     InvalidResourceName, inferred).
//   - Blobs keep their size, MD5, HTTP properties and metadata, not their
//     data, up to 16 MiB a call, and Get Blob is not served. Metadata names
//     are lower-cased. Put Blob takes block blobs only and checks Content-MD5,
//     If-Match and If-None-Match. With isVersioningEnabled, each write gets a
//     version ID and keeps the version it replaces, Snapshot Blob makes a new
//     version and answers x-ms-version-id, and deleting the blob keeps its
//     current version as a previous one. A blob written while versioning was
//     on keeps that version on its next overwrite or delete after versioning
//     is turned off, as Microsoft documents. Otherwise, with
//     deleteRetentionPolicy enabled, an overwrite keeps the blob as a
//     soft-deleted snapshot and a delete soft-deletes it, as Microsoft
//     documents. With it enabled, deleting a previous version or snapshot
//     soft-deletes it, whether or not versioning is on. Soft-deleted entries
//     are dropped after the policy's days. Put Block on a soft-deleted blob
//     starts a new one, keeping the soft-deleted one as a soft-deleted
//     snapshot, and block IDs of one blob must have one length (400
//     InvalidBlobOrBlock). Deleting a blob with snapshots needs
//     x-ms-delete-snapshots (409 SnapshotsPresent), and
//     x-ms-delete-snapshots: only with none deletes nothing and answers 202.
//     Expired soft-deleted containers are purged on any call that reaches
//     their account.
//     Permanent deletion, deleting the current version by its version ID,
//     undelete, leases, tags, tiers, copies, page and append blobs are not
//     supported.
//   - List Blobs takes prefix, delimiter, startFrom, maxresults (up to 5,000)
//     and marker, and include values snapshots, versions, deleted,
//     deletedwithversions, uncommittedblobs and metadata; copy, tags,
//     immutabilitypolicy and legalhold are accepted and add nothing, as blobs
//     have none. It lists names in byte order, each name's snapshots oldest
//     first, then its versions oldest first, then the blob. A name with
//     versions but no current version lists, with deletedwithversions, its
//     newest version with Deleted and HasVersionsOnly, which is inferred.
//     Markers are positions, so a listing survives deletes between pages.
//     List Containers takes prefix, maxresults, marker and include values
//     deleted, metadata and system.
//   - A private endpoint takes one private link service connection, to a
//     resource the server holds, or the write fails with 400
//     InvalidResourceReference, the code ARM answers for a reference that does
//     not resolve, inferred here. The target must be of a type that offers
//     Private Link among those the server holds (storage accounts, Cognitive
//     Services accounts, search services, key vaults and Machine Learning
//     workspaces), or the write fails with 400 InvalidPrivateLinkServiceIdType,
//     the code Azure answers, naming those types; and the connection must
//     name one group ID the type offers, such as file for a storage account,
//     or it fails with 400 PrivateEndpointBadRequest, whose message is
//     inferred. Group IDs match without regard to case. An update that keeps
//     the connection is not checked again, so an endpoint whose target is gone
//     can still be updated; its connection then shows Disconnected, whose
//     description is inferred. A new endpoint gets a network interface with
//     an address in its subnet, named customNetworkInterfaceName or
//     {endpoint}.nic.{guid}, without the endpoint's tags, as Azure makes it.
//     The interface shows the endpoint as its privateEndpoint and takes tag
//     updates, but deleting it alone fails with 400 NicInUse naming the
//     endpoint, a VM cannot attach it (NicInUse), and a PUT of it fails with
//     400 as not supported; the code for its delete is inferred from how
//     Azure refuses to delete an interface a VM uses. Deleting the endpoint,
//     or its group, deletes the interface. An automatic connection
//     (privateLinkServiceConnections) is Approved and a manual one Pending.
//     Private DNS zone groups are not served (404), and customDnsConfigs is
//     empty. [Server.PrivateEndpoints] reports each endpoint's interface,
//     address, target and connection status.
//   - Marketplace images are the ones [Server.PutImage] gives, none by
//     default, each in one location. A get of a version, or a list under a
//     publisher, offer or SKU, that the server does not hold fails with 404
//     NotFound "Artifact: VMImage was not found.", as Azure answers; so does a
//     get of the version latest, which Azure resolves in a VM's image
//     reference, which is inferred. A location with no images lists no
//     publishers, which is inferred. Names match without regard to case. A
//     SKU's versions are ordered by version, comparing numeric parts as
//     numbers, which is inferred; the list takes $top and an $orderby of name,
//     name asc or name desc, so $top=1 with name desc names the newest, and
//     fails with 400 on another $orderby, $filter or $expand. A version shows
//     its plan, if it has one, osDiskImage (Linux and 30 GB unless set),
//     hyperVGeneration (V1 unless set), architecture (x64 unless set), its
//     features, imageDeprecationStatus Active and dataDiskImages, with IDs
//     capitalized as Azure writes them; the defaults are inferred. Listing
//     versions with properties, edge zones, Marketplace agreements, and
//     checking a VM's image reference or plan against the images are not
//     modeled.
//   - Validating and making a move (validateMoveResources and moveResources)
//     check the request at once, as ARM does: a target group that does not
//     exist fails with 400 ResourceGroupNotFound, as Azure answers; a child
//     resource with 400 ResourceNotTopLevel, the code Azure answers, whose
//     message is inferred; a resource ID outside the source group, a target
//     that is not a group ID, the source group itself or a type the server
//     does not move fail with 400. The server moves managed disks, snapshots,
//     public IP addresses and storage accounts. A move finishes at once with
//     204, or with [WithSettleAfter] answers 202 with a Location URL under
//     operationresults, as Azure does; validating changes nothing and holds
//     neither group, so a validation whose source or target group is gone, or
//     being deleted, when it completes ends in 400 ResourceGroupNotFound or
//     409 ResourceGroupBeingDeleted; all three are inferred. Its operation
//     fails with 409 ResourceMoveProviderValidationFailed, as Azure
//     answers, whose details are MoveResourcesNotFound for resources that are
//     not in the source group, Conflict for a name the target group holds
//     (inferred), or MissingMoveDependentResources for each type whose
//     dependents neither move with it nor are in the target group, naming
//     their IDs, as Azure reports them. A resource's dependents are those it
//     uses and those that use it, in turn: a disk's VM, a VM's interfaces and
//     disks, an interface's VM, private endpoint, security group, public IP
//     addresses, load balancers and virtual network, a public IP address's
//     user, a virtual network's interfaces, NAT gateway and security groups;
//     which resources Azure requires is inferred from Microsoft's move
//     guidance. While a move runs it holds both groups: a write, delete,
//     group delete or other move in either fails with 409 ResourcesBeingMoved
//     and the message Azure answers. A moved resource keeps its properties
//     and what it holds, such as a storage account's shares and containers,
//     under its new ID, and references to it from the server's other
//     resources follow it: in their bodies, such as a private endpoint's
//     connection, in scale set VMs' data disks, in Cost Management exports'
//     destinations and in groups' managedBy. That is inferred: Microsoft warns
//     that such references may need to be set again. Data plane definitions,
//     such as a search data source's connection string or an ingestion job,
//     keep what they were given. IDs are compared segment by segment, so
//     group names in any script move. A group of another subscription the
//     server holds can be the target.
//   - The caller's effective permissions (Microsoft.Authorization/permissions)
//     answer the entries [WithPermissions] sets, one for each role assignment,
//     or else one made from [WithPolicy]'s grants: those under the blob data
//     actions' prefix, Microsoft.Storage/storageAccounts/blobServices/containers/blobs/,
//     or that cover a blob data action the server checks, among its
//     dataActions, and those not under that prefix among its actions, so *
//     and Microsoft.Storage/* are in both; without a policy,
//     one entry whose actions and dataActions are *, as the server allows
//     everything. notActions and notDataActions are empty unless set, and the
//     2022-04-01 API's entries have no condition. The answer is the same at
//     every scope; a group scope must be a group the server holds, and a
//     resource scope's resource is not checked. A caller without
//     Microsoft.Authorization/permissions/read fails with 403
//     AuthorizationFailed. Azure documents no answer for a caller with no role
//     assignment at the scope, so the server models none.
//   - Tags at a group's or a located resource's scope
//     (Microsoft.Resources/tags/default) answer its tags, or 404
//     ResourceNotFound or ResourceGroupNotFound when it does not exist;
//     writing them at a scope is not served.
//   - A NetApp change in progress answers with an Azure-AsyncOperation URL
//     under Microsoft.NetApp/locations/{location}/operationResults, whose
//     status reads as the state the resource shows, such as Creating or
//     Deleting, until it succeeds; a delete also answers a Location URL, the
//     same path with operationResultResponseType=Location, which answers 200
//     with no body once it is done. NetApp names a pool account/pool and a
//     volume account/pool/volume. A new pool shows a poolId, and a new volume
//     a fileSystemId and a mount target with an address in its subnetId, once
//     created. A pool needs serviceLevel and size, and a volume
//     creationToken, subnetId and usageThreshold; their values are not
//     checked. Deleting an account or pool that holds pools or volumes fails
//     with 409 CannotDeleteResource, as Azure refuses it; the code is
//     inferred. An update's status, Updating, is inferred too. Accounts,
//     pools, volumes and snapshots report systemData as Managed Lustre file
//     systems do, its lastModifiedAt moved by each write that takes effect.
//     A snapshot, named account/pool/volume/snapshot, shows created, its
//     creation time, and a snapshotId. The API gives it no tags, so a create
//     that sends any, even an empty object, fails with 400, as the server
//     rejects input it does not model. Creating an existing snapshot answers
//     201 at once and changes nothing, which is inferred. A volume holds up
//     to 255 snapshots, as Microsoft documents; a create past that fails
//     with 409 SnapshotLimitReached, whose status, code and message are
//     inferred. Deleting a volume deletes its snapshots, with or without
//     forceDelete, as Microsoft documents; the rest forceDelete cleans up is
//     not modeled. A snapshot create in progress when its volume's delete
//     begins finishes first, which is inferred. Snapshots are listed among
//     their group's resources, which is inferred. Snapshot updates and
//     restores are not served. [Server.SnapshotVolume] adds a snapshot
//     directly.
//   - A NetApp account's backup vaults, backup policies, snapshot policies and
//     volume groups, and a pool's caches, report systemData as volumes do.
//     NetApp names a volume group by its own name, and the others after the
//     resources that hold them, such as account/vault, as the API's examples
//     show. Their creates are long-running like other NetApp writes, except a
//     snapshot policy's, which answers 201, or 200 for an update, at once, as
//     the client expects. A volume group answers 201 for an update too, as the
//     client accepts only 201, which is inferred. A get or list of any NetApp
//     resource under a parent that does not exist fails with 404
//     ResourceNotFound naming the topmost missing one, as one under a missing
//     virtual network does, which is inferred; a list under one with none
//     lists none. Deleting an account that holds any of them, or a pool that
//     holds a cache, fails with 409 CannotDeleteResource, as an account with
//     pools does; that Azure refuses it is inferred. Deleting a backup vault
//     that holds backups fails the same way, as Microsoft documents a vault
//     must be emptied first; the status and code are inferred. Deleting a
//     backup vault or snapshot policy that a volume's dataProtection names, or
//     a volume group that holds volumes, fails the same way, as Microsoft
//     documents each must be unassigned or emptied first; deleting a backup
//     policy a volume names fails too, which is inferred. The status, code and
//     message of all three are inferred. A backup policy shows a
//     backupPolicyId and volumesAssigned, the volumes that name it;
//     volumeBackups is not shown. A volume group's groupMetaData shows
//     volumesCount, the volumes it holds. A volume group that lists volumes
//     fails with 400, as creating volumes with their group is not modeled, and
//     one that sends tags does too, as the API gives it none.
//     [Server.AddVolumeGroup] puts existing volumes in a group, which then
//     lists them and each shows its volumeGroupName. A cache needs
//     cacheSubnetResourceId, encryptionKeySource, filePath,
//     originClusterInformation, peeringSubnetResourceId and size, as the API
//     requires, and a new one shows a mount target with an address in its
//     cache subnet; its cacheState, cluster peering, write-back and the calls
//     beyond create, get, list and delete are not modeled. Backups are not
//     created through the API; [Server.AddBackup] adds one to a vault, showing
//     backupId, creationDate, completionDate and volumeResourceId, and it
//     outlives its volume, as Microsoft documents. A backups list's $filter, a
//     volume's resource ID compared without regard to case, lists that
//     volume's backups, as the API's description of $filter says; that Azure
//     filters on it is inferred. A volumeResourceId parameter does the same:
//     Microsoft's .NET client sends the filter as that parameter, as its code
//     notes the service expects. Anything but a NetApp volume's ID, either one
//     given twice, or the two naming different volumes fails with 400. Which
//     backup may be deleted is not checked. [Server.AddBackupVault],
//     [Server.AddBackupPolicy], [Server.AddSnapshotPolicy] and
//     [Server.AddCache] add the others directly.
//   - A Managed Lustre change in progress answers with an
//     Azure-AsyncOperation URL under
//     Microsoft.StorageCache/locations/{location}/ascOperations; a delete
//     also answers a Location URL, the same path with monitor=true, which
//     answers 200 with no body once it is done. A new file system takes an
//     address in its filesystemSubnet, which its clientInfo shows as
//     mgsAddress, with a mount command, once created; until then they are
//     empty and its health is Transitioning. Its throughput is its capacity
//     times the MB/s per TiB its SKU names, such as 250 for
//     AMLFS-Durable-Premium-250. Its systemData takes its times from the
//     server's clock and names whoever calls as the one application
//     00000000-0000-0000-0000-000000000000, as the server does not read
//     the caller's token.
//     An update answers 200 and shows Updating, where Azure answers 201 and
//     shows Creating. A subnet check answers 200 for any subnet, unless
//     [Server.FailSubnetCheck] fails it: then it answers 400 with the error
//     the API defines for it, {"filesystemSubnet": {"status": "Invalid",
//     "message": ...}}, and no x-ms-error-code header.
//   - A Cognitive Services account change in progress answers with an
//     Azure-AsyncOperation URL under
//     Microsoft.CognitiveServices/locations/{location}/operationResults, whose
//     status reads as the state the account shows, such as Creating, until it
//     succeeds. An account with a customSubDomainName has the endpoint
//     https://{subdomain}.cognitiveservices.azure.com/ and one without it the
//     region's. Deleting an account answers 200 at once and keeps it, without
//     its deployments, as a deleted account, as does deleting its group. Its
//     subdomain stays taken until a purge: an account that asks for a
//     subdomain another account holds, deleted or not, fails with 409
//     CustomDomainInUse. Azure also refuses an account named as a deleted one
//     in the same group; the server does not. A purge in progress answers
//     202 with an Azure-AsyncOperation URL there and a Location URL, the same
//     path with operationResultResponseType=Location, which answers 200 with
//     no body once it is done; that its status reads Deleting while it runs
//     is inferred. Account keys are derived from the account and never
//     change. A deployment needs sku.name and properties.model's name and
//     format.
//   - Cognitive Services deployments and search services have no operation
//     to poll: a create or update answers 201 or 200 with no polling header,
//     and the SDK reads the resource until its provisioningState ends, so
//     [fault.ModeFailOperation] fails their writes as [fault.ModeReject]
//     does. A deployment being created shows Accepted. A search service shows
//     provisioningState and status provisioning, then succeeded and running
//     (or failed and error), in lower case as Search writes them, and the endpoint
//     https://{name}.search.windows.net. Deleting a deployment or a search
//     service answers 200 at once. Search service names are not unique across
//     the server, where Azure makes them unique across Azure. Admin keys are
//     derived from the service and never change.
//   - Key vaults are body-polled too: a create or update answers 200, as Key
//     Vault does, and the vault shows RegisteringDns until it is done, and
//     the URI https://{name}.vault.azure.net/. A vault needs tenantId and
//     sku.name. Vault names are not unique across the server, where Azure
//     makes them unique across Azure, and deleting a vault's group deletes
//     it outright, where Azure keeps a deleted vault until it is purged.
//   - An Application Insights component create or update finishes at once
//     and answers 200, whatever [WithSettleAfter] says, as Application
//     Insights answers. The component's type, and the namespace in its ID,
//     are in lower case, as Application Insights writes them. It needs kind
//     and Application_Type, and its instrumentation key and connection string
//     are derived from it and never change. Its WorkspaceResourceId is
//     echoed as sent, not checked, with IngestionMode LogAnalytics unless
//     set, as the API's example shows. A component created without one is
//     linked to a workspace made for it, as Microsoft documents: the
//     workspace DefaultWorkspace-{subscription}-{code} in the group
//     DefaultResourceGroup-{code}, in the component's location, where {code}
//     is the location's Log Analytics region code, the names the Azure CLI
//     uses; that Application Insights makes them, where, and the code for a
//     location without one, the location itself, are inferred. Later
//     components reuse them, an update that leaves out the link keeps it, and
//     they stay when the component's group is deleted.
//   - A Log Analytics workspace create answers 201 and an update 200 with an
//     Azure-AsyncOperation URL under
//     Microsoft.OperationalInsights/locations/{location}/operationstatuses,
//     and a delete 200, or 202 with a Location URL under the workspace's
//     operationresults, as Azure answers; a missing one answers 204. A
//     workspace shows a customerId, and 30 days of retention unless set, as
//     Microsoft documents, and the PerGB2018 SKU unless set, which is
//     inferred. Deleting it, or its group, keeps it as deleted for 14 days
//     unless force=true, as Microsoft documents; a forced delete of a deleted
//     one answers 204 and leaves it deleted, as Microsoft documents it must
//     be recovered first. A create with its group, name and location
//     recovers it, showing Restoring while in progress and keeping its
//     customerId and the properties the create leaves out, as Microsoft
//     documents. A create in another location while it is deleted fails with
//     409 Conflict, which is inferred.
//   - A Cognitive Services deployment records modelProviderData (industry,
//     organizationName and countryCode), which clients send for partner
//     models; its values are not checked, and a partner model without it is
//     not failed.
//   - A Machine Learning workspace change in progress answers 202 with no
//     body and an Azure-AsyncOperation URL under
//     Microsoft.MachineLearningServices/locations/{location}/workspaceOperationsStatus,
//     and a Location URL, the same path with type=location, which answers 200
//     once it is done; a create that finishes at once answers 200. The
//     workspace shows a workspaceId and, with a system-assigned identity, a
//     principalId. The storage account, key vault and Application Insights
//     component it names are recorded, not checked. Deleting a workspace
//     deletes it outright, with or without forceToPurge, where Azure keeps a
//     workspace deleted without it as soft-deleted.
//   - A role assignment's create answers 201, and one that puts it again with
//     the same principal and role answers 200, as the 2022-04-01 API
//     documents. Changing either fails with 400
//     RoleAssignmentUpdateNotPermitted, and assigning a role a principal holds
//     at the scope under another name fails with 409 RoleAssignmentExists.
//     A delete answers 200 with the assignment, or 204 when there is none.
//     Principals and role definitions are not checked, so a principal Azure
//     has not replicated yet never fails with PrincipalNotFound, and names
//     need not be GUIDs or unique across scopes. Deleting the group deletes
//     the assignments at its scope.
//   - The Search data plane takes the service from a host name such as
//     {service}.search.windows.net, or else from the first path segment, and
//     addresses an index, data source or indexer as indexes/{name} or, as
//     the REST API also accepts, indexes('{name}'). Services in different
//     groups may share a name; the one whose ID sorts first is served. Each
//     call needs an api-version, which may be any value, and one of the
//     service's admin keys in api-key: a missing or wrong key fails with 403,
//     as Search answers a wrong one, and a Microsoft Entra ID token with 400
//     as not supported. Query keys are not modeled. Errors are
//     {"error": {"code", "message"}} with an empty code, as Search writes
//     most of them; the messages other than those for a missing api-version,
//     a concurrent indexer run, an unknown document property and a failed
//     precondition are inferred. A create answers 201 and an update 200 with
//     the definition, its @odata.etag and an ETag header, or 204 with Prefer:
//     return=minimal, and If-Match and If-None-Match apply to writes and
//     deletes. A get or delete of something that does not exist answers 404,
//     as Search does. Names follow Microsoft's naming rules: up to 128
//     characters, an index's lower-case letters, digits and dashes, and a
//     data source's or indexer's also upper-case letters and underscores.
//     Definitions keep the JSON the caller sent, @odata annotations aside,
//     and members Search does not define fail with 400. Deleting a search
//     service, or its group, deletes what its data plane holds.
//   - An index needs one key field, of type Edm.String, and each field a name
//     and a type; an update may add fields but not remove one or change its
//     type or which is the key, which fails with 400 (inferred). Deleting an
//     index deletes its documents. Index Documents takes upload, merge,
//     mergeOrUpload and delete actions, up to 1,000 a batch, and answers each
//     action's statusCode (201 for a new document, 200 otherwise, 404 for a
//     merge of a missing one), with 207 when one fails, as Microsoft
//     documents; values are not checked against their fields' types. Search
//     Documents (GET) takes a search of * or none, $select, $top (50 unless
//     set), $skip and $count, and lists the documents in key order, each with
//     an @search.score of 1 and without fields that are not retrievable;
//     other parameters, full-text search included, fail with 400.
//   - A data source needs a type the API lists, credentials.connectionString
//     and container.name. It shows its connection string as null, and an
//     update that sends <unchanged> or <redacted> keeps it, as Microsoft
//     documents. An indexer needs dataSourceName and targetIndexName, which
//     must exist (400, inferred); skillsets are not modeled, so one that names
//     a skillset fails with 400. An indexer runs when it is created, unless
//     disabled, and when run, which answers 202, as Microsoft documents; a run
//     while another is in progress fails with 409. Indexers read nothing and
//     index nothing: a run processes no items and leaves the index's
//     documents as they were. A run is inProgress until the reads of the
//     indexer's status [WithSettleAfter] sets, or [Server.Settle], then
//     success. The status shows the indexer running, its last result and up
//     to 50 executions, newest first, and a Standard service's limits, which
//     are inferred. Schedules, resets, change tracking and listing are not
//     served.
//   - The Azure OpenAI data plane takes the account's custom subdomain from a
//     host name such as {subdomain}.openai.azure.com, or else from the first
//     path segment, and serves accounts of kind OpenAI or AIServices; other
//     accounts, and calls without an api-version, answer 404 Resource not
//     found, which for a missing api-version is inferred. Each call needs one
//     of the account's keys in api-key: a missing or wrong one fails with 401
//     and the message Azure OpenAI answers, and a Microsoft Entra ID token
//     with 400 as not supported. Azure retired On Your Data, which ingestion
//     jobs feed, on 2026-10-14; the server models the 2024-05-01-preview
//     [ingestion jobs] API as Microsoft documented it before then, not what
//     Azure answers since.
//   - An ingestion job needs kind SystemCompute, with searchServiceConnection
//     and datasource, or UserCompute, with workspaceId, compute, target and
//     datasource. A completionAction other than cleanUpTempAssets or
//     keepAllAssets, an unknown member or a missing one fails with 400 and
//     invalidPayload, the code the REST API's specification defines for a
//     request it cannot take; the messages are inferred. A create answers 200
//     with the job as sent and an operation-location URL naming the run it
//     starts, as the specification's example shows. The job carries no status:
//     its runs show their jobId, runId and status, running and then succeeded
//     or failed, empty warnings, and, when failed, an error with a message and
//     empty innerErrors. Their progress is not shown. A run is running until
//     the reads of it, or of its job's runs, [WithSettleAfter] sets, or
//     [Server.Settle]. A create with the ID of an existing job replaces it and
//     its runs, which is inferred. A get of a job or run that does not exist
//     answers 404 notFound, a code the specification defines; the message is
//     inferred. Listing jobs is not served.
//   - A SystemCompute run checks its connections when it starts if its
//     searchServiceConnection is EndpointWithKey, naming a search service the
//     server holds as the Search data plane takes one from a URL, and its
//     datasource is Storage with a ConnectionString connection: the key must
//     be one of the service's admin keys, the connection string's AccountName
//     a storage account the server holds and its AccountKey one of that
//     account's keys, and containerName a container in that account. A
//     connection that fails a check fails the run at once and makes nothing,
//     with the message the service it names answers, which is inferred;
//     Microsoft's [On Your Data] troubleshooting lists the storage one for a
//     failed ingestion job. A run that passes makes, in the search service, the
//     index {jobId}-index, the data source {jobId}-datasource and the indexer
//     {jobId}-indexer, the assets Microsoft documents an ingestion makes, and
//     starts the indexer. When the run ends, so does the indexer's execution,
//     and the indexer is deleted unless the job has a
//     dataRefreshIntervalInHours, as Microsoft documents, or completionAction
//     keepAllAssets, which is inferred from that action's description ("Will
//     not clean up any of the intermediate assets"). The index and data source
//     stay either way, as documented. The index's fields (id, content, title,
//     filepath and url), the data source's type azureblob and the indexer's
//     schedule, an interval of the job's refresh hours, are inferred. An index
//     that already exists is kept as it is. No skillset is made and nothing
//     is indexed. The checks and assets apply only to such jobs. Any other
//     job, such as one whose search connection names a service the server
//     does not hold or uses a managed identity, is recorded, not checked or
//     read: its runs succeed and make nothing, and it is neither failed nor
//     refused.
//   - Every namespace is Registered in every subscription unless
//     [WithUnregisteredProviders] names it; Azure registers only some by
//     default, such as Microsoft.Resources and Microsoft.CostManagement but
//     not Microsoft.CostManagementExports, as Microsoft documents. A call to a
//     namespace that is NotRegistered fails with 409
//     MissingSubscriptionRegistration, as Azure answers. Registering answers
//     200 with the provider Registering and no operation to poll, as Azure
//     answers; it is Registered after the reads [WithSettleAfter] sets, which
//     are gets of the provider and export writes it turns away, or on
//     [Server.Settle], and at once by default. A namespace being registered
//     takes calls, as Microsoft documents that callers need not wait. A
//     provider lists no resource types, any namespace is one, and
//     unregistering is not served. That registering a Registered namespace
//     leaves it Registered is inferred.
//   - An export create answers 201 and an update 200, each with a new eTag,
//     as Azure answers. An update needs the export's current eTag in the
//     body: without one it fails with 400 and the message Azure answers, and
//     with another, 412 with a message of its own, which is inferred. Cost
//     Management errors carry the HTTP status as their code, such as "404",
//     and a message ending in a request ID, as Azure answers them. A get of a
//     missing export answers 404 "No export found for {name}, Subscription:
//     {subscription}.", as Azure answers, and a delete of one the same, which
//     is inferred; the SDK takes only 200 from a delete. An export write while
//     Microsoft.CostManagementExports is Registering fails with 503, as
//     Microsoft documents; its message is inferred. One while it is
//     NotRegistered is not refused, as no source shows how Azure answers it.
//     The destination storage account and container are recorded, not
//     checked, and the schedule's dates are not checked. An export shows its
//     destination without its type and with a null rootFolderPath when it has
//     none, and its recurrence dates in RFC 3339 UTC, as Azure shows them. A
//     system-assigned identity gets a principalId; its tenantId is a zero
//     GUID. Exports do not run, so they have no run history or next run
//     time, and $expand and run are not served. Exports are not resources in
//     a group, so deleting a group leaves them. Scopes other than a
//     subscription are not served.
//
// Fault method names are the operation's Azure RBAC action, or for the Blob
// service the operation's name, such as ListBlobs, PutBlob or
// DeleteContainer, whose resource is {account}/{container}/{blob}. Blob
// service faults fail as [fault.ModeReject] does for ModeFailOperation, and
// the generic reasons become InternalError, or ServerBusy for 503 and rate
// limits. Search data plane faults are named for the operation's ID in the
// REST API's specification, such as Indexes_CreateOrUpdate, Indexes_Delete,
// DataSources_Delete, Indexers_Run, Indexers_GetStatus, Documents_Index or
// Documents_SearchGet, whose resource is {service}/{collection}/{name} with
// the service in lower case, such as find/indexers/nightly; ModeFailOperation makes Indexers_Run start a run
// that ends in transientFailure with the fault's message, and other calls
// fail as ModeReject does. The generic reasons become an empty code, and a
// rate limit 503. Azure OpenAI faults are named IngestionJobs_Create,
// IngestionJobs_Get, IngestionJobRuns_Get and IngestionJobRuns_List, whose
// resource is {subdomain}/ingestion/jobs/{jobId}, adding /runs or
// /runs/{runId} for runs, with the subdomain in lower case;
// ModeFailOperation makes IngestionJobs_Create start a run that fails with
// the fault's message and makes nothing, and the generic reasons become the
// HTTP status, such as "503" or "429", as Azure OpenAI writes its codes. Other fault method names are the operation's Azure RBAC action, such as
// "Microsoft.Compute/virtualMachines/write",
// "Microsoft.Compute/virtualMachines/deallocate/action" or
// "Microsoft.Resources/subscriptions/resourceGroups/delete". A call's
// resource is the resource ID in its path, as the caller spelled it, or for a
// list, the collection. [fault.ModeFailOperation] answers a long-running call
// with an operation that ends in the fault's error without the call taking
// effect, whatever [WithSettleAfter] says; other calls fail as
// [fault.ModeReject] does. A fault's Reason is the error code, except that the
// fault package's generic reasons become the code ARM uses, such as
// ServiceUnavailable or SubscriptionRequestsThrottled. The SDK retries 408,
// 429 and 5xx answers, and keeps polling a resource group deletion whose
// Location answers one, so fail that operation with a status such as 409.
//
// [WithPolicy] grants the caller a set of RBAC actions and refuses a call
// that needs one it lacks with 403 AuthorizationFailed, before any fault. A
// write that references another resource also needs the action ARM checks on
// it, such as Microsoft.Network/virtualNetworks/subnets/join/action for a
// network interface's subnet, Microsoft.Network/natGateways/join/action and
// Microsoft.Network/networkSecurityGroups/join/action for a subnet's NAT
// gateway and security group, whether the subnet is written alone or in its
// virtual network, Microsoft.Network/publicIPAddresses/join/action for a NAT
// gateway's or load balancer frontend's public IP address,
// Microsoft.Network/loadBalancers/backendAddressPools/join/action for the
// pools an interface's or scale set's IP configurations join, or
// Microsoft.Network/networkInterfaces/join/action
// for a VM's interface, and fails without it with LinkedAuthorizationFailed,
// naming each action and resource it lacks. A private endpoint with an
// automatic connection needs the target's privateEndpointConnectionsApproval
// action, such as
// Microsoft.Storage/storageAccounts/privateEndpointConnectionsApproval/action,
// which Azure documents as needed for automatic approval; that it refuses
// the create without it, rather than leaving the connection pending, is
// inferred from the LinkedAuthorizationFailed it reports for other services. A
// snapshot whose source is a disk needs
// Microsoft.Compute/disks/beginGetAccess/action on the disk, as Azure reports
// it; the linked checks of a disk copied from a snapshot, a CopyStart and an
// image version's sources are not modeled. Polling a Microsoft.Compute
// operation result needs Microsoft.Compute/locations/operations/read, as
// Microsoft.Compute defines no operationResults action, a disk operation
// Microsoft.Compute/locations/diskOperations/read and a gallery operation
// Microsoft.Compute/locations/capsOperations/read, and polling a
// Microsoft.Storage operation needs Microsoft.Storage/operations/read, and
// polling a Microsoft.NetApp one needs
// Microsoft.NetApp/locations/operationresults/read, a Microsoft.StorageCache
// one Microsoft.StorageCache/locations/ascOperations/read and a
// Microsoft.CognitiveServices one
// Microsoft.CognitiveServices/locations/operationresults/read, and a
// Microsoft.MachineLearningServices one
// Microsoft.MachineLearningServices/locations/workspaceOperationsStatus/read,
// and a Microsoft.OperationalInsights one
// Microsoft.OperationalInsights/locations/operationstatuses/read, or
// Microsoft.OperationalInsights/workspaces/operations/read for a delete's
// Location URL, which is inferred: Azure defines no operationresults action
// for workspaces. Getting a
// resource provider needs Microsoft.Resources/subscriptions/providers/read and
// registering one {namespace}/register/action, such as
// Microsoft.CostManagementExports/register/action. Validating a move needs
// Microsoft.Resources/subscriptions/resourceGroups/validateMoveResources/action
// and making one
// Microsoft.Resources/subscriptions/resourceGroups/moveResources/action on the
// source group, and both need
// Microsoft.Resources/subscriptions/resourceGroups/write on the target group as
// a linked check, as Microsoft documents for a move; for a validation it is
// inferred. Reading Marketplace images needs
// Microsoft.Compute/locations/publishers/read for publishers, and
// .../publishers/artifacttypes/offers/read, .../offers/skus/read and
// .../offers/skus/versions/read for offers, SKUs and versions. Updating a
// scale set VM needs
// Microsoft.Compute/virtualMachineScaleSets/virtualMachines/write; its data
// disks' linked checks are not modeled. Reading tags at
// a scope needs Microsoft.Resources/tags/read, and listing effective
// permissions Microsoft.Authorization/permissions/read. Blob service calls need
// the data actions Microsoft lists for each operation, such as
// Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read for
// List Blobs (and blobs/tags/read with include=tags), blobs/add/action or
// blobs/write to create a blob and blobs/write to overwrite one, blobs/write
// for Put Block, blobs/write or blobs/add/action for Snapshot Blob,
// blobs/delete to delete a blob or snapshot, blobs/deleteBlobVersion/action
// alone to delete a previous version, and
// containers/read, containers/write or containers/delete for containers, and
// fail without one with 403 AuthorizationPermissionMismatch; Shared Key calls
// are not checked. Azure keeps data actions apart from actions, so a role's
// "*" does not grant them, where a grant of "*" here does. Legal holds and
// policies need containers/setLegalHold/action,
// containers/clearLegalHold/action, containers/immutabilityPolicies/write and
// containers/immutabilityPolicies/lock/action. The Search and Azure OpenAI
// data planes authenticate with keys, which Azure RBAC does not apply to, so
// the policy does not check them. Actions are not
// checked against the scope they act on: a grant covers every subscription.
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
//
// [ingestion jobs]: https://learn.microsoft.com/en-us/rest/api/azureopenai/ingestion-jobs/create?view=rest-azureopenai-2024-05-01-preview
// [On Your Data]: https://learn.microsoft.com/en-us/azure/foundry-classic/openai/concepts/use-your-data
package arm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/stub"
)

const (
	maxBody       = 1 << 20
	maxOperations = 10_000
	retryAfterMS  = "10"

	stateSucceeded = "Succeeded"
	stateCreating  = "Creating"
	stateUpdating  = "Updating"
	stateDeleting  = "Deleting"
	stateFailed    = "Failed"
)

// Server is a stand-in for Azure Resource Manager. Create one with [New]. It
// is safe for concurrent use.
type Server struct {
	faults      *fault.Injector
	policy      *access.Policy
	now         func() time.Time
	settleAfter int
	copySteps   int
	routes      []route
	requests    atomic.Uint64

	mu  sync.Mutex
	seq uint64
	// lastTick is the time of the last blob write.
	lastTick   time.Time
	groups     map[string]*group
	resources  map[string]*resource
	ops        map[string]*operation
	opOrder    []string
	opNext     int
	pending    map[*operation]struct{}
	privateIPs map[string]map[netip.Addr]string
	publicIPs  map[netip.Addr]string
	private    *pool
	public     *pool
	deleted    map[string]*softDeleted
	capacities []ModelCapacity
	skus       []ResourceSKU
	// pageSize is how many items a page of a list holds, or 0 for all of them.
	pageSize int
	// permissions are what a list of the caller's effective permissions answers, when set.
	permissions []Permission
	// modify are the Azure Policy modify assignments [WithPolicyModify] adds.
	modify []PolicyModify
	// images are the Marketplace images [Server.PutImage] gives, by location, publisher, offer, SKU and version.
	images map[string]MarketplaceImage
	// subnetChecks are the messages subnet checks fail with, by the subnet's ID's key.
	subnetChecks map[string]string
	// unregistered are the namespaces that start NotRegistered, by their lower-case names.
	unregistered map[string]string
	providers    map[string]*provider
	exports      map[string]*export
	// logWorkspacesDeleted are the deleted Log Analytics workspaces, by their IDs' keys.
	logWorkspacesDeleted map[string]*softDeleted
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

// WithSettleAfter sets how many reads see a change in progress before it
// finishes: gets and lists that return the resource, polls of its operation,
// and calls turned away because of it. The default, 0, finishes every change
// before the call that makes it returns, with no operation to poll. A
// negative n finishes changes only on [Server.Settle].
func WithSettleAfter(n int) Option {
	return func(s *Server) { s.settleAfter = n }
}

// WithCopySteps sets how many steps a CopyStart snapshot's background copy
// takes to reach a completionPercent of 100. It takes a step on each read of
// the snapshot once its operation is done, and on each [Server.Settle]. The
// default is 2.
func WithCopySteps(n int) Option {
	return func(s *Server) { s.copySteps = max(n, 1) }
}

// New returns an empty server.
func New(opts ...Option) *Server {
	s := &Server{
		now:          time.Now,
		copySteps:    2,
		groups:       map[string]*group{},
		resources:    map[string]*resource{},
		ops:          map[string]*operation{},
		pending:      map[*operation]struct{}{},
		privateIPs:   map[string]map[netip.Addr]string{},
		publicIPs:    map[netip.Addr]string{},
		deleted:      map[string]*softDeleted{},
		unregistered: map[string]string{},
		providers:    map[string]*provider{},
		exports:      map[string]*export{},
		subnetChecks: map[string]string{},
		images:       map[string]MarketplaceImage{},

		logWorkspacesDeleted: map[string]*softDeleted{},
		// Neither range is routable on the internet, so a test cannot reach a real host by mistake.
		private: newPool(netip.MustParsePrefix("10.0.0.0/8"), 4, 1),
		public:  newPool(netip.MustParsePrefix("100.64.0.0/10"), 1, 0),
	}
	for _, opt := range opts {
		opt(s)
	}
	s.registerRoutes()
	return s
}

// handler answers one call.
type handler func(c *call) (*reply, *apiError)

type route struct {
	method   string
	segments []string
	action   string
	lro      bool
	h        handler
}

// call is one request matched to a route.
type call struct {
	r    *http.Request
	vals map[string]string
	// opFault, when set, is the error the call's operation must end in, without the call taking effect.
	opFault *apiError
}

func (c *call) val(name string) string { return c.vals[name] }

// base is the scheme and host polling URLs point at.
func (c *call) base() string {
	scheme := "http"
	if c.r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + c.r.Host
}

func (c *call) query(name string) string { return c.r.URL.Query().Get(name) }

type reply struct {
	status int
	header http.Header
	body   json.RawMessage
}

func ok(body json.RawMessage) *reply { return &reply{status: http.StatusOK, body: body} }

const (
	sub     = "subscriptions/{sub}"
	rg      = sub + "/resourceGroups/{rg}"
	compute = rg + "/providers/Microsoft.Compute"
	network = rg + "/providers/Microsoft.Network"
)

func (s *Server) registerRoutes() {
	const groupAction = "Microsoft.Resources/subscriptions/resourceGroups/"
	s.add("GET", sub+"/resourcegroups", groupAction+"read", false, s.listGroups)
	s.add("GET", rg, groupAction+"read", false, s.getGroup)
	s.add("HEAD", rg, groupAction+"read", false, s.checkGroup)
	s.add("PUT", rg, groupAction+"write", false, s.putGroup)
	s.add("DELETE", rg, groupAction+"delete", true, s.deleteGroup)
	s.add("GET", rg+"/resources", groupAction+"resources/read", false, s.listGroupResources)
	s.add("GET", sub+"/operationresults/{op}", "Microsoft.Resources/subscriptions/operationresults/read", false, s.operationResult)
	s.registerMoveRoutes()

	s.add("GET", sub+"/providers/Microsoft.Compute/locations/{loc}/operations/{op}", "Microsoft.Compute/locations/operations/read", false,
		s.onePathOperation(cacheMonitor, s.operationStatus))
	s.add("GET", sub+"/providers/Microsoft.Network/locations/{loc}/operations/{op}", "Microsoft.Network/locations/operations/read", false, s.operationStatus)
	for _, ns := range []string{"Microsoft.Compute", "Microsoft.Network"} {
		s.add("GET", sub+"/providers/"+ns+"/locations/{loc}/operationResults/{op}", ns+"/locations/operationResults/read", false, s.operationResult)
	}
	s.add("GET", network+"/privateDnsOperationStatuses/{op}", "Microsoft.Network/privateDnsOperationStatuses/read", false, s.operationStatus)
	s.add("GET", network+"/privateDnsOperationResults/{op}", "Microsoft.Network/privateDnsOperationResults/read", false, s.operationResult)

	for _, k := range []*kind{nsgKind, nicKind, pipKind, peKind, vnetKind, natKind, lbKind} {
		item := network + "/" + k.plural + "/{name}"
		s.add("PUT", item, k.action("write"), true, s.putNetwork(k))
		s.add("PATCH", item, k.action("write"), false, s.patchTags(k))
		s.add("GET", item, k.action("read"), false, s.getResource(k))
		s.add("DELETE", item, k.action("delete"), true, s.deleteNetwork(k))
		s.add("GET", sub+"/providers/Microsoft.Network/"+k.plural, k.action("read"), false, s.listNetworkInSubscription(k))
	}
	for _, k := range []*kind{vnetKind, natKind, lbKind, peKind} {
		s.add("GET", network+"/"+k.plural, k.action("read"), false, s.listNetwork(k))
	}
	subnets := network + "/virtualNetworks/{vnet}/subnets"
	s.add("GET", subnets, subnetKind.action("read"), false, s.listSubnets)
	s.add("PUT", subnets+"/{name}", subnetKind.action("write"), true, s.putNetwork(subnetKind))
	s.add("GET", subnets+"/{name}", subnetKind.action("read"), false, s.getResource(subnetKind))
	s.add("DELETE", subnets+"/{name}", subnetKind.action("delete"), true, s.deleteNetwork(subnetKind))

	zone := network + "/privateDnsZones/{zone}"
	s.add("PUT", zone, zoneKind.action("write"), true, s.putZone)
	s.add("GET", zone, zoneKind.action("read"), false, s.getZone)
	s.add("PUT", zone+"/virtualNetworkLinks/{name}", linkKind.action("write"), true, s.putLink)
	s.add("GET", zone+"/virtualNetworkLinks/{name}", linkKind.action("read"), false, s.getLink)
	s.add("PUT", zone+"/A/{name}", recordKind.action("write"), false, s.putRecord)
	s.add("GET", zone+"/A/{name}", recordKind.action("read"), false, s.getRecord)
	s.add("DELETE", zone+"/A/{name}", recordKind.action("delete"), false, s.deleteRecord)

	vm := compute + "/virtualMachines/{name}"
	s.add("GET", sub+"/providers/Microsoft.Compute/virtualMachines", vmKind.action("read"), false, s.listAllVMs)
	s.add("GET", compute+"/virtualMachines", vmKind.action("read"), false, s.listVMs)
	s.add("PUT", vm, vmKind.action("write"), true, s.putVM)
	s.add("PATCH", vm, vmKind.action("write"), true, s.patchVM)
	s.add("GET", vm, vmKind.action("read"), false, s.getVM)
	s.add("GET", vm+"/instanceView", vmKind.action("instanceView/read"), false, s.vmInstanceView)
	s.add("POST", vm+"/deallocate", vmKind.action("deallocate/action"), true, s.powerVM(powerDeallocated))
	s.add("POST", vm+"/start", vmKind.action("start/action"), true, s.powerVM(powerRunning))
	s.add("POST", vm+"/powerOff", vmKind.action("powerOff/action"), true, s.powerVM(powerStopped))
	s.add("DELETE", vm, vmKind.action("delete"), true, s.deleteVM)
	s.registerExtensionRoutes()

	vmss := compute + "/virtualMachineScaleSets/{name}"
	s.add("GET", compute+"/virtualMachineScaleSets", vmssKind.action("read"), false, s.listScaleSets)
	s.add("PUT", vmss, vmssKind.action("write"), true, s.putScaleSet)
	s.add("PATCH", vmss, vmssKind.action("write"), true, s.patchScaleSet)
	s.add("GET", vmss, vmssKind.action("read"), false, s.getScaleSet)
	s.add("DELETE", vmss, vmssKind.action("delete"), true, s.deleteScaleSet)
	s.add("POST", vmss+"/delete", vmssKind.action("delete/action"), true, s.deleteInstances)
	s.add("GET", vmss+"/virtualMachines", vmssKind.action("virtualMachines/read"), false, s.listInstances)
	s.add("GET", vmss+"/virtualMachines/{index}", vmssKind.action("virtualMachines/read"), false, s.getInstance)
	s.add("PUT", vmss+"/virtualMachines/{index}", vmssKind.action("virtualMachines/write"), true, s.putInstance)
	ipConfig := vmss + "/virtualMachines/{index}/networkInterfaces/{nic}/ipConfigurations/{ip}"
	s.add("GET", ipConfig, vmssKind.action("virtualMachines/networkInterfaces/ipConfigurations/read"), false, s.getInstanceIPConfig)
	s.add("GET", ipConfig+"/publicIPAddresses/{pip}", vmssKind.action("virtualMachines/networkInterfaces/ipConfigurations/publicIPAddresses/read"), false, s.getInstancePublicIP)

	s.add("GET", sub+"/providers/Microsoft.Compute/skus", "Microsoft.Compute/skus/read", false, s.listSKUs)
	s.registerImageRoutes()
	s.registerDiskRoutes()
	s.registerGalleryRoutes()
	s.registerStorageRoutes()
	s.registerNetAppRoutes()
	s.registerStorageCacheRoutes()
	s.registerCognitiveRoutes()
	s.registerSearchRoutes()
	s.registerKeyVaultRoutes()
	s.registerInsightsRoutes()
	s.registerMachineLearningRoutes()
	s.registerAuthorizationRoutes()
	s.registerPermissionRoutes()
	s.registerProviderRoutes()
	s.registerExportRoutes()
	s.registerLogAnalyticsRoutes()
	s.registerTagRoutes()
}

func (s *Server) add(method, pattern, action string, lro bool, h handler) {
	s.routes = append(s.routes, route{method: method, segments: strings.Split(pattern, "/"), action: action, lro: lro, h: h})
}

// match finds the route for r and the values of its wildcards.
func (s *Server) match(r *http.Request, segments []string) (*route, map[string]string) {
	for i := range s.routes {
		if s.routes[i].method != r.Method {
			continue
		}
		if v, ok := matchSegments(s.routes[i].segments, segments); ok {
			return &s.routes[i], v
		}
	}
	return nil, nil
}

func matchSegments(pattern, segments []string) (map[string]string, bool) {
	if len(pattern) != len(segments) {
		return nil, false
	}
	vals := map[string]string{}
	for i, p := range pattern {
		if name, ok := strings.CutPrefix(p, "{"); ok {
			if segments[i] == "" {
				return nil, false
			}
			vals[strings.TrimSuffix(name, "}")] = segments[i]
			continue
		}
		if !strings.EqualFold(p, segments[i]) {
			return nil, false
		}
	}
	return vals, true
}

// ServeHTTP answers an Azure Resource Manager REST call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		writeError(w, newError(http.StatusUnauthorized, "AuthenticationFailed", "Authentication failed. The 'Authorization' header is missing."))
		return
	}
	if r.URL.Query().Get("api-version") == "" {
		writeError(w, newError(http.StatusBadRequest, "MissingApiVersionParameter",
			"The api-version query parameter (?api-version=) is required for all requests."))
		return
	}
	path := strings.Trim(r.URL.Path, "/")
	rt, vals := s.match(r, strings.Split(path, "/"))
	if rt == nil {
		writeError(w, newError(http.StatusNotFound, "NotFound", "squall: %s /%s is not served", r.Method, path))
		return
	}
	resource := "/" + path
	if strings.Contains(rt.action, "{") {
		rt = &route{method: rt.method, segments: rt.segments, action: expand(rt.action, vals), lro: rt.lro, h: rt.h}
	}
	if err := s.authorize(rt, r, resource); err != nil {
		writeError(w, err)
		return
	}
	if err := s.checkRegistration(rt, vals); err != nil {
		writeError(w, err)
		return
	}
	if err := s.applyModify(rt, r); err != nil {
		writeError(w, err)
		return
	}
	f, _ := s.faults.Decide(fault.Call{Method: rt.action, Resource: resource})
	reject := f.Mode == fault.ModeReject || f.Mode == fault.ModeFailOperation && !rt.lro
	stub.Serve(w, r, f, reject, "application/json; charset=utf-8", func() { writeError(w, faultError(f)) }, func() (func(), bool) {
		c := &call{r: r, vals: vals}
		if f.Mode == fault.ModeFailOperation {
			c.opFault = faultError(f)
		}
		rep, err := rt.h(c)
		if err != nil {
			return func() { writeError(w, err) }, false
		}
		return func() { writeJSON(w, rep.status, rep.header, rep.body) }, true
	})
}

// expand fills the wildcards in an action, such as {ns}/register/action, from vals.
func expand(action string, vals map[string]string) string {
	for name, v := range vals {
		action = strings.ReplaceAll(action, "{"+name+"}", v)
	}
	return action
}

// newUUID returns a fresh UUID-shaped ID. The caller holds s.mu.
func (s *Server) newUUID() string {
	s.seq++
	return fmt.Sprintf("%08x-0000-4000-8000-%012x", s.seq>>48, s.seq&(1<<48-1))
}

// newHex returns a fresh 32-digit hex ID, as Azure suffixes disk names. The caller holds s.mu.
func (s *Server) newHex() string {
	s.seq++
	return fmt.Sprintf("%032x", s.seq)
}

func timestamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// readObject reads a JSON object from the request body, keeping numbers as
// the caller wrote them.
func readObject(r *http.Request) (map[string]any, *apiError) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		return nil, badRequest("reading the request body: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, invalidContent("", err)
	}
	if m == nil {
		return nil, badRequest("The request body must be a JSON object.")
	}
	return m, nil
}

// checkMembers rejects a key of m that is not in known, as ARM rejects members
// it does not know. path names m in the request, for the message.
func checkMembers(m map[string]any, typeName, path string, known ...string) *apiError {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !slices.Contains(known, k) {
			return unknownMember(k, typeName, strings.TrimPrefix(path+"."+k, "."))
		}
	}
	return nil
}

// object returns m[key] as an object, or nil when it is absent or null.
func object(m map[string]any, key string) (map[string]any, *apiError) {
	v, ok := m[key]
	if !ok || v == nil {
		return nil, nil
	}
	o, ok := v.(map[string]any)
	if !ok {
		return nil, invalidContent(key, fmt.Errorf("expected an object, not %T", v))
	}
	return o, nil
}

// objects returns m[key] as an array of objects.
func objects(m map[string]any, key string) ([]map[string]any, *apiError) {
	v, ok := m[key]
	if !ok || v == nil {
		return nil, nil
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, invalidContent(key, fmt.Errorf("expected an array, not %T", v))
	}
	out := make([]map[string]any, 0, len(arr))
	for i, e := range arr {
		o, ok := e.(map[string]any)
		if !ok {
			return nil, invalidContent(fmt.Sprintf("%s[%d]", key, i), fmt.Errorf("expected an object, not %T", e))
		}
		out = append(out, o)
	}
	return out, nil
}

// str returns m[key] as a string, or "" when it is absent or not a string.
func str(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func boolean(m map[string]any, key string) (value, set bool) {
	v, ok := m[key].(bool)
	return v, ok
}

// refID returns the id of the reference object m[key], such as {"id": "..."}.
func refID(m map[string]any, key string) string {
	o, _ := m[key].(map[string]any)
	return str(o, "id")
}

func ref(id string) map[string]any { return map[string]any{"id": id} }

// tagsOf reads a resource's tags.
func tagsOf(m map[string]any) (map[string]string, *apiError) {
	raw, err := object(m, "tags")
	if err != nil || raw == nil {
		return nil, err
	}
	tags := make(map[string]string, len(raw))
	for k, v := range raw {
		switch v := v.(type) {
		case string:
			tags[k] = v
		case nil:
			tags[k] = ""
		default:
			return nil, invalidContent("tags."+k, fmt.Errorf("expected a string, not %T", v))
		}
	}
	return tags, nil
}

// normalizeLocation spells a location as ARM returns it: "East US" is "eastus".
func normalizeLocation(l string) string {
	return strings.ToLower(strings.ReplaceAll(l, " ", ""))
}

func key(id string) string { return strings.ToLower(id) }
