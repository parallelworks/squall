package identity_test

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/parallelworks/squall/internal/oci"
	"github.com/parallelworks/squall/oci/identity"
)

// A tenancy whose availability domains carry its own prefix, and a request
// signed with the API key registered for a user. Real tests point the OCI Go
// SDK's IdentityClient at the server, as the sdktest module shows.
func Example() {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	s := identity.New(
		identity.WithTenancy("ocid1.tenancy.oc1..example"),
		identity.WithAvailabilityDomains("Uocm:US-ASHBURN-AD-1", "Uocm:US-ASHBURN-AD-2"),
	)
	fingerprint := s.AddAPIKey("ocid1.user.oc1..alice", &key.PublicKey)
	srv := httptest.NewServer(s)
	defer srv.Close()

	r, _ := http.NewRequest(http.MethodGet, srv.URL+"/20160918/availabilityDomains?compartmentId="+s.Tenancy(), nil)
	_ = oci.Sign(r, oci.KeyID(s.Tenancy(), "ocid1.user.oc1..alice", fingerprint), key)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer resp.Body.Close()
	var ads []struct{ Name string }
	_ = json.NewDecoder(resp.Body).Decode(&ads)
	fmt.Println(resp.StatusCode)
	for _, ad := range ads {
		fmt.Println(ad.Name)
	}
	// Output:
	// 200
	// Uocm:US-ASHBURN-AD-1
	// Uocm:US-ASHBURN-AD-2
}
