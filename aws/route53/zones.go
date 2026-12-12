package route53

import (
	"encoding/xml"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	timeFormat = "2006-01-02T15:04:05.000Z"

	maxZonesPage = 100
	maxTags      = 50
	maxTagChange = 10
)

// HostedZone is a public or private hosted zone.
type HostedZone struct {
	// ID is the zone's ID without the "/hostedzone/" prefix.
	ID string
	// Name is the zone's domain name as Route 53 returns it, with a trailing dot.
	Name            string
	CallerReference string
	Comment         string
	// Private is true for a private zone, which answers only in its VPCs.
	Private bool
	// VPCs are a private zone's VPCs, in the order they were associated.
	VPCs []VPC
	// NameServers are a public zone's name servers, from its delegation set,
	// without trailing dots.
	NameServers []string
	// Tags is nil while the zone has none.
	Tags map[string]string
}

// VPC names a VPC by its region and ID.
type VPC struct {
	Region string
	ID     string
}

type zone struct {
	HostedZone
	records map[recordKey]*RecordSet
}

func (z *zone) clone() HostedZone {
	c := z.HostedZone
	c.VPCs = slices.Clone(z.VPCs)
	c.NameServers = slices.Clone(z.NameServers)
	c.Tags = maps.Clone(z.Tags)
	return c
}

// privateNameServers are the name servers every private zone's NS record set names.
var privateNameServers = []string{"ns-1536.awsdns-00.co.uk", "ns-0.awsdns-00.com", "ns-1024.awsdns-00.org", "ns-512.awsdns-00.net"}

// nameServers returns a new public zone's four name servers, one in each of
// the top-level domains Route 53 spreads them over. The caller holds s.mu.
func (s *Server) nameServers() []string {
	s.delegations++
	n := int(s.delegations % 512)
	return []string{
		fmt.Sprintf("ns-%d.awsdns-%02d.co.uk", 1536+n, n/8),
		fmt.Sprintf("ns-%d.awsdns-%02d.com", n, n/8),
		fmt.Sprintf("ns-%d.awsdns-%02d.org", 1024+n, n/8),
		fmt.Sprintf("ns-%d.awsdns-%02d.net", 512+n, n/8),
	}
}

// unusedZoneID returns an ID no zone has. The caller holds s.mu.
func (s *Server) unusedZoneID() string {
	for {
		if id := s.newID("Z"); s.zones[id] == nil {
			return id
		}
	}
}

// store keeps h as a new zone with the SOA and NS record sets Route 53 creates.
// The caller holds s.mu.
func (s *Server) store(h HostedZone) *zone {
	servers := h.NameServers
	if h.Private {
		servers = privateNameServers
	}
	z := &zone{HostedZone: h, records: map[recordKey]*RecordSet{}}
	for _, rs := range defaultRecordSets(h.Name, servers) {
		z.records[rs.key()] = rs
	}
	s.zones[h.ID] = z
	s.references[h.CallerReference] = h.ID
	return z
}

type change struct {
	id          string
	submittedAt time.Time
	comment     string
}

type hostedZoneXML struct {
	ID                     string              `xml:"Id"`
	Name                   string              `xml:"Name"`
	CallerReference        string              `xml:"CallerReference"`
	Config                 hostedZoneConfigXML `xml:"Config"`
	ResourceRecordSetCount int                 `xml:"ResourceRecordSetCount"`
}

type hostedZoneConfigXML struct {
	Comment     string `xml:"Comment,omitempty"`
	PrivateZone bool   `xml:"PrivateZone"`
}

type vpcXML struct {
	VPCRegion string `xml:"VPCRegion"`
	VPCId     string `xml:"VPCId"`
}

type delegationSetXML struct {
	NameServers []string `xml:"NameServers>NameServer"`
}

type changeInfoXML struct {
	ID          string `xml:"Id"`
	Status      string `xml:"Status"`
	SubmittedAt string `xml:"SubmittedAt"`
	Comment     string `xml:"Comment,omitempty"`
}

func (z *zone) xml() hostedZoneXML {
	return hostedZoneXML{
		ID: "/hostedzone/" + z.ID, Name: z.Name, CallerReference: z.CallerReference,
		Config:                 hostedZoneConfigXML{Comment: z.Comment, PrivateZone: z.Private},
		ResourceRecordSetCount: len(z.records),
	}
}

// delegationSet returns a public zone's delegation set, and nil for a private zone.
func (z *zone) delegationSet() *delegationSetXML {
	if z.Private {
		return nil
	}
	return &delegationSetXML{NameServers: z.NameServers}
}

func (z *zone) vpcsXML() []vpcXML {
	out := make([]vpcXML, 0, len(z.VPCs))
	for _, v := range z.VPCs {
		out = append(out, vpcXML{VPCRegion: v.Region, VPCId: v.ID})
	}
	return out
}

// lookup returns the zone with id. The caller holds s.mu.
func (s *Server) lookup(id string) (*zone, *apiError) {
	if z, ok := s.zones[id]; ok {
		return z, nil
	}
	return nil, noSuchHostedZone(id)
}

// record keeps a change for GetChange and returns its ChangeInfo. The caller holds s.mu.
func (s *Server) record(comment string) changeInfoXML {
	c := change{id: s.newID("C"), submittedAt: s.now().UTC(), comment: comment}
	s.changes[c.id] = c
	s.changeIDs = append(s.changeIDs, c.id)
	if len(s.changeIDs) > maxChanges {
		delete(s.changes, s.changeIDs[0])
		s.changeIDs = slices.Delete(s.changeIDs, 0, 1)
	}
	return c.xml()
}

func (c change) xml() changeInfoXML {
	return changeInfoXML{ID: "/change/" + c.id, Status: "INSYNC", SubmittedAt: c.submittedAt.Format(timeFormat), Comment: c.comment}
}

// vpc checks a VPC from a request. The caller holds s.mu.
func (s *Server) vpc(v *vpcXML) (VPC, *apiError) {
	if v == nil || v.VPCId == "" {
		return VPC{}, invalidInput("Invalid request: a VPC with a VPCId and VPCRegion is required")
	}
	if v.VPCRegion == "" {
		return VPC{}, invalidInput("Invalid request: the VPC %s needs a VPCRegion", v.VPCId)
	}
	if s.vpcs != nil && !s.vpcs(v.VPCRegion, v.VPCId) {
		return VPC{}, invalidVPCID(v.VPCId)
	}
	return VPC{Region: v.VPCRegion, ID: v.VPCId}, nil
}

// associated returns the other zone named name that v is associated with. The caller holds s.mu.
func (s *Server) associated(name string, v VPC) (*zone, bool) {
	for _, z := range s.zones {
		if z.Name == name && slices.Contains(z.VPCs, v) {
			return z, true
		}
	}
	return nil, false
}

type createHostedZoneRequest struct {
	Name             string  `xml:"Name"`
	VPC              *vpcXML `xml:"VPC"`
	CallerReference  string  `xml:"CallerReference"`
	HostedZoneConfig *struct {
		Comment     string `xml:"Comment"`
		PrivateZone bool   `xml:"PrivateZone"`
	} `xml:"HostedZoneConfig"`
	DelegationSetID         string `xml:"DelegationSetId"`
	EnablePublicDNSFallback bool   `xml:"EnablePublicDNSFallback"`
}

// peekCreate reads a CreateHostedZone body before the call is handled, reporting false if it is not XML.
func peekCreate(c *call) (createHostedZoneRequest, bool) {
	var in createHostedZoneRequest
	//nolint:gosec // the body is bounded by maxBody
	return in, xml.Unmarshal(c.body, &in) == nil
}

// createTarget names the zone a CreateHostedZone creates.
func createTarget(c *call) string {
	in, ok := peekCreate(c)
	if !ok {
		return ""
	}
	if name, ok := canonicalName(in.Name); ok {
		return name
	}
	return in.Name
}

func (s *Server) createHostedZone(c *call) (*reply, *apiError) {
	var in createHostedZoneRequest
	if err := decodeXML(c.body, &in); err != nil {
		return nil, err
	}
	if in.CallerReference == "" || utf8.RuneCountInString(in.CallerReference) > 128 {
		return nil, invalidInput("Invalid request: CallerReference must be 1 to 128 characters")
	}
	name, ok := canonicalName(in.Name)
	if !ok {
		return nil, invalidDomainName(in.Name)
	}
	if in.DelegationSetID != "" {
		return nil, invalidInput("squall: reusable delegation sets are not supported")
	}
	h := HostedZone{Name: name, CallerReference: in.CallerReference, Private: in.VPC != nil}
	if in.HostedZoneConfig != nil {
		h.Comment = in.HostedZoneConfig.Comment
		if in.HostedZoneConfig.PrivateZone && !h.Private {
			return nil, invalidInput("squall: a private hosted zone needs a VPC")
		}
	}
	if in.EnablePublicDNSFallback && !h.Private {
		return nil, invalidInput("Invalid request: public DNS fallback is supported only for private hosted zones")
	}
	if utf8.RuneCountInString(h.Comment) > 256 {
		return nil, invalidInput("Invalid request: a comment is up to 256 characters")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if h.Private {
		v, err := s.vpc(in.VPC)
		if err != nil {
			return nil, err
		}
		h.VPCs = []VPC{v}
	}
	if _, ok := s.references[in.CallerReference]; ok {
		return nil, clientError(http.StatusConflict, "HostedZoneAlreadyExists",
			"A hosted zone has already been created with the specified caller reference.")
	}
	if h.Private {
		if other, ok := s.associated(name, h.VPCs[0]); ok {
			return nil, conflictingDomain(h.VPCs[0], other.ID)
		}
	} else {
		h.NameServers = s.nameServers()
	}
	h.ID = s.unusedZoneID()
	z := s.store(h)
	location := "https://" + c.r.Host + prefix + "hostedzone/" + z.ID
	if c.r.TLS == nil {
		location = "http://" + c.r.Host + prefix + "hostedzone/" + z.ID
	}
	var vpc *vpcXML
	if h.Private {
		vpc = &z.vpcsXML()[0]
	}
	return &reply{
		status: http.StatusCreated,
		header: map[string]string{"Location": location},
		body: struct {
			XMLName       xml.Name          `xml:"https://route53.amazonaws.com/doc/2013-04-01/ CreateHostedZoneResponse"`
			HostedZone    hostedZoneXML     `xml:"HostedZone"`
			ChangeInfo    changeInfoXML     `xml:"ChangeInfo"`
			DelegationSet *delegationSetXML `xml:"DelegationSet,omitempty"`
			VPC           *vpcXML           `xml:"VPC,omitempty"`
		}{HostedZone: z.xml(), ChangeInfo: s.record(""), DelegationSet: z.delegationSet(), VPC: vpc},
	}, nil
}

func (s *Server) getHostedZone(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	z, err := s.lookup(c.id)
	if err != nil {
		return nil, err
	}
	return &reply{body: struct {
		XMLName       xml.Name          `xml:"https://route53.amazonaws.com/doc/2013-04-01/ GetHostedZoneResponse"`
		HostedZone    hostedZoneXML     `xml:"HostedZone"`
		DelegationSet *delegationSetXML `xml:"DelegationSet,omitempty"`
		VPCs          []vpcXML          `xml:"VPCs>VPC"`
	}{HostedZone: z.xml(), DelegationSet: z.delegationSet(), VPCs: z.vpcsXML()}}, nil
}

func (s *Server) listHostedZones(c *call) (*reply, *apiError) {
	limit, err := maxItems(c, maxZonesPage)
	if err != nil {
		return nil, err
	}
	marker, typ := c.query.Get("marker"), c.query.Get("hostedzonetype")
	if typ != "" && typ != "PrivateHostedZone" {
		return nil, invalidInput("Invalid request: %q is not a hosted zone type, which must be PrivateHostedZone", typ)
	}
	type page struct {
		XMLName     xml.Name        `xml:"https://route53.amazonaws.com/doc/2013-04-01/ ListHostedZonesResponse"`
		HostedZones []hostedZoneXML `xml:"HostedZones>HostedZone"`
		Marker      string          `xml:"Marker,omitempty"`
		IsTruncated bool            `xml:"IsTruncated"`
		NextMarker  string          `xml:"NextMarker,omitempty"`
		MaxItems    string          `xml:"MaxItems"`
	}
	out := page{Marker: marker, MaxItems: strconv.Itoa(limit), HostedZones: []hostedZoneXML{}}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range slices.Sorted(maps.Keys(s.zones)) {
		z := s.zones[id]
		if id < marker || typ != "" && !z.Private {
			continue
		}
		if len(out.HostedZones) == limit {
			out.IsTruncated, out.NextMarker = true, id
			break
		}
		out.HostedZones = append(out.HostedZones, z.xml())
	}
	return &reply{body: out}, nil
}

// sortedZones returns the zones in the order ListHostedZonesByName lists them. The caller holds s.mu.
func (s *Server) sortedZones() []*zone {
	return slices.SortedFunc(maps.Values(s.zones), func(a, b *zone) int {
		if c := compareNames(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// maxItems reads the maxitems parameter, which defaults to and is capped at limit.
func maxItems(c *call, limit int) (int, *apiError) {
	v := c.query.Get("maxitems")
	if v == "" {
		return limit, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, invalidInput("Invalid request: maxitems must be a positive integer, not %q", v)
	}
	return min(n, limit), nil
}

func (s *Server) listHostedZonesByName(c *call) (*reply, *apiError) {
	limit, err := maxItems(c, maxZonesPage)
	if err != nil {
		return nil, err
	}
	dnsName, zoneID := c.query.Get("dnsname"), c.query.Get("hostedzoneid")
	if zoneID != "" && dnsName == "" {
		return nil, invalidInput("Invalid request: hostedzoneid requires dnsname")
	}
	start := ""
	if dnsName != "" {
		var ok bool
		if start, ok = canonicalName(dnsName); !ok {
			return nil, invalidDomainName(dnsName)
		}
	}
	type page struct {
		XMLName          xml.Name        `xml:"https://route53.amazonaws.com/doc/2013-04-01/ ListHostedZonesByNameResponse"`
		HostedZones      []hostedZoneXML `xml:"HostedZones>HostedZone"`
		DNSName          string          `xml:"DNSName,omitempty"`
		HostedZoneID     string          `xml:"HostedZoneId,omitempty"`
		IsTruncated      bool            `xml:"IsTruncated"`
		NextDNSName      string          `xml:"NextDNSName,omitempty"`
		NextHostedZoneID string          `xml:"NextHostedZoneId,omitempty"`
		MaxItems         string          `xml:"MaxItems"`
	}
	out := page{DNSName: dnsName, HostedZoneID: zoneID, MaxItems: strconv.Itoa(limit), HostedZones: []hostedZoneXML{}}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, z := range s.sortedZones() {
		if start != "" {
			c := compareNames(z.Name, start)
			if c < 0 || c == 0 && zoneID != "" && z.ID < zoneID {
				continue
			}
		}
		if len(out.HostedZones) == limit {
			out.IsTruncated, out.NextDNSName, out.NextHostedZoneID = true, z.Name, z.ID
			break
		}
		out.HostedZones = append(out.HostedZones, z.xml())
	}
	return &reply{body: out}, nil
}

func (s *Server) deleteHostedZone(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	z, err := s.lookup(c.id)
	if err != nil {
		return nil, err
	}
	for k := range z.records {
		if k.name != z.Name || k.typ != "SOA" && k.typ != "NS" {
			return nil, clientError(http.StatusBadRequest, "HostedZoneNotEmpty",
				"The specified hosted zone contains non-required resource record sets and so cannot be deleted.")
		}
	}
	delete(s.zones, z.ID)
	return &reply{body: struct {
		XMLName    xml.Name      `xml:"https://route53.amazonaws.com/doc/2013-04-01/ DeleteHostedZoneResponse"`
		ChangeInfo changeInfoXML `xml:"ChangeInfo"`
	}{ChangeInfo: s.record("")}}, nil
}

type vpcRequest struct {
	VPC     *vpcXML `xml:"VPC"`
	Comment string  `xml:"Comment"`
}

type changeInfoResponse struct {
	XMLName    xml.Name
	ChangeInfo changeInfoXML `xml:"ChangeInfo"`
}

func changeInfoReply(op string, info changeInfoXML) *reply {
	return &reply{body: changeInfoResponse{XMLName: xml.Name{Space: namespace, Local: op + "Response"}, ChangeInfo: info}}
}

func (s *Server) associateVPC(c *call) (*reply, *apiError) {
	var in vpcRequest
	if err := decodeXML(c.body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	z, err := s.lookup(c.id)
	if err != nil {
		return nil, err
	}
	if !z.Private {
		return nil, clientError(http.StatusBadRequest, "PublicZoneVPCAssociation",
			"You're trying to associate a VPC with a public hosted zone. Amazon Route 53 doesn't support associating a VPC with a public hosted zone.")
	}
	v, err := s.vpc(in.VPC)
	if err != nil {
		return nil, err
	}
	if other, ok := s.associated(z.Name, v); ok {
		return nil, conflictingDomain(v, other.ID)
	}
	z.VPCs = append(z.VPCs, v)
	return changeInfoReply("AssociateVPCWithHostedZone", s.record(in.Comment)), nil
}

func (s *Server) disassociateVPC(c *call) (*reply, *apiError) {
	var in vpcRequest
	if err := decodeXML(c.body, &in); err != nil {
		return nil, err
	}
	if in.VPC == nil || in.VPC.VPCId == "" || in.VPC.VPCRegion == "" {
		return nil, invalidInput("Invalid request: a VPC with a VPCId and VPCRegion is required")
	}
	v := VPC{Region: in.VPC.VPCRegion, ID: in.VPC.VPCId}
	s.mu.Lock()
	defer s.mu.Unlock()
	z, err := s.lookup(c.id)
	if err != nil {
		return nil, err
	}
	i := slices.Index(z.VPCs, v)
	if i < 0 {
		return nil, clientError(http.StatusNotFound, "VPCAssociationNotFound",
			"The specified VPC %s and hosted zone %s are not currently associated.", v.ID, z.ID)
	}
	if len(z.VPCs) == 1 {
		return nil, clientError(http.StatusBadRequest, "LastVPCAssociation",
			"The VPC %s is the last VPC associated with the private hosted zone %s and cannot be disassociated.", v.ID, z.ID)
	}
	z.VPCs = slices.Delete(z.VPCs, i, i+1)
	return changeInfoReply("DisassociateVPCFromHostedZone", s.record(in.Comment)), nil
}

func (s *Server) getChange(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ch, ok := s.changes[c.id]
	if !ok {
		return nil, clientError(http.StatusNotFound, "NoSuchChange", "A change with the specified change ID does not exist: %s", c.id)
	}
	return changeInfoReply("GetChange", ch.xml()), nil
}

type tagXML struct {
	Key   string `xml:"Key"`
	Value string `xml:"Value"`
}

func checkTag(key, value string) *apiError {
	if n := utf8.RuneCountInString(key); n < 1 || n > 128 || utf8.RuneCountInString(value) > 256 {
		return invalidInput("Invalid request: tag keys are 1 to 128 characters and values up to 256")
	}
	if strings.HasPrefix(strings.ToLower(key), "aws:") {
		return invalidInput("Invalid request: tag keys may not start with aws:")
	}
	return nil
}

// taggedZone returns the hosted zone a tags call names. The caller holds s.mu.
func (s *Server) taggedZone(c *call) (*zone, *apiError) {
	switch c.resourceType {
	case "hostedzone":
		return s.lookup(c.id)
	case "healthcheck":
		return nil, clientError(http.StatusNotFound, "NoSuchHealthCheck", "No health check exists with the specified ID %s.", c.id)
	}
	return nil, invalidInput("Invalid request: %q is not a resource type, which must be healthcheck or hostedzone", c.resourceType)
}

func (s *Server) changeTags(c *call) (*reply, *apiError) {
	var in struct {
		AddTags       []tagXML `xml:"AddTags>Tag"`
		RemoveTagKeys []string `xml:"RemoveTagKeys>Key"`
	}
	if err := decodeXML(c.body, &in); err != nil {
		return nil, err
	}
	if len(in.AddTags) > maxTagChange || len(in.RemoveTagKeys) > maxTagChange {
		return nil, invalidInput("Invalid request: a call adds and removes up to %d tags each", maxTagChange)
	}
	for _, t := range in.AddTags {
		if err := checkTag(t.Key, t.Value); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	z, err := s.taggedZone(c)
	if err != nil {
		return nil, err
	}
	tags := maps.Clone(z.Tags)
	if tags == nil {
		tags = map[string]string{}
	}
	for _, t := range in.AddTags {
		tags[t.Key] = t.Value
	}
	for _, k := range in.RemoveTagKeys {
		delete(tags, k)
	}
	if len(tags) > maxTags {
		return nil, invalidInput("Invalid request: a resource has up to %d tags", maxTags)
	}
	z.Tags = tags
	if len(tags) == 0 {
		z.Tags = nil
	}
	return &reply{body: struct {
		XMLName xml.Name `xml:"https://route53.amazonaws.com/doc/2013-04-01/ ChangeTagsForResourceResponse"`
	}{}}, nil
}

func (s *Server) listTags(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	z, err := s.taggedZone(c)
	if err != nil {
		return nil, err
	}
	tags := []tagXML{}
	for _, k := range slices.Sorted(maps.Keys(z.Tags)) {
		tags = append(tags, tagXML{Key: k, Value: z.Tags[k]})
	}
	type tagSet struct {
		ResourceType string   `xml:"ResourceType"`
		ResourceID   string   `xml:"ResourceId"`
		Tags         []tagXML `xml:"Tags>Tag"`
	}
	return &reply{body: struct {
		XMLName        xml.Name `xml:"https://route53.amazonaws.com/doc/2013-04-01/ ListTagsForResourceResponse"`
		ResourceTagSet tagSet   `xml:"ResourceTagSet"`
	}{ResourceTagSet: tagSet{ResourceType: c.resourceType, ResourceID: z.ID, Tags: tags}}}, nil
}

// HostedZones returns every hosted zone, in the order ListHostedZonesByName lists them.
func (s *Server) HostedZones() []HostedZone {
	s.mu.Lock()
	defer s.mu.Unlock()
	zones := s.sortedZones()
	out := make([]HostedZone, 0, len(zones))
	for _, z := range zones {
		out = append(out, z.clone())
	}
	return out
}

// LookupHostedZone returns the hosted zone with id, which may carry the "/hostedzone/" prefix.
func (s *Server) LookupHostedZone(id string) (HostedZone, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	z, ok := s.zones[strings.TrimPrefix(id, "/hostedzone/")]
	if !ok {
		return HostedZone{}, false
	}
	return z.clone(), true
}

// PutHostedZone stores z as if it had been created, replacing a zone with the
// same ID and its record sets, and returns it as stored. The zone is public
// unless Private is set, when it needs a VPC. PutHostedZone fills in what z
// leaves empty: the ID, the caller reference, which becomes the ID, and a
// public zone's name servers. The zone starts with the SOA and NS record sets
// a created one has. Use it to set up zones without calls, such as more than
// a page of them.
func (s *Server) PutHostedZone(z HostedZone) (HostedZone, error) {
	name, ok := canonicalName(z.Name)
	if !ok {
		return HostedZone{}, invalidDomainName(z.Name)
	}
	z.Name = name
	z.ID = strings.TrimPrefix(z.ID, "/hostedzone/")
	if z.ID != "" && (len(z.ID) > 32 || strings.Trim(z.ID, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") != "") {
		return HostedZone{}, fmt.Errorf("squall: hosted zone ID %q is not up to 32 uppercase letters and digits", z.ID)
	}
	if utf8.RuneCountInString(z.CallerReference) > 128 || utf8.RuneCountInString(z.Comment) > 256 {
		return HostedZone{}, errors.New("squall: a caller reference is up to 128 characters and a comment up to 256")
	}
	switch {
	case z.Private && len(z.VPCs) == 0:
		return HostedZone{}, errors.New("squall: a private hosted zone needs a VPC")
	case z.Private && len(z.NameServers) > 0:
		return HostedZone{}, errors.New("squall: a private hosted zone has no delegation set")
	case !z.Private && len(z.VPCs) > 0:
		return HostedZone{}, errors.New("squall: a public hosted zone has no VPCs")
	}
	for i, v := range z.VPCs {
		if v.Region == "" || v.ID == "" {
			return HostedZone{}, errors.New("squall: a VPC needs a region and an ID")
		}
		if slices.Contains(z.VPCs[:i], v) {
			return HostedZone{}, fmt.Errorf("squall: VPC %s in %s is listed twice", v.ID, v.Region)
		}
	}
	z.VPCs = slices.Clone(z.VPCs)
	var servers []string
	for _, ns := range z.NameServers {
		canonical, ok := canonicalName(ns)
		if !ok {
			return HostedZone{}, invalidDomainName(ns)
		}
		servers = append(servers, strings.TrimSuffix(canonical, "."))
	}
	z.NameServers = servers
	if len(z.Tags) > maxTags {
		return HostedZone{}, fmt.Errorf("squall: a hosted zone has up to %d tags", maxTags)
	}
	for k, v := range z.Tags {
		if err := checkTag(k, v); err != nil {
			return HostedZone{}, err
		}
	}
	z.Tags = maps.Clone(z.Tags)
	if len(z.Tags) == 0 {
		z.Tags = nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if z.ID == "" {
		z.ID = s.unusedZoneID()
	}
	if z.CallerReference == "" {
		z.CallerReference = z.ID
	}
	if id, ok := s.references[z.CallerReference]; ok && id != z.ID {
		return HostedZone{}, fmt.Errorf("squall: caller reference %q belongs to hosted zone %s", z.CallerReference, id)
	}
	for _, other := range s.zones {
		if other.ID == z.ID || other.Name != z.Name {
			continue
		}
		for _, v := range z.VPCs {
			if slices.Contains(other.VPCs, v) {
				return HostedZone{}, conflictingDomain(v, other.ID)
			}
		}
	}
	if !z.Private && len(z.NameServers) == 0 {
		z.NameServers = s.nameServers()
	}
	return s.store(z).clone(), nil
}
