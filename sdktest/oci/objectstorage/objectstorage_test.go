package objectstorage_test

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oracle/oci-go-sdk/v65/common"
	"github.com/oracle/oci-go-sdk/v65/objectstorage"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	ociidentity "github.com/parallelworks/squall/oci/identity"
	ociobjectstorage "github.com/parallelworks/squall/oci/objectstorage"
	"github.com/parallelworks/squall/sdktest/internal/ocienv"
)

func setup(t *testing.T, o ocienv.Options) (*ocienv.Env, objectstorage.ObjectStorageClient, string) {
	t.Helper()
	e := ocienv.Start(t, o)
	c := e.ObjectStorageClient(t)
	c.SetRegion(ocienv.Region)
	ns, err := c.GetNamespace(t.Context(), objectstorage.GetNamespaceRequest{})
	if err != nil {
		t.Fatalf("get namespace: %v", err)
	}
	return e, c, *ns.Value
}

func serviceError(t *testing.T, err error, status int, code string) common.ServiceError {
	t.Helper()
	se, ok := common.IsServiceError(err)
	if !ok || se.GetHTTPStatusCode() != status || se.GetCode() != code {
		t.Fatalf("err = %v, want %d %s", err, status, code)
	}
	return se
}

func createBucket(t *testing.T, c objectstorage.ObjectStorageClient, ns, name string, tags map[string]string) error {
	t.Helper()
	_, err := c.CreateBucket(t.Context(), objectstorage.CreateBucketRequest{
		NamespaceName: &ns, Name: &name, CompartmentId: new(ocienv.Compartment), FreeformTags: tags,
		PublicAccessType: objectstorage.CreateBucketDetailsPublicAccessTypeNopublicaccess,
	})
	return err
}

func putObject(t *testing.T, c objectstorage.ObjectStorageClient, ns, bucket, name, data string) {
	t.Helper()
	if _, err := c.PutObject(t.Context(), objectstorage.PutObjectRequest{
		NamespaceName: &ns, BucketName: &bucket, ObjectName: &name, ContentLength: new(int64(len(data))),
		PutObjectBody: io.NopCloser(strings.NewReader(data)),
	}); err != nil {
		t.Fatalf("put %s: %v", name, err)
	}
}

func TestABucketIsEmptiedAcrossPagesThenDeleted(t *testing.T) {
	_, c, ns := setup(t, ocienv.Options{})
	ctx := t.Context()
	bucket := "results"
	tags := map[string]string{"team": "s-1", "cost-center": "d-1"}
	if err := createBucket(t, c, ns, bucket, tags); err != nil {
		t.Fatalf("create: %v", err)
	}
	serviceError(t, createBucket(t, c, ns, bucket, tags), http.StatusConflict, "BucketAlreadyExists")
	got, err := c.GetBucket(ctx, objectstorage.GetBucketRequest{NamespaceName: &ns, BucketName: &bucket})
	if err != nil || got.FreeformTags["team"] != "s-1" || got.ETag == nil || *got.CreatedBy != ocienv.User || got.PublicAccessType != objectstorage.BucketPublicAccessTypeNopublicaccess {
		t.Fatalf("get = %+v, %v", got.Bucket, err)
	}
	for i := range 5 {
		putObject(t, c, ns, bucket, fmt.Sprintf("out/%d.log", i), "line\n")
	}
	for i := range 3 {
		if _, err := c.CreatePreauthenticatedRequest(ctx, objectstorage.CreatePreauthenticatedRequestRequest{
			NamespaceName: &ns, BucketName: &bucket, Name: new(fmt.Sprint("par-", i)),
			AccessType:  objectstorage.CreatePreauthenticatedRequestDetailsAccessTypeAnyobjectread,
			TimeExpires: &common.SDKTime{Time: time.Now().Add(time.Hour)},
		}); err != nil {
			t.Fatalf("create PAR: %v", err)
		}
	}
	_, err = c.DeleteBucket(ctx, objectstorage.DeleteBucketRequest{NamespaceName: &ns, BucketName: &bucket})
	serviceError(t, err, http.StatusConflict, "PreauthenticatedRequestStillExists")

	pars := objectstorage.ListPreauthenticatedRequestsRequest{NamespaceName: &ns, BucketName: &bucket, Limit: new(2)}
	for {
		resp, err := c.ListPreauthenticatedRequests(ctx, pars)
		if err != nil {
			t.Fatalf("list PARs: %v", err)
		}
		for _, p := range resp.Items {
			if _, err := c.DeletePreauthenticatedRequest(ctx, objectstorage.DeletePreauthenticatedRequestRequest{NamespaceName: &ns, BucketName: &bucket, ParId: p.Id}); err != nil {
				t.Fatalf("delete PAR %s: %v", *p.Name, err)
			}
		}
		if resp.OpcNextPage == nil {
			break
		}
		pars.Page = resp.OpcNextPage
	}
	_, err = c.DeleteBucket(ctx, objectstorage.DeleteBucketRequest{NamespaceName: &ns, BucketName: &bucket})
	serviceError(t, err, http.StatusConflict, "BucketNotEmpty")

	deleted := 0
	var start *string
	for {
		resp, err := c.ListObjects(ctx, objectstorage.ListObjectsRequest{NamespaceName: &ns, BucketName: &bucket, Start: start, Limit: new(2)})
		if err != nil {
			t.Fatalf("list objects: %v", err)
		}
		for _, o := range resp.Objects {
			if _, err := c.DeleteObject(ctx, objectstorage.DeleteObjectRequest{NamespaceName: &ns, BucketName: &bucket, ObjectName: o.Name}); err != nil {
				t.Fatalf("delete %s: %v", *o.Name, err)
			}
			deleted++
		}
		if start = resp.NextStartWith; start == nil {
			break
		}
	}
	if deleted != 5 {
		t.Errorf("deleted %d objects, want 5", deleted)
	}
	if _, err := c.DeleteBucket(ctx, objectstorage.DeleteBucketRequest{NamespaceName: &ns, BucketName: &bucket}); err != nil {
		t.Fatalf("delete bucket: %v", err)
	}
	_, err = c.GetBucket(ctx, objectstorage.GetBucketRequest{NamespaceName: &ns, BucketName: &bucket})
	serviceError(t, err, http.StatusNotFound, "BucketNotFound")
	_, err = c.ListObjects(ctx, objectstorage.ListObjectsRequest{NamespaceName: &ns, BucketName: &bucket})
	serviceError(t, err, http.StatusNotFound, "BucketNotFound")
}

func TestListBucketsWithTagsAcrossPages(t *testing.T) {
	_, c, ns := setup(t, ocienv.Options{})
	for i := range 5 {
		if err := createBucket(t, c, ns, fmt.Sprint("bucket-", i), map[string]string{"team": fmt.Sprint("s-", i%2)}); err != nil {
			t.Fatalf("create: %v", err)
		}
	}
	var owned []string
	req := objectstorage.ListBucketsRequest{
		NamespaceName: &ns, CompartmentId: new(ocienv.Compartment), Limit: new(2),
		Fields: []objectstorage.ListBucketsFieldsEnum{objectstorage.ListBucketsFieldsTags},
	}
	for {
		resp, err := c.ListBuckets(t.Context(), req)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		for _, b := range resp.Items {
			if b.FreeformTags["team"] == "s-0" {
				owned = append(owned, *b.Name)
			}
		}
		if resp.OpcNextPage == nil {
			break
		}
		req.Page = resp.OpcNextPage
	}
	if !slices.Equal(owned, []string{"bucket-0", "bucket-2", "bucket-4"}) {
		t.Errorf("owned = %v", owned)
	}
	resp, err := c.ListBuckets(t.Context(), objectstorage.ListBucketsRequest{NamespaceName: &ns, CompartmentId: new(ocienv.Compartment)})
	if err != nil || len(resp.Items) != 5 || resp.Items[0].FreeformTags != nil {
		t.Errorf("without fields = %+v, %v", resp.Items, err)
	}
}

func TestBucketTagsUpdateWithIfMatch(t *testing.T) {
	_, c, ns := setup(t, ocienv.Options{Identity: []ociidentity.Option{
		ociidentity.WithTagNamespace(ociidentity.TagNamespace{Name: "billing", Tags: []string{"cost-center"}}),
	}})
	ctx := t.Context()
	bucket := "imported"
	if err := createBucket(t, c, ns, bucket, map[string]string{"owner": "them"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := c.GetBucket(ctx, objectstorage.GetBucketRequest{NamespaceName: &ns, BucketName: &bucket})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.UpdateBucket(ctx, objectstorage.UpdateBucketRequest{
		NamespaceName: &ns, BucketName: &bucket, IfMatch: got.ETag, DefinedTags: map[string]map[string]any{"ops": {"team": "x"}},
	})
	se := serviceError(t, err, http.StatusBadRequest, "RelatedResourceNotAuthorizedOrNotFound")
	if !strings.Contains(strings.ToLower(se.GetMessage()), "tag namespace") {
		t.Errorf("message = %q", se.GetMessage())
	}
	updated, err := c.UpdateBucket(ctx, objectstorage.UpdateBucketRequest{
		NamespaceName: &ns, BucketName: &bucket, IfMatch: got.ETag,
		FreeformTags: map[string]string{"owner": "them", "team": "s-1"},
		DefinedTags:  map[string]map[string]any{"billing": {"cost-center": "d-1"}},
	})
	if err != nil || updated.FreeformTags["team"] != "s-1" || updated.DefinedTags["billing"]["cost-center"] != "d-1" || *updated.ETag == *got.ETag {
		t.Fatalf("update = %+v, %v", updated.Bucket, err)
	}
	_, err = c.UpdateBucket(ctx, objectstorage.UpdateBucketRequest{
		NamespaceName: &ns, BucketName: &bucket, IfMatch: got.ETag, FreeformTags: map[string]string{},
	})
	serviceError(t, err, http.StatusPreconditionFailed, "IfMatchFailed")
}

func TestObjectsRoundTrip(t *testing.T) {
	_, c, ns := setup(t, ocienv.Options{})
	ctx := t.Context()
	bucket := "data"
	if err := createBucket(t, c, ns, bucket, nil); err != nil {
		t.Fatal(err)
	}
	put, err := c.PutObject(ctx, objectstorage.PutObjectRequest{
		NamespaceName: &ns, BucketName: &bucket, ObjectName: new("dir/hello.txt"), ContentLength: new(int64(5)),
		PutObjectBody: io.NopCloser(strings.NewReader("hello")), ContentType: new("text/plain"), OpcMeta: map[string]string{"owner": "alice"},
	})
	if err != nil || put.ETag == nil || *put.OpcContentMd5 != "XUFAKrxLKna5cZ2REBfFkg==" {
		t.Fatalf("put = %+v, %v", put, err)
	}
	got, err := c.GetObject(ctx, objectstorage.GetObjectRequest{NamespaceName: &ns, BucketName: &bucket, ObjectName: new("dir/hello.txt")})
	if err != nil {
		t.Fatal(err)
	}
	defer got.Content.Close()
	body, err := io.ReadAll(got.Content)
	if err != nil || string(body) != "hello" || *got.ContentType != "text/plain" || got.OpcMeta["owner"] != "alice" ||
		got.ContentMd5 == nil || *got.ContentMd5 != "XUFAKrxLKna5cZ2REBfFkg==" || got.StorageTier != objectstorage.GetObjectStorageTierStandard {
		t.Errorf("get = %q %+v, %v", body, got, err)
	}
	head, err := c.HeadObject(ctx, objectstorage.HeadObjectRequest{NamespaceName: &ns, BucketName: &bucket, ObjectName: new("dir/hello.txt")})
	if err != nil || head.ContentMd5 == nil || *head.ContentMd5 != "XUFAKrxLKna5cZ2REBfFkg==" || *head.ContentLength != 5 || *head.ETag != *put.ETag {
		t.Errorf("head = %+v, %v", head, err)
	}
	list, err := c.ListObjects(ctx, objectstorage.ListObjectsRequest{NamespaceName: &ns, BucketName: &bucket, Delimiter: new("/"), Fields: new("name,size")})
	if err != nil || len(list.Objects) != 0 || !slices.Equal(list.Prefixes, []string{"dir/"}) {
		t.Errorf("list = %+v, %v", list.ListObjects, err)
	}
}

func TestARetriedCreateFindsTheNameTaken(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "objectstorage.buckets.create", Nth: 1, Fault: fault.LoseResponse()})
	e, c, ns := setup(t, ocienv.Options{ObjectStorage: []ociobjectstorage.Option{ociobjectstorage.WithFaults(faults)}})
	retry := common.NewRetryPolicy(3, func(r common.OCIOperationResponse) bool { return r.Error != nil && !isConflict(r.Error) },
		func(common.OCIOperationResponse) time.Duration { return time.Millisecond })
	c.SetCustomClientConfiguration(common.CustomClientConfiguration{RetryPolicy: &retry})
	err := createBucket(t, c, ns, "results", map[string]string{"team": "s-1"})
	serviceError(t, err, http.StatusConflict, "BucketAlreadyExists")
	got, err := c.GetBucket(t.Context(), objectstorage.GetBucketRequest{NamespaceName: &ns, BucketName: new("results")})
	if err != nil || got.FreeformTags["team"] != "s-1" || len(e.ObjectStorage.Buckets()) != 1 {
		t.Errorf("the bucket the lost create made = %+v, %v", got.Bucket, err)
	}
}

func isConflict(err error) bool {
	se, ok := common.IsServiceError(err)
	return ok && se.GetHTTPStatusCode() == http.StatusConflict
}

func TestPolicyHidesBuckets(t *testing.T) {
	p := access.Allow("OBJECTSTORAGE_NAMESPACE_READ", "BUCKET_CREATE", "BUCKET_INSPECT")
	_, c, ns := setup(t, ocienv.Options{ObjectStorage: []ociobjectstorage.Option{ociobjectstorage.WithPolicy(p)}})
	if err := createBucket(t, c, ns, "data", nil); err != nil {
		t.Fatal(err)
	}
	_, err := c.GetBucket(t.Context(), objectstorage.GetBucketRequest{NamespaceName: &ns, BucketName: new("data")})
	serviceError(t, err, http.StatusNotFound, "BucketNotFound")
	if d := p.Denials(); len(d) != 1 || d[0].Missing[0] != "BUCKET_READ" {
		t.Errorf("denials = %+v", d)
	}
}
