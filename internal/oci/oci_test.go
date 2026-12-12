package oci_test

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/oci"
)

type keys map[string]*rsa.PublicKey

func (k keys) PublicKey(id string) (*rsa.PublicKey, bool) { p, ok := k[id]; return p, ok }

func TestSignaturesVerify(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	id := oci.KeyID("ocid1.tenancy.oc1..t", "ocid1.user.oc1..u", oci.Fingerprint(&key.PublicKey))
	svc := oci.NewService("/v/", nil, keys{id: &key.PublicKey}, time.Now)
	var got oci.Principal
	svc.Handle(oci.Route{Pattern: "POST /v/things", Method: "test.things.create", Handle: func(c *oci.Call) (oci.Reply, *oci.Error) {
		got = c.Principal
		return oci.Reply{Status: http.StatusOK, Body: map[string]string{"body": string(c.Body)}}, nil
	}})
	sign := func(k *rsa.PrivateKey, keyID string, tamper func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://example.com/v/things?a=1", strings.NewReader(`{"x":1}`))
		if err := oci.Sign(r, keyID, k); err != nil {
			t.Fatal(err)
		}
		if tamper != nil {
			tamper(r)
		}
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, r)
		return rec
	}
	if rec := sign(key, id, nil); rec.Code != http.StatusOK || got.User != "ocid1.user.oc1..u" || rec.Header().Get("opc-request-id") == "" {
		t.Fatalf("signed = %d %s %+v", rec.Code, rec.Body, got)
	}
	for name, tc := range map[string]struct {
		key    *rsa.PrivateKey
		keyID  string
		tamper func(*http.Request)
	}{
		"another key":         {other, id, nil},
		"an unknown key ID":   {key, "t/u/aa:bb", nil},
		"a malformed key ID":  {key, "nope", nil},
		"a changed body":      {key, id, func(r *http.Request) { r.Body = http.NoBody; r.ContentLength = 0 }},
		"a changed query":     {key, id, func(r *http.Request) { r.URL.RawQuery = "a=2"; r.RequestURI = r.URL.RequestURI() }},
		"a changed date":      {key, id, func(r *http.Request) { r.Header.Set("Date", "Mon, 01 Jan 2024 00:00:00 GMT") }},
		"no authorization":    {key, id, func(r *http.Request) { r.Header.Del("Authorization") }},
		"basic authorization": {key, id, func(r *http.Request) { r.Header.Set("Authorization", "Basic Zm9vOmJhcg==") }},
		"an unsigned body": {key, id, func(r *http.Request) {
			r.Header.Set("Authorization", strings.Replace(r.Header.Get("Authorization"), " content-length content-type x-content-sha256", "", 1))
		}},
	} {
		rec := sign(tc.key, tc.keyID, tc.tamper)
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusUnauthorized || body["code"] != "NotAuthenticated" {
			t.Errorf("%s = %d %s, want 401 NotAuthenticated", name, rec.Code, rec.Body)
		}
	}
}

func TestParseSignature(t *testing.T) {
	sig, err := oci.ParseSignature(`Signature version="1",headers="date (request-target) host",keyId="t/u/f",algorithm="rsa-sha256",signature="YWJj"`)
	if err != nil || sig.KeyID != "t/u/f" || !slices.Equal(sig.Headers, []string{"date", "(request-target)", "host"}) || string(sig.Value) != "abc" {
		t.Fatalf("ParseSignature = %+v, %v", sig, err)
	}
	for _, h := range []string{
		`Signature keyId="t/u/f",algorithm="hmac-sha256",signature="YWJj"`,
		`Signature keyId="t/u/f",algorithm="rsa-sha256"`,
		`Signature version="2",keyId="t/u/f",algorithm="rsa-sha256",signature="YWJj"`,
		`Signature keyId=t/u/f`,
		`Bearer abc`,
	} {
		if _, err := oci.ParseSignature(h); err == nil {
			t.Errorf("ParseSignature(%s) succeeded", h)
		}
	}
}

func TestPagesSkipNothingWhenItemsGo(t *testing.T) {
	type item struct{ id, name string }
	var items []item
	for i := range 7 {
		items = append(items, item{fmt.Sprint("id-", i), fmt.Sprint("n", 6-i)})
	}
	key := func(it item) oci.Key { return oci.Key{Name: it.name, ID: it.id} }
	order := oci.Order{ByName: true}
	page, err := oci.ParsePage(url.Values{"limit": {"3"}}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	first, next := oci.Paginate(items, key, order, page)
	if len(first) != 3 || first[0].name != "n0" || next == "" {
		t.Fatalf("first page = %v %q", first, next)
	}
	items = slices.DeleteFunc(items, func(it item) bool { return it.name == "n3" || it.name == "n1" })
	page, err = oci.ParsePage(url.Values{"limit": {"3"}, "page": {next}}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	second, next := oci.Paginate(items, key, order, page)
	var names []string
	for _, it := range second {
		names = append(names, it.name)
	}
	if strings.Join(names, ",") != "n4,n5,n6" || next != "" {
		t.Errorf("second page = %v %q", names, next)
	}
	for _, q := range []url.Values{{"limit": {"0"}}, {"limit": {"x"}}, {"page": {"!!"}}} {
		if _, err := oci.ParsePage(q, 1000); err == nil || err.Status != http.StatusBadRequest {
			t.Errorf("ParsePage(%v) = %v, want 400", q, err)
		}
	}
}

func TestOrderSortsTimesNewestFirst(t *testing.T) {
	o, err := oci.ParseOrder(url.Values{}, []string{"TIMECREATED", "DISPLAYNAME"}, "DISPLAYNAME")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if o.Compare(oci.Key{Time: now, ID: "a"}, oci.Key{Time: now.Add(-time.Second), ID: "b"}) >= 0 {
		t.Error("an older item sorts first")
	}
	o, err = oci.ParseOrder(url.Values{"sortBy": {"DISPLAYNAME"}, "sortOrder": {"DESC"}}, []string{"TIMECREATED", "DISPLAYNAME"}, "DISPLAYNAME")
	if err != nil || o.Compare(oci.Key{Name: "a", ID: "1"}, oci.Key{Name: "b", ID: "2"}) <= 0 {
		t.Errorf("DISPLAYNAME DESC = %+v, %v", o, err)
	}
	if _, err := oci.ParseOrder(url.Values{"sortOrder": {"UP"}}, []string{"TIMECREATED"}); err == nil {
		t.Error("sortOrder UP was taken")
	}
}

func TestPendingFinishesAfterReads(t *testing.T) {
	var p oci.Pending
	done := 0
	p.Begin(2, func() { done++ })
	p.Observe()
	p.Observe()
	if done != 0 || !p.Active() {
		t.Fatalf("after two reads: done %d", done)
	}
	p.Observe()
	if done != 1 || p.Active() {
		t.Fatalf("after three reads: done %d", done)
	}
	p.Begin(-1, func() { done++ })
	for range 10 {
		p.Observe()
	}
	if done != 1 {
		t.Fatal("a change held for Settle finished on a read")
	}
	p.Begin(0, func() { done += 10 })
	if done != 12 {
		t.Errorf("done = %d: a new change finishes the one in progress first, then itself", done)
	}
}

func TestFaultErrorsUseOCICodes(t *testing.T) {
	for _, tc := range []struct {
		f    fault.Fault
		code string
	}{
		{fault.Unavailable(), "ServiceUnavailable"},
		{fault.RateLimited(), "TooManyRequests"},
		{fault.FailAfter(http.StatusInternalServerError), "InternalServerError"},
		{fault.Reject(http.StatusConflict, "incorrectState"), "IncorrectState"},
	} {
		if e := oci.FaultError(tc.f); e.Code != tc.code {
			t.Errorf("FaultError(%s) = %s, want %s", tc.f, e.Code, tc.code)
		}
	}
}
