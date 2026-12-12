package filestore

import (
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/squall/gcp/compute"
)

// networkRef is a VPC network an instance names.
type networkRef struct{ project, name string }

var (
	networkNamePattern = regexp.MustCompile(`^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$`)
	// projectPattern is a project ID, which a domain may scope, or a project number.
	projectPattern = regexp.MustCompile(`^([a-z][-a-z0-9.]*[a-z0-9]:)?([a-z]([-a-z0-9]*[a-z0-9])?|[0-9]+)$`)
)

// parseNetwork reads a network name in project, or projects/{project}/global/networks/{network}.
func parseNetwork(project, ref string) (networkRef, bool) {
	if networkNamePattern.MatchString(ref) {
		return networkRef{project, ref}, true
	}
	rest, ok := strings.CutPrefix(ref, "projects/")
	p, name, found := strings.Cut(rest, "/global/networks/")
	if !ok || !found || !projectPattern.MatchString(p) || !networkNamePattern.MatchString(name) {
		return networkRef{}, false
	}
	return networkRef{p, name}, true
}

func (n networkRef) path() string { return "projects/" + n.project + "/global/networks/" + n.name }

// defaultPool is where an instance's block of addresses comes from when nothing names one.
var defaultPool = netip.MustParsePrefix("10.0.0.0/8")

// checkNetwork checks nc and fills its defaults; a stored network's reservedIpRange is the block it took, whatever its connect mode.
func (t tierRule) checkNetwork(nc *NetworkConfig, project string, stored bool) *apiError {
	if nc.Network == "" {
		return invalid("networks.network is required.")
	}
	if _, ok := parseNetwork(project, nc.Network); !ok {
		return invalid("Invalid network %q: it must be a network name or projects/{project}/global/networks/{network}.", nc.Network)
	}
	if len(nc.Modes) == 0 {
		nc.Modes = []string{modeIPv4}
	}
	for _, m := range nc.Modes {
		if m != modeIPv4 {
			return invalid("Invalid networks.modes %q: only MODE_IPV4 is supported.", m)
		}
	}
	nc.ConnectMode = defaultTo(nc.ConnectMode, directPeering)
	if !slices.Contains(connectModes[1:], nc.ConnectMode) {
		return invalid("Invalid networks.connect_mode %q.", nc.ConnectMode)
	}
	if nc.ConnectMode != directPeering && nc.ConnectMode != privateServiceAccess {
		return invalid("squall: connect mode %s is not supported", nc.ConnectMode)
	}
	if nc.ReservedIPRange == "" {
		return nil
	}
	if nc.ConnectMode == privateServiceAccess && !stored {
		if !networkNamePattern.MatchString(nc.ReservedIPRange) {
			return invalid("Invalid reserved_ip_range %q: with PRIVATE_SERVICE_ACCESS it is the name of an allocated IP address range.", nc.ReservedIPRange)
		}
		return nil
	}
	if p, err := netip.ParsePrefix(nc.ReservedIPRange); err != nil || !p.Addr().Is4() || p.Bits() != t.bits || p.Masked() != p {
		return invalid("Invalid reserved_ip_range %q: it must be a /%d CIDR block for this tier.", nc.ReservedIPRange, t.bits)
	}
	return nil
}

// connect checks inst's network against the servers the stand-in was given and takes its block of
// addresses, returning the error the create's operation ends in. The caller holds s.mu.
func (s *Server) connect(project string, inst *Instance) *apiError {
	nc := &inst.Networks[0]
	n, _ := parseNetwork(project, nc.Network)
	var (
		held     networkRef
		selfLink string
	)
	if s.compute != nil {
		var ok bool
		if held, selfLink, ok = s.computeNetwork(n); !ok {
			return failedPrecondition("Network %s was not found.", n.path())
		}
	}
	used := s.blocksOn(n, inst.Name)
	pools := []netip.Prefix{defaultPool}
	switch nc.ConnectMode {
	case privateServiceAccess:
		var err *apiError
		if pools, err = s.psaPools(n, selfLink, nc.ReservedIPRange); err != nil {
			return err
		}
	default:
		used = append(used, s.computeRanges(selfLink)...)
		if nc.ReservedIPRange != "" {
			p := netip.MustParsePrefix(nc.ReservedIPRange)
			if i := slices.IndexFunc(used, p.Overlaps); i >= 0 {
				return failedPrecondition("Reserved IP range %s overlaps %s, which is in use on network %s.", p, used[i], n.path())
			}
			pools = []netip.Prefix{p}
		}
	}
	bits := tierRules[inst.Tier].bits
	block, ok := allocate(pools, bits, used)
	if !ok {
		return failedPrecondition("No free /%d block of addresses is left for the instance on network %s.", bits, n.path())
	}
	nc.ReservedIPRange = block.String()
	if nc.ConnectMode == directPeering && s.compute != nil {
		// It fails only when an earlier instance on the network made the peering.
		_ = s.compute.AddPeering(held.project, held.name, peering(held, s.now()))
	}
	return nil
}

// computeNetwork is the network n names as the compute server holds it, by its own project and name, with its
// selfLink, so what Filestore peers is the network compute has rather than the request's spelling of it.
func (s *Server) computeNetwork(n networkRef) (networkRef, string, bool) {
	nw, ok := s.compute.LookupNetwork(n.project, n.name)
	if !ok {
		return networkRef{}, "", false
	}
	_, rest, _ := strings.Cut(nw.SelfLink, "/projects/")
	project, _, _ := strings.Cut(rest, "/global/networks/")
	return networkRef{project, nw.Name}, nw.SelfLink, true
}

// psaPools are the ranges a PRIVATE_SERVICE_ACCESS instance on n may take its block from, those of its
// connection or the one it names. The caller holds s.mu.
func (s *Server) psaPools(n networkRef, selfLink, name string) ([]netip.Prefix, *apiError) {
	var names []string
	if name != "" {
		names = []string{name}
	}
	if s.psa != nil {
		conn, ok := s.psa.LookupConnection(n.path())
		if !ok {
			return nil, failedPrecondition("Network %s has no private services access connection.", n.path())
		}
		if name != "" && !slices.Contains(conn.ReservedPeeringRanges, name) {
			return nil, failedPrecondition("Allocated IP range '%s' is not a range of the private services access connection of network %s.", name, n.path())
		}
		if name == "" {
			names = conn.ReservedPeeringRanges
		}
	}
	if s.compute == nil || len(names) == 0 {
		return []netip.Prefix{defaultPool}, nil
	}
	var pools []netip.Prefix
	for _, name := range names {
		a, ok := s.compute.LookupGlobalAddress(n.project, name)
		if ok && a.Network == selfLink && a.Purpose == "VPC_PEERING" && a.Address != "" {
			pools = append(pools, netip.PrefixFrom(netip.MustParseAddr(a.Address), a.PrefixLength))
		}
	}
	if len(pools) == 0 {
		return nil, failedPrecondition("Allocated IP range '%s' was not found on network %s.", names[0], n.path())
	}
	return pools, nil
}

// computeRanges are the subnetworks and private services access ranges of the network at selfLink.
func (s *Server) computeRanges(selfLink string) []netip.Prefix {
	if s.compute == nil {
		return nil
	}
	var out []netip.Prefix
	add := func(r string) {
		if p, err := netip.ParsePrefix(r); err == nil {
			out = append(out, p.Masked())
		}
	}
	for _, sn := range s.compute.Subnetworks() {
		if sn.Network != selfLink {
			continue
		}
		add(sn.IPCidrRange)
		for _, r := range sn.SecondaryIPRanges {
			add(r.IPCidrRange)
		}
	}
	for _, a := range s.compute.GlobalAddresses() {
		if a.Network == selfLink && a.Purpose == "VPC_PEERING" && a.Address != "" {
			add(fmt.Sprintf("%s/%d", a.Address, a.PrefixLength))
		}
	}
	return out
}

// blocksOn are the blocks instances on n other than the one named except hold, in order. The caller holds s.mu.
func (s *Server) blocksOn(n networkRef, except string) []netip.Prefix {
	var out []netip.Prefix
	for name, inst := range s.instances {
		if name == except {
			continue
		}
		for _, nc := range inst.Networks {
			m, ok := parseNetwork(projectOf(inst.Name), nc.Network)
			if p, err := netip.ParsePrefix(nc.ReservedIPRange); ok && m == n && err == nil {
				out = append(out, p)
			}
		}
	}
	slices.SortFunc(out, func(a, b netip.Prefix) int { return a.Addr().Compare(b.Addr()) })
	return out
}

// allocate returns the first /bits block in pools that overlaps nothing in used.
func allocate(pools []netip.Prefix, bits int, used []netip.Prefix) (netip.Prefix, bool) {
	for _, pool := range pools {
		if pool.Bits() > bits || !pool.Addr().Is4() {
			continue
		}
		p, ok := netip.PrefixFrom(pool.Masked().Addr(), bits), true
		for ok && pool.Contains(p.Addr()) {
			i := slices.IndexFunc(used, p.Overlaps)
			if i < 0 {
				return p, true
			}
			p, ok = blockAfter(p, used[i])
		}
	}
	return netip.Prefix{}, false
}

// blockAfter is the first block the size of p past both p and q, if the address space has one.
func blockAfter(p, q netip.Prefix) (netip.Prefix, bool) {
	last := max(lastAddr(p), lastAddr(q))
	if last == math.MaxUint32 {
		return netip.Prefix{}, false
	}
	size := uint32(1) << (32 - p.Bits())
	next := (last + size) &^ (size - 1)
	if next == 0 {
		return netip.Prefix{}, false
	}
	return netip.PrefixFrom(bitsAddr(next), p.Bits()), true
}

func lastAddr(p netip.Prefix) uint32 {
	return addrBits(p.Masked().Addr()) | (uint32(1)<<(32-p.Bits()) - 1)
}

func addrBits(a netip.Addr) uint32 {
	b := a.As4()
	return binary.BigEndian.Uint32(b[:])
}

func bitsAddr(v uint32) netip.Addr {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return netip.AddrFrom4(b)
}

// addresses are an instance's addresses on its block: the third, as Filestore hands out.
func addresses(block string) []string {
	p, err := netip.ParsePrefix(block)
	if err != nil {
		return nil
	}
	return []string{p.Addr().Next().Next().String()}
}

// peeringName is the name of the peering Filestore makes on n, filestore-peer- and a number.
func peeringName(n networkRef) string {
	return fmt.Sprintf("filestore-peer-%012d", fnv64(n.path())%1_000_000_000_000)
}

func peering(n networkRef, now time.Time) compute.NetworkPeering {
	return compute.NetworkPeering{
		Name:    peeringName(n),
		Network: fmt.Sprintf("https://www.googleapis.com/compute/v1/projects/%x-tp/global/networks/filestore", fnv64(n.path())),
		State:   "ACTIVE", StateDetails: "[" + now.UTC().Format(time.RFC3339) + "]: Connected.",
		AutoCreateRoutes: true, ExchangeSubnetRoutes: true, StackType: "IPV4_ONLY",
	}
}

func fnv64(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

// release drops inst; the last DIRECT_PEERING instance on a network takes the peering with it. The caller holds s.mu.
func (s *Server) release(inst *instance) {
	delete(s.instances, inst.Name)
	n, ok := peered(&inst.Instance)
	if s.compute == nil || !ok {
		return
	}
	for _, other := range s.instances {
		if m, ok := peered(&other.Instance); ok && m == n {
			return
		}
	}
	if held, _, ok := s.computeNetwork(n); ok {
		s.compute.RemovePeering(held.project, held.name, peeringName(held))
	}
}

// peered is the network of a DIRECT_PEERING instance.
func peered(inst *Instance) (networkRef, bool) {
	if len(inst.Networks) == 0 || inst.Networks[0].ConnectMode != directPeering {
		return networkRef{}, false
	}
	return parseNetwork(projectOf(inst.Name), inst.Networks[0].Network)
}

func projectOf(name string) string {
	_, rest, _ := strings.Cut(name, "projects/")
	project, _, _ := strings.Cut(rest, "/")
	return project
}
