package core

import (
	"cmp"
	"net/http"
	"time"

	"github.com/parallelworks/squall/internal/oci"
)

// defaultBootVolumeMBs is the boot volume size of an image that sets none,
// the size OCI's API reference gives as an example of an image's.
const defaultBootVolumeMBs = 47694

var (
	volumeStates = []string{"PROVISIONING", "RESTORING", "AVAILABLE", "TERMINATING", "TERMINATED", "FAULTY"}
	backupStates = []string{"CREATING", "AVAILABLE", "TERMINATING", "TERMINATED", "FAULTY", "REQUEST_RECEIVED"}
)

// Volume is a block volume.
type Volume struct {
	Resource
	AvailabilityDomain string `json:"availabilityDomain"`
	SizeInGBs          int64  `json:"sizeInGBs"`
	SizeInMBs          int64  `json:"sizeInMBs"`
	VpusPerGB          int64  `json:"vpusPerGB"`
	IsHydrated         bool   `json:"isHydrated"`
	IsAutoTuneEnabled  bool   `json:"isAutoTuneEnabled"`
}

func (v *Volume) clone() Volume {
	out := *v
	out.Resource = v.Resource.clone()
	return out
}

// BootVolume is the boot volume a launch makes for its instance.
type BootVolume struct {
	Resource
	AvailabilityDomain string `json:"availabilityDomain"`
	ImageID            string `json:"imageId"`
	SizeInGBs          int64  `json:"sizeInGBs"`
	SizeInMBs          int64  `json:"sizeInMBs"`
	VpusPerGB          int64  `json:"vpusPerGB"`
	IsHydrated         bool   `json:"isHydrated"`
	IsAutoTuneEnabled  bool   `json:"isAutoTuneEnabled"`

	// instance is the instance the boot volume boots, until it terminates.
	instance string
}

func (b *BootVolume) clone() BootVolume {
	out := *b
	out.Resource = b.Resource.clone()
	return out
}

// VolumeBackup is a backup of a block volume.
type VolumeBackup struct {
	Resource
	VolumeID            string    `json:"volumeId"`
	Type                string    `json:"type"`
	SourceType          string    `json:"sourceType"`
	SizeInGBs           int64     `json:"sizeInGBs"`
	SizeInMBs           int64     `json:"sizeInMBs"`
	TimeRequestReceived time.Time `json:"timeRequestReceived"`
}

func (b *VolumeBackup) clone() VolumeBackup {
	out := *b
	out.Resource = b.Resource.clone()
	return out
}

// BootVolumeBackup is a backup of a boot volume.
type BootVolumeBackup struct {
	Resource
	BootVolumeID        string    `json:"bootVolumeId"`
	ImageID             string    `json:"imageId"`
	Type                string    `json:"type"`
	SourceType          string    `json:"sourceType"`
	SizeInGBs           int64     `json:"sizeInGBs"`
	TimeRequestReceived time.Time `json:"timeRequestReceived"`
}

func (b *BootVolumeBackup) clone() BootVolumeBackup {
	out := *b
	out.Resource = b.Resource.clone()
	return out
}

// checkVpus checks a volume's performance units per GB: from least to 120,
// in tens.
func checkVpus(n, least int64) *oci.Error {
	if n < least || n > 120 || n%10 != 0 {
		return oci.InvalidParameter("vpusPerGB must be a multiple of 10 from %d to 120, not %d.", least, n)
	}
	return nil
}

func (s *Server) createVolume(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		CompartmentID      *string           `json:"compartmentId"`
		AvailabilityDomain *string           `json:"availabilityDomain"`
		DisplayName        *string           `json:"displayName"`
		FreeformTags       map[string]string `json:"freeformTags"`
		DefinedTags        oci.DefinedTags   `json:"definedTags"`
		SizeInGBs          *int64            `json:"sizeInGBs"`
		SizeInMBs          *int64            `json:"sizeInMBs"`
		VpusPerGB          *int64            `json:"vpusPerGB"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	compartment := deref(req.CompartmentID)
	switch {
	case compartment == "":
		return oci.Reply{}, oci.MissingParameter("compartmentId")
	case deref(req.AvailabilityDomain) == "":
		return oci.Reply{}, oci.MissingParameter("availabilityDomain")
	}
	ad, ok := s.availabilityDomain(*req.AvailabilityDomain)
	if !ok {
		return oci.Reply{}, oci.InvalidParameter("The availability domain %q does not exist.", *req.AvailabilityDomain)
	}
	gbs := int64(1024)
	switch {
	case req.SizeInMBs != nil && *req.SizeInMBs%1024 != 0:
		return oci.Reply{}, oci.InvalidParameter("sizeInMBs must be a multiple of 1024, not %d.", *req.SizeInMBs)
	case req.SizeInMBs != nil && req.SizeInGBs != nil && *req.SizeInMBs != *req.SizeInGBs*1024:
		return oci.Reply{}, oci.InvalidParameter("sizeInGBs %d and sizeInMBs %d differ.", *req.SizeInGBs, *req.SizeInMBs)
	case req.SizeInGBs != nil:
		gbs = *req.SizeInGBs
	case req.SizeInMBs != nil:
		gbs = *req.SizeInMBs / 1024
	}
	if gbs < 50 || gbs > 32768 {
		return oci.Reply{}, oci.InvalidParameter("A volume must be from 50 to 32768 GB, not %d.", gbs)
	}
	vpus := int64(10)
	if req.VpusPerGB != nil {
		if err := checkVpus(*req.VpusPerGB, 0); err != nil {
			return oci.Reply{}, err
		}
		vpus = *req.VpusPerGB
	}
	if err := s.checkCompartment(compartment); err != nil {
		return oci.Reply{}, err
	}
	if c.Check(s.policy, compartment, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	if err := s.checkTags(c, compartment, req.FreeformTags, req.DefinedTags); err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := &entry[Volume]{etag: s.etag(), val: Volume{
		Resource:           s.newResource("volume", compartment, deref(req.DisplayName), "PROVISIONING", req.FreeformTags, req.DefinedTags),
		AvailabilityDomain: ad, SizeInGBs: gbs, SizeInMBs: gbs * 1024, VpusPerGB: vpus, IsHydrated: true,
	}}
	s.volumes[e.val.ID] = e
	return beginBlock(s, c, e, "PROVISIONING"), nil
}

// beginBlock answers the create of e showing it in state, then leaves it in
// its own until the create settles AVAILABLE, or FAULTY when a fault fails
// it. The caller holds s.mu.
func beginBlock[T any, P item[T]](s *Server, c *oci.Call, e *entry[T], state string) oci.Reply {
	r := P(&e.val).common()
	creating := r.LifecycleState
	r.LifecycleState = state
	reply := oci.Reply{Status: http.StatusOK, Body: P(&e.val).clone(), ETag: e.etag}
	r.LifecycleState = creating
	e.pending.Begin(s.settleAfter, func() {
		r.LifecycleState, e.etag = "AVAILABLE", s.etag()
		if c.Fail != nil {
			r.LifecycleState = "FAULTY"
		}
	})
	return reply
}

// addBootVolume makes the boot volume of inst, which a launch from im makes,
// PROVISIONING until it settles. The caller holds s.mu.
func (s *Server) addBootVolume(inst *Instance, im Image) {
	mbs := cmp.Or(im.SizeInMBs, defaultBootVolumeMBs)
	if n := inst.SourceDetails.BootVolumeSizeInGBs; n > 0 {
		mbs = n * 1024
	}
	e := &entry[BootVolume]{etag: s.etag(), val: BootVolume{
		Resource:           s.newResource("bootvolume", inst.CompartmentID, inst.DisplayName+" (Boot Volume)", "PROVISIONING", nil, nil),
		AvailabilityDomain: inst.AvailabilityDomain, ImageID: inst.ImageID, SizeInGBs: (mbs + 1023) / 1024, SizeInMBs: mbs,
		VpusPerGB: cmp.Or(inst.SourceDetails.BootVolumeVpusPerGB, 10), IsHydrated: true, instance: inst.ID,
	}}
	inst.bootVolume = e.val.ID
	s.bootVolumes[e.val.ID] = e
	e.pending.Begin(s.settleAfter, func() { e.val.LifecycleState, e.etag = "AVAILABLE", s.etag() })
}

// observeBootVolume counts a read of a boot volume and of the instance it
// boots. The caller holds s.mu.
func (s *Server) observeBootVolume(e *entry[BootVolume]) {
	e.pending.Observe()
	if inst, ok := s.instances[e.val.instance]; ok {
		inst.pending.Observe()
	}
}

// bootVolumeOf returns the boot volume inst boots, if any. The caller holds
// s.mu.
func (s *Server) bootVolumeOf(inst *Instance) *entry[BootVolume] {
	if bv, ok := s.bootVolumes[inst.bootVolume]; ok && bv.val.instance == inst.ID {
		return bv
	}
	return nil
}

func (s *Server) createVolumeBackup(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		backupDetails
		VolumeID *string `json:"volumeId"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	typ, err := req.check("volumeId", req.VolumeID)
	if err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, err := source(s, c, s.volumes, "Volume", *req.VolumeID, req.backupDetails)
	if err != nil {
		return oci.Reply{}, err
	}
	e := &entry[VolumeBackup]{etag: s.etag(), val: VolumeBackup{
		Resource: s.newResource("volumebackup", v.val.CompartmentID, deref(req.DisplayName), "CREATING", req.FreeformTags, req.DefinedTags),
		VolumeID: v.val.ID, Type: typ, SourceType: "MANUAL", SizeInGBs: v.val.SizeInGBs, SizeInMBs: v.val.SizeInMBs,
	}}
	e.val.TimeRequestReceived = e.val.TimeCreated
	s.volumeBackups[e.val.ID] = e
	return beginBlock(s, c, e, "REQUEST_RECEIVED"), nil
}

func (s *Server) createBootVolumeBackup(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		backupDetails
		BootVolumeID *string `json:"bootVolumeId"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	typ, err := req.check("bootVolumeId", req.BootVolumeID)
	if err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bv, err := source(s, c, s.bootVolumes, "BootVolume", *req.BootVolumeID, req.backupDetails)
	if err != nil {
		return oci.Reply{}, err
	}
	e := &entry[BootVolumeBackup]{etag: s.etag(), val: BootVolumeBackup{
		Resource:     s.newResource("bootvolumebackup", bv.val.CompartmentID, deref(req.DisplayName), "CREATING", req.FreeformTags, req.DefinedTags),
		BootVolumeID: bv.val.ID, ImageID: bv.val.ImageID, Type: typ, SourceType: "MANUAL", SizeInGBs: bv.val.SizeInGBs,
	}}
	e.val.TimeRequestReceived = e.val.TimeCreated
	s.bootVolumeBackups[e.val.ID] = e
	return beginBlock(s, c, e, "REQUEST_RECEIVED"), nil
}

// backupDetails is what a create of either kind of backup takes besides the
// volume it backs up.
type backupDetails struct {
	DisplayName  *string           `json:"displayName"`
	FreeformTags map[string]string `json:"freeformTags"`
	DefinedTags  oci.DefinedTags   `json:"definedTags"`
	Type         *string           `json:"type"`
}

// check checks a backup's request, whose volume field is id, and returns its
// type.
func (d backupDetails) check(field string, id *string) (string, *oci.Error) {
	if deref(id) == "" {
		return "", oci.MissingParameter(field)
	}
	switch t := deref(d.Type); t {
	case "":
		return "INCREMENTAL", nil
	case "FULL", "INCREMENTAL":
		return t, nil
	default:
		return "", oci.InvalidParameter("Invalid type %q; it must be FULL or INCREMENTAL.", t)
	}
}

// source returns the volume id in m that a backup's create d backs up,
// checking the permissions to back it up and the backup's tags, which go in
// its compartment. The caller holds s.mu.
func source[T any, P item[T]](s *Server, c *oci.Call, m map[string]*entry[T], kind, id string, d backupDetails) (*entry[T], *oci.Error) {
	e, ok := m[id]
	if !ok || P(&e.val).common().LifecycleState == "TERMINATED" {
		return nil, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return nil, refused()
	}
	r := P(&e.val).common()
	if err := s.checkTags(c, r.CompartmentID, d.FreeformTags, d.DefinedTags); err != nil {
		return nil, err
	}
	if r.LifecycleState != "AVAILABLE" {
		return nil, notAvailable(kind, id, r.LifecycleState)
	}
	return e, nil
}

func (s *Server) getVolume(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(s, c, s.volumes, observeSelf)
}

func (s *Server) getBootVolume(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(s, c, s.bootVolumes, s.observeBootVolume)
}

func (s *Server) getVolumeBackup(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(s, c, s.volumeBackups, observeSelf)
}

func (s *Server) getBootVolumeBackup(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(s, c, s.bootVolumeBackups, observeSelf)
}

func (s *Server) listVolumes(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if q.Has("volumeGroupId") || q.Has("clusterPlacementGroupId") {
		return oci.Reply{}, oci.InvalidParameter("squall: volume groups and cluster placement groups are not supported.")
	}
	lq, err := parseList(c, volumeStates, "availabilityDomain")
	if err != nil {
		return oci.Reply{}, err
	}
	ad := q.Get("availabilityDomain")
	s.mu.Lock()
	defer s.mu.Unlock()
	return list(s, c, lq, s.volumes, observeSelf, func(v *Volume) bool { return ad == "" || equalFold(v.AvailabilityDomain, ad) })
}

func (s *Server) listBootVolumes(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if q.Has("volumeGroupId") {
		return oci.Reply{}, oci.InvalidParameter("squall: volume groups are not supported.")
	}
	lq, err := parseList(c, nil, "availabilityDomain")
	if err != nil {
		return oci.Reply{}, err
	}
	ad := q.Get("availabilityDomain")
	s.mu.Lock()
	defer s.mu.Unlock()
	return list(s, c, lq, s.bootVolumes, s.observeBootVolume, func(b *BootVolume) bool { return ad == "" || equalFold(b.AvailabilityDomain, ad) })
}

func (s *Server) listVolumeBackups(c *oci.Call) (oci.Reply, *oci.Error) {
	return listBackups(s, c, s.volumeBackups, "volumeId", "sourceVolumeBackupId", func(b *VolumeBackup) string { return b.VolumeID })
}

func (s *Server) listBootVolumeBackups(c *oci.Call) (oci.Reply, *oci.Error) {
	return listBackups(s, c, s.bootVolumeBackups, "bootVolumeId", "sourceBootVolumeBackupId", func(b *BootVolumeBackup) string { return b.BootVolumeID })
}

// listBackups answers a list of the backups in m, which takes a filter by
// the volume each backs up, named by param, and one by the backup it was
// copied from, named by copied, which is not supported.
func listBackups[T any, P item[T]](s *Server, c *oci.Call, m map[string]*entry[T], param, copied string, of func(*T) string) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if q.Has(copied) {
		return oci.Reply{}, oci.InvalidParameter("squall: backup copies are not supported.")
	}
	lq, err := parseList(c, backupStates, param)
	if err != nil {
		return oci.Reply{}, err
	}
	volume := q.Get(param)
	s.mu.Lock()
	defer s.mu.Unlock()
	return list[T, P](s, c, lq, m, observeSelf, func(b *T) bool { return volume == "" || of(b) == volume })
}

// tagUpdate is the body of an update of a volume, boot volume or backup:
// its display name and tags.
type tagUpdate struct {
	DisplayName  *string           `json:"displayName"`
	FreeformTags map[string]string `json:"freeformTags"`
	DefinedTags  oci.DefinedTags   `json:"definedTags"`
}

func (s *Server) updateVolume(c *oci.Call) (oci.Reply, *oci.Error) {
	return updateBlock(s, c, s.volumes, "Volume")
}

func (s *Server) updateBootVolume(c *oci.Call) (oci.Reply, *oci.Error) {
	return updateBlock(s, c, s.bootVolumes, "BootVolume")
}

func (s *Server) updateVolumeBackup(c *oci.Call) (oci.Reply, *oci.Error) {
	return updateBlock(s, c, s.volumeBackups, "VolumeBackup")
}

func (s *Server) updateBootVolumeBackup(c *oci.Call) (oci.Reply, *oci.Error) {
	return updateBlock(s, c, s.bootVolumeBackups, "BootVolumeBackup")
}

// updateBlock answers an update of the display name and tags of the resource
// the call's path names in m.
func updateBlock[T any, P item[T]](s *Server, c *oci.Call, m map[string]*entry[T], kind string) (oci.Reply, *oci.Error) {
	var req tagUpdate
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	id := c.R.PathValue("id")
	if err := s.checkTags(c, id, req.FreeformTags, req.DefinedTags); err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := m[id]
	if !ok || P(&e.val).common().LifecycleState == "TERMINATED" {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	if err := c.IfMatch(e.etag); err != nil {
		return oci.Reply{}, err
	}
	r := P(&e.val).common()
	if r.LifecycleState == "TERMINATING" {
		return oci.Reply{}, terminating(kind, id)
	}
	if req.DisplayName != nil {
		r.DisplayName = *req.DisplayName
	}
	updateTags(r, req.FreeformTags, req.DefinedTags)
	e.etag = s.etag()
	return oci.Reply{Status: http.StatusOK, Body: P(&e.val).clone(), ETag: e.etag}, nil
}

func (s *Server) deleteVolume(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return remove(s, c, s.volumes, "Volume", independent, ended(s, s.volumes))
}

func (s *Server) deleteBootVolume(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return remove(s, c, s.bootVolumes, "BootVolume", func(b *BootVolume) (string, string) {
		if b.instance != "" {
			return "Instance", b.instance
		}
		return "", ""
	}, ended(s, s.bootVolumes))
}

func (s *Server) deleteVolumeBackup(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return remove(s, c, s.volumeBackups, "VolumeBackup", independent, ended(s, s.volumeBackups))
}

func (s *Server) deleteBootVolumeBackup(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return remove(s, c, s.bootVolumeBackups, "BootVolumeBackup", independent, ended(s, s.bootVolumeBackups))
}

func independent[T any](*T) (string, string) { return "", "" }

// ended returns what finishes the delete of a resource in m: it is
// TERMINATED, and listed until it ages out. The caller holds s.mu.
func ended[T any, P item[T]](s *Server, m map[string]*entry[T]) func(string) {
	return func(id string) {
		if e, ok := m[id]; ok {
			end[T, P](s, e)
		}
	}
}

// end makes e TERMINATED, listed until it ages out. The caller holds s.mu.
func end[T any, P item[T]](s *Server, e *entry[T]) {
	P(&e.val).common().LifecycleState, e.etag, e.gone = "TERMINATED", s.etag(), s.now()
}

// Volumes returns every block volume, sorted by OCID, as a get would show it
// now.
func (s *Server) Volumes() []Volume { return snapshot(s, s.volumes) }

// BootVolumes returns every boot volume, sorted by OCID, as a get would show
// it now.
func (s *Server) BootVolumes() []BootVolume { return snapshot(s, s.bootVolumes) }

// VolumeBackups returns every volume backup, sorted by OCID, as a get would
// show it now.
func (s *Server) VolumeBackups() []VolumeBackup { return snapshot(s, s.volumeBackups) }

// BootVolumeBackups returns every boot volume backup, sorted by OCID, as a
// get would show it now.
func (s *Server) BootVolumeBackups() []BootVolumeBackup { return snapshot(s, s.bootVolumeBackups) }
