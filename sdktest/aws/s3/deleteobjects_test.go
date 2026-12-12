package s3_test

import (
	"cmp"
	"net/http"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/parallelworks/squall/aws/s3"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
)

// keysLeft returns the keys bucket still holds versions of, and the version IDs of key.
func keysLeft(s *s3.Server, bucket, key string) (keys, versions []string) {
	for _, v := range s.ObjectVersions(bucket) {
		if !slices.Contains(keys, v.Key) {
			keys = append(keys, v.Key)
		}
		if v.Key == key {
			versions = append(versions, v.VersionID)
		}
	}
	return keys, versions
}

func TestDeleteObjectsFailsKeysOneByOne(t *testing.T) {
	faults := fault.New()
	s := s3.New(s3.WithFaults(faults))
	if _, err := s.PutBucket(s3.Bucket{Name: "data", Region: "us-east-1", Versioning: "Enabled"}); err != nil {
		t.Fatal(err)
	}
	var ids []types.ObjectIdentifier
	versions := map[string]string{}
	for _, key := range []string{"a", "b", "c", "d", "e"} {
		v, err := s.PutObject("data", key, []byte(key))
		if err != nil {
			t.Fatal(err)
		}
		versions[key] = v.VersionID
		ids = append(ids, types.ObjectIdentifier{Key: aws.String(key), VersionId: aws.String(v.VersionID)})
	}
	newer, err := s.PutObject("data", "d", []byte("d2"))
	if err != nil {
		t.Fatal(err)
	}
	faults.Add(
		fault.Rule{Method: "s3.DeleteObjects", Resource: "data/b", Times: 1, Fault: fault.Reject(http.StatusServiceUnavailable, "SlowDown").WithMessage("Please reduce your request rate.")},
		fault.Rule{Method: "s3.DeleteObjects", Resource: "data/c", Fault: fault.Reject(http.StatusInternalServerError, "SquallNeverHeardOf")},
		fault.Rule{Method: "s3.DeleteObjects", Resource: "data/d?versionId=" + versions["d"], Fault: fault.Reject(http.StatusNotFound, "NoSuchVersion").WithMessage("The specified version does not exist.")},
		fault.Rule{Method: "s3.DeleteObjects", Resource: "data/e", Fault: fault.FailAfter(http.StatusInternalServerError)},
	)
	c := newClient(t, s, "us-east-1")

	out, err := c.DeleteObjects(t.Context(), &awss3.DeleteObjectsInput{Bucket: aws.String("data"), Delete: &types.Delete{Objects: ids, Quiet: aws.Bool(true)}})
	if err != nil {
		t.Fatalf("delete objects: %v", err)
	}
	got := map[string][2]string{}
	for _, e := range out.Errors {
		got[aws.ToString(e.Key)] = [2]string{aws.ToString(e.Code), aws.ToString(e.Message)}
		if aws.ToString(e.VersionId) != versions[aws.ToString(e.Key)] {
			t.Errorf("error %+v names another version than %s", e, versions[aws.ToString(e.Key)])
		}
	}
	if len(got) != 4 || got["b"] != [2]string{"SlowDown", "Please reduce your request rate."} || got["c"][0] != "SquallNeverHeardOf" ||
		got["d"] != [2]string{"NoSuchVersion", "The specified version does not exist."} || got["e"][0] != "InternalError" || len(out.Deleted) != 0 {
		t.Fatalf("errors = %v, deleted %+v", got, out.Deleted)
	}
	keys, dVersions := keysLeft(s, "data", "d")
	if !slices.Equal(keys, []string{"b", "c", "d"}) || !slices.Contains(dVersions, versions["d"]) || !slices.Contains(dVersions, newer.VersionID) {
		t.Fatalf("left %v and d's versions %v: a and e should be gone, and the failed keys kept", keys, dVersions)
	}
	if injected := faults.Injected(); len(injected) != 4 || injected[0].Call.Resource != "data/b" || injected[2].Call.Resource != "data/d?versionId="+versions["d"] {
		t.Fatalf("injected = %v", injected)
	}

	out, err = c.DeleteObjects(t.Context(), &awss3.DeleteObjectsInput{Bucket: aws.String("data"), Delete: &types.Delete{Objects: []types.ObjectIdentifier{
		{Key: aws.String("a"), VersionId: aws.String(versions["a"])},
		{Key: aws.String("b"), VersionId: aws.String(versions["b"])},
		{Key: aws.String("d"), VersionId: aws.String(newer.VersionID)},
	}}})
	if err != nil || len(out.Errors) != 0 || len(out.Deleted) != 3 {
		t.Fatalf("retry = %+v, %v: b's rule fired once, a's version is already gone, and only d's other version was failed", out, err)
	}
	if keys, _ := keysLeft(s, "data", ""); !slices.Equal(keys, []string{"c", "d"}) {
		t.Fatalf("left %v after the retry", keys)
	}
}

func TestAKeysLostResponseFailsOnlyTheKey(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "s3.DeleteObjects", Resource: "data/a", Fault: fault.LoseResponse()})
	s := s3.New(s3.WithFaults(faults))
	if _, err := s.PutBucket(s3.Bucket{Name: "data", Region: "us-east-1"}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a", "b"} {
		if _, err := s.PutObject("data", key, []byte(key)); err != nil {
			t.Fatal(err)
		}
	}
	c := newClient(t, s, "us-east-1")
	out, err := c.DeleteObjects(t.Context(), &awss3.DeleteObjectsInput{Bucket: aws.String("data"), Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("a")}, {Key: aws.String("b")}}}})
	if err != nil || len(out.Errors) != 1 || aws.ToString(out.Errors[0].Key) != "a" || aws.ToString(out.Errors[0].Code) != "ServiceUnavailable" ||
		len(out.Deleted) != 1 || aws.ToString(out.Deleted[0].Key) != "b" {
		t.Fatalf("delete objects = %+v, %v", out, err)
	}
	if keys, _ := keysLeft(s, "data", ""); !slices.Equal(keys, []string{"a"}) {
		t.Fatalf("left %v", keys)
	}
}

func TestAWholeDeleteObjectsRuleDecidesNoKey(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "s3.DeleteObjects", Fault: fault.LoseResponse()})
	s := s3.New(s3.WithFaults(faults))
	if _, err := s.PutBucket(s3.Bucket{Name: "data", Region: "us-east-1"}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a", "b"} {
		if _, err := s.PutObject("data", key, []byte(key)); err != nil {
			t.Fatal(err)
		}
	}
	c := newClient(t, s, "us-east-1")
	in := &awss3.DeleteObjectsInput{Bucket: aws.String("data"), Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("a")}, {Key: aws.String("b")}}}}
	if _, err := c.DeleteObjects(t.Context(), in); err == nil {
		t.Fatal("a lost delete succeeded")
	}
	if left := s.ObjectVersions("data"); len(left) != 0 {
		t.Fatalf("left %+v after a lost delete that took effect", left)
	}
	if injected := faults.Injected(); len(injected) != 1 || injected[0].Call.Resource != "data" {
		t.Fatalf("injected = %v, want the call alone, since a rule naming no key never decides one", injected)
	}
}

func TestAKeyRuleForOtherMethodsLeavesABatchAlone(t *testing.T) {
	for _, method := range []string{"s3.*", ""} {
		t.Run(cmp.Or(method, "every method"), func(t *testing.T) {
			faults := fault.New().Add(fault.Rule{Method: method, Resource: "data/a", Times: 1, Fault: fault.Reject(http.StatusForbidden, "AccessDenied")})
			s := s3.New(s3.WithFaults(faults))
			if _, err := s.PutBucket(s3.Bucket{Name: "data", Region: "us-east-1"}); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"a", "b"} {
				if _, err := s.PutObject("data", key, []byte(key)); err != nil {
					t.Fatal(err)
				}
			}
			c := newClient(t, s, "us-east-1")
			out, err := c.DeleteObjects(t.Context(), &awss3.DeleteObjectsInput{Bucket: aws.String("data"), Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("a")}, {Key: aws.String("b")}}}})
			if err != nil || len(out.Errors) != 0 || len(out.Deleted) != 2 || len(s.ObjectVersions("data")) != 0 {
				t.Fatalf("delete objects = %+v, %v", out, err)
			}
			_, err = c.DeleteObject(t.Context(), &awss3.DeleteObjectInput{Bucket: aws.String("data"), Key: aws.String("a")})
			if sdkerr.AWSCode(err) != "AccessDenied" {
				t.Fatalf("delete object = %v, want the rule's one firing still unspent", err)
			}
			if injected := faults.Injected(); len(injected) != 1 || injected[0].Call.Method != "s3.DeleteObject" {
				t.Fatalf("injected = %v", injected)
			}
		})
	}
}
