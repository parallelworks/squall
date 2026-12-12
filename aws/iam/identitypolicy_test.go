package iam_test

import (
	"encoding/xml"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/aws/iam"
)

const ciUser = "arn:aws:iam::123456789012:user/ci"

// guardrails is laid out as the API reference's example of a matched
// statement is, so its first statement starts at line 3, column 19 and ends
// at line 9, column 10.
const guardrails = `{
    "Version": "2012-10-17",
    "Statement": [
        {
            "Sid": "Build",
            "Effect": "Allow",
            "Action": ["ec2:RunInstances", "ec2:TerminateInstances", "ec2:CopySnapshot"],
            "Resource": "*"
        },
        {
            "Sid": "NoTeardown",
            "Effect": "Deny",
            "Action": ["ec2:Terminate*", "EC2:copy*", "s3:Delete?ucket"],
            "Resource": "*"
        }
    ]
}`

type position struct{ Line, Column int }

type matched struct {
	ID    string   `xml:"SourcePolicyId"`
	Type  string   `xml:"SourcePolicyType"`
	Start position `xml:"StartPosition"`
	End   position `xml:"EndPosition"`
}

type evaluation struct {
	Action   string    `xml:"EvalActionName"`
	Decision string    `xml:"EvalDecision"`
	Matched  []matched `xml:"MatchedStatements>member"`
}

type simulation struct {
	Results     []evaluation `xml:"SimulatePrincipalPolicyResult>EvaluationResults>member"`
	IsTruncated bool         `xml:"SimulatePrincipalPolicyResult>IsTruncated"`
	Marker      string       `xml:"SimulatePrincipalPolicyResult>Marker"`
}

// simulate simulates actions for principal, from marker if it is not empty.
func simulate(t *testing.T, s *iam.Server, principal, marker string, actions ...string) simulation {
	t.Helper()
	f := form("SimulatePrincipalPolicy", "PolicySourceArn", principal)
	for i, a := range actions {
		f.Set("ActionNames.member."+strconv.Itoa(i+1), a)
	}
	if marker != "" {
		f.Set("Marker", marker)
	}
	code, body := do(t, s, authorization, f)
	var out simulation
	if err := xml.Unmarshal([]byte(body), &out); code != http.StatusOK || err != nil {
		t.Fatalf("simulate = %d %s, %v", code, body, err)
	}
	return out
}

func decisions(sim simulation) map[string]string {
	out := map[string]string{}
	for _, r := range sim.Results {
		out[r.Action] = r.Decision
	}
	return out
}

var (
	build      = matched{"Guardrails", "user", position{3, 19}, position{9, 10}}
	noTeardown = matched{"Guardrails", "user", position{9, 11}, position{15, 10}}
)

func TestADenyStatementWinsOverEveryAllow(t *testing.T) {
	s := iam.New(iam.WithPrincipal(ciUser, access.Allow("ec2:*", "s3:*")), iam.WithPrincipalPolicy(ciUser, "Guardrails", guardrails))
	sim := simulate(t, s, ciUser, "", "ec2:RunInstances", "ec2:TerminateInstances", "ec2:DescribeImages", "s3:DeleteBucket", "iam:CreateRole")
	for i, want := range []evaluation{
		{"ec2:RunInstances", "allowed", []matched{build}},
		{"ec2:TerminateInstances", "explicitDeny", []matched{noTeardown}},
		{"ec2:DescribeImages", "allowed", nil},
		{"s3:DeleteBucket", "explicitDeny", []matched{noTeardown}},
		{"iam:CreateRole", "implicitDeny", nil},
	} {
		got := sim.Results[i]
		if got.Action != want.Action || got.Decision != want.Decision || !slices.Equal(got.Matched, want.Matched) {
			t.Errorf("result %d = %+v, want %+v", i, got, want)
		}
	}

	if err := s.PutPrincipal(ciUser, nil); err != nil {
		t.Fatal(err)
	}
	if got := decisions(simulate(t, s, ciUser, "", "ec2:TerminateInstances", "iam:CreateRole")); got["ec2:TerminateInstances"] != "explicitDeny" || got["iam:CreateRole"] != "allowed" {
		t.Fatalf("a principal granted every action keeps its policies' denies: %v", got)
	}
}

func TestDenyWildcardsMatchAsIAMs(t *testing.T) {
	const (
		role     = "arn:aws:iam::123456789012:role/ops/Builder"
		auditors = "arn:aws:iam::123456789012:group/auditors"
	)
	s := iam.New(iam.WithPrincipal(role, nil), iam.WithPrincipal(auditors, nil))
	if err := s.PutPrincipalPolicy(role, "Guardrails", guardrails); err != nil {
		t.Fatal(err)
	}
	if err := s.PutPrincipalPolicy(auditors, "ReadOnlyIAM", `{"Statement": {"Effect": "Deny", "NotAction": ["iam:Get*", "iam:List*"], "Resource": ["*"]}}`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		principal string
		want      map[string]string
	}{
		{role, map[string]string{
			"ec2:TerminateInstances": "explicitDeny",
			"ec2:CopySnapshot":       "explicitDeny",
			"ec2:copyimage":          "explicitDeny",
			"ec2:Copy":               "explicitDeny",
			"ec2:RunInstances":       "allowed",
			"ec2:CreateSnapshot":     "allowed",
			"s3:DeleteBucket":        "explicitDeny",
			"s3:DeleteBuckets":       "allowed",
			"s3:DeleteObject":        "allowed",
		}},
		{auditors, map[string]string{
			"iam:GetRole":      "allowed",
			"iam:ListRoles":    "allowed",
			"iam:DeleteRole":   "explicitDeny",
			"ec2:RunInstances": "explicitDeny",
		}},
	} {
		var names []string
		for name := range tc.want {
			names = append(names, name)
		}
		if got := decisions(simulate(t, s, tc.principal, "", names...)); !maps.Equal(got, tc.want) {
			t.Errorf("%s: decisions = %v, want %v", tc.principal, got, tc.want)
		}
	}
	sim := simulate(t, s, auditors, "", "iam:DeleteRole")
	if want := []matched{{"ReadOnlyIAM", "group", position{1, 14}, position{1, 92}}}; !slices.Equal(sim.Results[0].Matched, want) {
		t.Errorf("iam:DeleteRole matched %+v, want %+v", sim.Results[0].Matched, want)
	}
}

func TestPagesCarryExplicitDenies(t *testing.T) {
	s := iam.New(iam.WithPrincipalPolicy(ciUser, "Guardrails", guardrails))
	names := make([]string, 150)
	for i := range names {
		names[i] = "ec2:RunInstances"
		if i%50 == 49 {
			names[i] = "ec2:TerminateInstances"
		}
	}
	first := simulate(t, s, ciUser, "", names...)
	second := simulate(t, s, ciUser, first.Marker, names...)
	if len(first.Results) != 100 || !first.IsTruncated || len(second.Results) != 50 || second.IsTruncated || second.Marker != "" {
		t.Fatalf("pages of %d (truncated %v) and %d (truncated %v, marker %q)", len(first.Results), first.IsTruncated, len(second.Results), second.IsTruncated, second.Marker)
	}
	for i, r := range append(first.Results, second.Results...) {
		want := "allowed"
		if i%50 == 49 {
			want = "explicitDeny"
		}
		if r.Decision != want || len(r.Matched) != 1 {
			t.Errorf("result %d = %+v, want %s", i, r, want)
		}
	}
}

func TestPrincipalPoliciesReplaceByName(t *testing.T) {
	s := iam.New()
	if err := s.PutPrincipalPolicy(ciUser, "Guardrails", guardrails); err != nil {
		t.Fatal(err)
	}
	if got := decisions(simulate(t, s, ciUser, "", "ec2:DescribeImages")); got["ec2:DescribeImages"] != "implicitDeny" {
		t.Fatalf("a principal with only policies: %v", got)
	}
	if err := s.PutPrincipal(ciUser, access.Allow("ec2:Describe*")); err != nil {
		t.Fatal(err)
	}
	if err := s.PutPrincipalPolicy(ciUser, "guardrails", `{"Statement": [{"Effect": "Deny", "Action": "ec2:RunInstances", "Resource": "*"}]}`); err != nil {
		t.Fatal(err)
	}
	got := decisions(simulate(t, s, ciUser, "", "ec2:DescribeImages", "ec2:RunInstances", "ec2:TerminateInstances"))
	if got["ec2:DescribeImages"] != "allowed" || got["ec2:RunInstances"] != "explicitDeny" || got["ec2:TerminateInstances"] != "implicitDeny" {
		t.Fatalf("after replacing the policy: %v", got)
	}
}

func TestPrincipalPoliciesRefuseWhatIAMWould(t *testing.T) {
	s := iam.New()
	statement := func(st string) string { return `{"Version": "2012-10-17", "Statement": [` + st + `]}` }
	for _, tc := range []struct {
		name, arn, policy, document, want string
	}{
		{"an assumed role", "arn:aws:sts::123456789012:assumed-role/r/s", "p", statement(`{"Effect": "Deny", "Action": "*", "Resource": "*"}`), "not the ARN"},
		{"a bad name", ciUser, "has space", statement(`{"Effect": "Deny", "Action": "*", "Resource": "*"}`), "ValidationError"},
		{"invalid JSON", ciUser, "p", `{"Statement": [`, "invalid Json"},
		{"another version", ciUser, "p", `{"Version": "2020-01-01", "Statement": {"Effect": "Deny", "Action": "*", "Resource": "*"}}`, "Syntax errors"},
		{"no statements", ciUser, "p", `{"Version": "2012-10-17", "Statement": []}`, "Syntax errors"},
		{"a principal", ciUser, "p", statement(`{"Effect": "Deny", "Principal": "*", "Action": "*", "Resource": "*"}`), "should not specify a principal"},
		{"no effect", ciUser, "p", statement(`{"Action": "*", "Resource": "*"}`), "Missing required field Effect"},
		{"another effect", ciUser, "p", statement(`{"Effect": "Block", "Action": "*", "Resource": "*"}`), "Syntax errors"},
		{"no action", ciUser, "p", statement(`{"Effect": "Deny", "Resource": "*"}`), "Missing required field Action"},
		{"action and not action", ciUser, "p", statement(`{"Effect": "Deny", "Action": "*", "NotAction": "s3:*", "Resource": "*"}`), "Syntax errors"},
		{"an action without a service", ciUser, "p", statement(`{"Effect": "Deny", "Action": "RunInstances", "Resource": "*"}`), "prefaced by a vendor"},
		{"no resource", ciUser, "p", statement(`{"Effect": "Deny", "Action": "*"}`), "Missing required field Resource"},
		{"a resource", ciUser, "p", statement(`{"Effect": "Deny", "Action": "s3:*", "Resource": "arn:aws:s3:::logs/*"}`), `only the resource "*"`},
		{"a condition", ciUser, "p", statement(`{"Effect": "Deny", "Action": "*", "Resource": "*", "Condition": {"Bool": {"aws:MultiFactorAuthPresent": "false"}}}`), "Condition"},
		{"a not resource", ciUser, "p", statement(`{"Effect": "Deny", "Action": "*", "NotResource": "*"}`), "NotResource"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.PutPrincipalPolicy(tc.arn, tc.policy, tc.document); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("PutPrincipalPolicy = %v, want an error with %q", err, tc.want)
			}
		})
	}
	code, body := do(t, s, authorization, form("SimulatePrincipalPolicy", "PolicySourceArn", ciUser, "ActionNames.member.1", "ec2:RunInstances"))
	if code != http.StatusNotFound || !strings.Contains(body, "<Code>NoSuchEntity</Code>") {
		t.Fatalf("a principal whose policies were all refused: simulate = %d %s", code, body)
	}
	defer func() {
		if recover() == nil {
			t.Error("New with a refused policy did not panic")
		}
	}()
	iam.New(iam.WithPrincipalPolicy(ciUser, "p", `{}`))
}
