package arm_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/azure/arm"
)

func imageNames(items []*armcompute.VirtualMachineImageResource) []string {
	var out []string
	for _, it := range items {
		out = append(out, *it.Name)
	}
	return out
}

func seedImages(s *arm.Server) {
	for _, v := range []string{"1.9.0", "1.10.0", "1.2.0"} {
		s.PutImage(arm.MarketplaceImage{
			Location: "East US", Publisher: "vendor", Offer: "appliance", SKU: "standard", Version: v,
			Plan:   &arm.ImagePlan{Publisher: "vendor", Name: "standard", Product: "appliance"},
			OSType: "Linux", OSDiskSizeGB: 64, HyperVGeneration: "V2",
			Features: map[string]string{"SecurityType": "TrustedLaunchSupported", "IsAcceleratedNetworkSupported": "True"},
		})
	}
	s.PutImage(arm.MarketplaceImage{Location: "eastus", Publisher: "Canonical", Offer: "ubuntu-24_04-lts", SKU: "server", Version: "24.04.202411030"})
	s.PutImage(arm.MarketplaceImage{Location: "eastus", Publisher: "Canonical", Offer: "ubuntu-24_04-lts", SKU: "minimal", Version: "24.04.202411030"})
	s.PutImage(arm.MarketplaceImage{Location: "westus", Publisher: "Canonical", Offer: "ubuntu-24_04-lts", SKU: "server", Version: "24.04.202501010"})
}

func TestMarketplaceImageLatestAndPlan(t *testing.T) {
	c := setup(t)
	seedImages(c.server)
	latest, err := c.vmImages.List(t.Context(), location, "vendor", "appliance", "standard", &armcompute.VirtualMachineImagesClientListOptions{
		Top: new(int32(1)), Orderby: new("name desc"),
	})
	if err != nil || !slices.Equal(imageNames(latest.VirtualMachineImageResourceArray), []string{"1.10.0"}) {
		t.Fatalf("latest version = %v, %v", imageNames(latest.VirtualMachineImageResourceArray), err)
	}
	all, err := c.vmImages.List(t.Context(), location, "VENDOR", "appliance", "standard", nil)
	if err != nil || !slices.Equal(imageNames(all.VirtualMachineImageResourceArray), []string{"1.2.0", "1.9.0", "1.10.0"}) {
		t.Fatalf("versions = %v, %v", imageNames(all.VirtualMachineImageResourceArray), err)
	}
	wantID := "/Subscriptions/" + subscription + "/Providers/Microsoft.Compute/Locations/eastus/Publishers/vendor/ArtifactTypes/VMImage/Offers/appliance/Skus/standard/Versions/1.2.0"
	if r := all.VirtualMachineImageResourceArray[0]; *r.ID != wantID || *r.Location != location {
		t.Fatalf("version entry = %s in %s", *r.ID, *r.Location)
	}
	got, err := c.vmImages.Get(t.Context(), location, "vendor", "appliance", "standard", "1.10.0", nil)
	if err != nil {
		t.Fatal(err)
	}
	p := got.Properties
	if *p.Plan.Name != "standard" || *p.Plan.Product != "appliance" || *p.Plan.Publisher != "vendor" ||
		*p.OSDiskImage.OperatingSystem != armcompute.OperatingSystemTypesLinux || *p.HyperVGeneration != armcompute.HyperVGenerationTypesV2 ||
		*p.Architecture != armcompute.ArchitectureTypesX64 || len(p.Features) != 2 || *p.Features[0].Name != "IsAcceleratedNetworkSupported" || *got.Name != "1.10.0" {
		t.Fatalf("image = %+v", got.VirtualMachineImage)
	}
	free, err := c.vmImages.Get(t.Context(), location, "Canonical", "ubuntu-24_04-lts", "server", "24.04.202411030", nil)
	if err != nil || free.Properties.Plan != nil {
		t.Fatalf("an image without a plan = %+v, %v", free.Properties, err)
	}
}

func TestMarketplaceImagesNotFound(t *testing.T) {
	c := setup(t)
	seedImages(c.server)
	for name, call := range map[string]func() error{
		"unknown version": func() error {
			_, err := c.vmImages.Get(t.Context(), location, "vendor", "appliance", "standard", "9.9.9", nil)
			return err
		},
		"latest, which only a VM's image reference resolves": func() error {
			_, err := c.vmImages.Get(t.Context(), location, "vendor", "appliance", "standard", "latest", nil)
			return err
		},
		"another location": func() error {
			_, err := c.vmImages.Get(t.Context(), "westus", "vendor", "appliance", "standard", "1.2.0", nil)
			return err
		},
		"versions of an unknown SKU": func() error {
			_, err := c.vmImages.List(t.Context(), location, "vendor", "appliance", "premium", nil)
			return err
		},
		"SKUs of an unknown offer": func() error {
			_, err := c.vmImages.ListSKUs(t.Context(), location, "vendor", "nothing", nil)
			return err
		},
		"offers of an unknown publisher": func() error {
			_, err := c.vmImages.ListOffers(t.Context(), location, "nobody", nil)
			return err
		},
	} {
		if err := call(); status(err) != http.StatusNotFound || code(err) != "NotFound" {
			t.Errorf("%s = %v", name, err)
		}
	}
	if _, err := c.vmImages.List(t.Context(), location, "vendor", "appliance", "standard", &armcompute.VirtualMachineImagesClientListOptions{
		Orderby: new("publishedDate desc"),
	}); status(err) != http.StatusBadRequest {
		t.Errorf("an $orderby the server does not model = %v", err)
	}
}

func TestMarketplaceImageHierarchy(t *testing.T) {
	c := setup(t)
	seedImages(c.server)
	publishers, err := c.vmImages.ListPublishers(t.Context(), location, nil)
	if err != nil || !slices.Equal(imageNames(publishers.VirtualMachineImageResourceArray), []string{"Canonical", "vendor"}) {
		t.Fatalf("publishers = %v, %v", imageNames(publishers.VirtualMachineImageResourceArray), err)
	}
	offers, err := c.vmImages.ListOffers(t.Context(), location, "canonical", nil)
	if err != nil || !slices.Equal(imageNames(offers.VirtualMachineImageResourceArray), []string{"ubuntu-24_04-lts"}) {
		t.Fatalf("offers = %v, %v", imageNames(offers.VirtualMachineImageResourceArray), err)
	}
	skus, err := c.vmImages.ListSKUs(t.Context(), location, "Canonical", "ubuntu-24_04-lts", nil)
	if err != nil || !slices.Equal(imageNames(skus.VirtualMachineImageResourceArray), []string{"minimal", "server"}) {
		t.Fatalf("skus = %v, %v", imageNames(skus.VirtualMachineImageResourceArray), err)
	}
	none, err := c.vmImages.ListPublishers(t.Context(), "centralus", nil)
	if err != nil || len(none.VirtualMachineImageResourceArray) != 0 {
		t.Fatalf("publishers where there are none = %v, %v", imageNames(none.VirtualMachineImageResourceArray), err)
	}
}

func TestMarketplaceImageReadNeedsItsAction(t *testing.T) {
	const read = "Microsoft.Compute/locations/publishers/artifacttypes/offers/skus/versions/read"
	c := setup(t, arm.WithPolicy(access.Allow("Microsoft.Compute/skus/read")))
	seedImages(c.server)
	if _, err := c.vmImages.Get(t.Context(), location, "vendor", "appliance", "standard", "1.2.0", nil); code(err) != "AuthorizationFailed" {
		t.Fatalf("a get without %s = %v", read, err)
	}
	c = setup(t, arm.WithPolicy(access.Allow(read)))
	seedImages(c.server)
	if _, err := c.vmImages.List(t.Context(), location, "vendor", "appliance", "standard", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.vmImages.Get(t.Context(), location, "vendor", "appliance", "standard", "1.2.0", nil); err != nil {
		t.Fatal(err)
	}
}
