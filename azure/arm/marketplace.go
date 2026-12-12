package arm

import (
	"cmp"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// MarketplaceImage is a version of a VM image published in Azure
// Marketplace, in one location, such as Canonical's ubuntu-24_04-lts offer,
// SKU server, version 24.04.202411030, in eastus.
type MarketplaceImage struct {
	Location  string
	Publisher string
	Offer     string
	SKU       string
	Version   string
	// Plan is the purchase plan a VM made from the image must name, or nil
	// for an image that has none.
	Plan *ImagePlan
	// OSType is its OS disk's operating system, Linux unless set, and
	// OSDiskSizeGB its size, 30 unless set.
	OSType       string
	OSDiskSizeGB int
	// HyperVGeneration is V1 unless set, and Architecture x64.
	HyperVGeneration string
	Architecture     string
	// Features are its features by name, such as SecurityType or
	// IsAcceleratedNetworkSupported, with values as Azure writes them.
	Features map[string]string
}

// ImagePlan is the purchase plan of a Marketplace image.
type ImagePlan struct {
	Publisher, Name, Product string
}

// PutImage adds a Marketplace image version to those the server lists, or
// replaces the one in its location with the same publisher, offer, SKU and
// version. The server lists none until it is given some.
func (s *Server) PutImage(img MarketplaceImage) {
	img.Location = normalizeLocation(img.Location)
	img.Features = maps.Clone(img.Features)
	if img.Plan != nil {
		img.Plan = new(*img.Plan)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.images[key(strings.Join([]string{img.Location, img.Publisher, img.Offer, img.SKU, img.Version}, "/"))] = img
}

func (s *Server) registerImageRoutes() {
	const action = "Microsoft.Compute/locations/publishers/"
	publishers := sub + "/providers/Microsoft.Compute/locations/{loc}/publishers"
	offers := publishers + "/{publisher}/artifacttypes/vmimage/offers"
	skus := offers + "/{offer}/skus"
	versions := skus + "/{sku}/versions"
	s.add("GET", publishers, action+"read", false, s.listImageLevel(imagePublisher))
	s.add("GET", offers, action+"artifacttypes/offers/read", false, s.listImageLevel(imageOffer))
	s.add("GET", skus, action+"artifacttypes/offers/skus/read", false, s.listImageLevel(imageSKU))
	s.add("GET", versions, action+"artifacttypes/offers/skus/versions/read", false, s.listImageVersions)
	s.add("GET", versions+"/{version}", action+"artifacttypes/offers/skus/versions/read", false, s.getImage)
}

// imageLevel is a level of the Marketplace image hierarchy, from publishers
// down to versions.
type imageLevel int

const (
	imagePublisher imageLevel = iota
	imageOffer
	imageSKU
	imageVersion
)

// path returns the names of img down to level l.
func (img MarketplaceImage) path(l imageLevel) []string {
	return []string{img.Publisher, img.Offer, img.SKU, img.Version}[:l+1]
}

// imageID is the ID Azure gives the image hierarchy entry names leads to, in
// the capitalized form Azure writes it.
func imageID(sub, location string, names []string) string {
	var b strings.Builder
	b.WriteString("/Subscriptions/" + sub + "/Providers/Microsoft.Compute/Locations/" + location)
	for i, n := range names {
		b.WriteString("/" + []string{"Publishers", "ArtifactTypes/VMImage/Offers", "Skus", "Versions"}[i] + "/" + n)
	}
	return b.String()
}

// imagesUnder returns the images in the call's location under the publisher,
// offer and SKU its path names, down to level l. The caller holds s.mu.
func (s *Server) imagesUnder(c *call, l imageLevel) []MarketplaceImage {
	want := []string{c.val("publisher"), c.val("offer"), c.val("sku")}[:l]
	location := normalizeLocation(c.val("loc"))
	var out []MarketplaceImage
	for _, img := range s.images {
		if img.Location == location && slices.EqualFunc(img.path(l)[:l], want, strings.EqualFold) {
			out = append(out, img)
		}
	}
	return out
}

func imageNotFound() *apiError {
	return newError(http.StatusNotFound, "NotFound", "Artifact: VMImage was not found.")
}

// listImageLevel lists the publishers in a location, a publisher's offers or
// an offer's SKUs, ordered by name.
func (s *Server) listImageLevel(l imageLevel) handler {
	return func(c *call) (*reply, *apiError) {
		s.mu.Lock()
		defer s.mu.Unlock()
		images := s.imagesUnder(c, l)
		if len(images) == 0 && l > imagePublisher {
			return nil, imageNotFound()
		}
		seen := map[string][]string{}
		for _, img := range images {
			names := img.path(l)
			if k := key(names[l]); seen[k] == nil {
				seen[k] = names
			}
		}
		location := normalizeLocation(c.val("loc"))
		out := make([]any, 0, len(seen))
		for _, k := range slices.Sorted(maps.Keys(seen)) {
			names := seen[k]
			out = append(out, map[string]any{"location": location, "name": names[l], "id": imageID(c.val("sub"), location, names)})
		}
		return ok(encode(out)), nil
	}
}

// listImageVersions lists an SKU's versions, in version order unless
// $orderby is name desc, and at most $top of them.
func (s *Server) listImageVersions(c *call) (*reply, *apiError) {
	q := c.r.URL.Query()
	for _, name := range []string{"$filter", "$expand"} {
		if q.Has(name) {
			return nil, unsupported("the %s parameter is not supported on a list of image versions", name)
		}
	}
	desc := false
	switch o := strings.Join(strings.Fields(strings.ToLower(c.query("$orderby"))), " "); o {
	case "", "name", "name asc":
	case "name desc":
		desc = true
	default:
		return nil, unsupported("the $orderby '%s' is not supported; use name, name asc or name desc", c.query("$orderby"))
	}
	top, err := parseTop(c)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	images := s.imagesUnder(c, imageVersion)
	if len(images) == 0 {
		return nil, imageNotFound()
	}
	slices.SortFunc(images, func(a, b MarketplaceImage) int {
		if desc {
			a, b = b, a
		}
		return compareVersions(a.Version, b.Version)
	})
	images = firstN(images, top)
	out := make([]any, 0, len(images))
	for _, img := range images {
		out = append(out, map[string]any{"location": img.Location, "name": img.Version, "id": imageID(c.val("sub"), img.Location, img.path(imageVersion))})
	}
	return ok(encode(out)), nil
}

// compareVersions orders image versions by their dot-separated parts,
// comparing parts that are both numbers as numbers.
func compareVersions(a, b string) int {
	ap, bp := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(ap), len(bp)) {
		x, xerr := strconv.ParseUint(ap[i], 10, 64)
		y, yerr := strconv.ParseUint(bp[i], 10, 64)
		c := cmp.Compare(ap[i], bp[i])
		if xerr == nil && yerr == nil {
			c = cmp.Compare(x, y)
		}
		if c != 0 {
			return c
		}
	}
	return cmp.Compare(len(ap), len(bp))
}

// getImage answers one image version. Azure resolves latest only in a VM's
// image reference, so a get of version latest finds none.
func (s *Server) getImage(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, img := range s.imagesUnder(c, imageVersion) {
		if strings.EqualFold(img.Version, c.val("version")) {
			return ok200(renderImage(c.val("sub"), img)), nil
		}
	}
	return nil, imageNotFound()
}

func renderImage(sub string, img MarketplaceImage) map[string]any {
	props := map[string]any{
		"osDiskImage":                  map[string]any{"operatingSystem": cmp.Or(img.OSType, "Linux"), "sizeInGb": cmp.Or(img.OSDiskSizeGB, 30)},
		"dataDiskImages":               []any{},
		"automaticOSUpgradeProperties": map[string]any{"automaticOSUpgradeSupported": false},
		"hyperVGeneration":             cmp.Or(img.HyperVGeneration, "V1"),
		"architecture":                 cmp.Or(img.Architecture, "x64"),
		"imageDeprecationStatus":       map[string]any{"imageState": "Active"},
	}
	if p := img.Plan; p != nil {
		props["plan"] = map[string]any{"publisher": p.Publisher, "name": p.Name, "product": p.Product}
	}
	if len(img.Features) > 0 {
		features := make([]any, 0, len(img.Features))
		for _, name := range slices.Sorted(maps.Keys(img.Features)) {
			features = append(features, map[string]any{"name": name, "value": img.Features[name]})
		}
		props["features"] = features
	}
	return map[string]any{
		"properties": props, "location": img.Location, "name": img.Version,
		"id": imageID(sub, img.Location, img.path(imageVersion)),
	}
}
