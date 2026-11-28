package environment

import (
	"testing"
)

func TestProjectDomainGrantsDoNotInheritWorkloadAuthority(t *testing.T) {
	c := candidateFixture()
	gateway := projectExecutionGrant{WorkloadID: "gateway-credentials", Operation: "gateway-deliver"}
	herdr := projectExecutionGrant{WorkloadID: "herdr-client", Operation: "herdr-reconcile"}
	if gateway.domainSelected(c) || herdr.domainSelected(c) {
		t.Fatal("absent component selected")
	}
	c.Gateway, c.Herdr = &GatewaySpec{}, &HerdrSpec{}
	if !gateway.domainSelected(c) || !herdr.domainSelected(c) {
		t.Fatal("explicit component not selected")
	}
	for _, tc := range []struct {
		grant  projectExecutionGrant
		action string
		ok     bool
	}{
		{gateway, "deliver", true},
		{gateway, "start", false},
		{projectExecutionGrant{WorkloadID: "gateway-credentials", Operation: "gateway-remove-litellm"}, "delete", true},
		{projectExecutionGrant{WorkloadID: "gateway-credentials", Operation: "gateway-remove-postgres"}, "delete", true},
		{projectExecutionGrant{WorkloadID: "gateway-credentials", Operation: "gateway-remove-litellm"}, "stop", false},
		{herdr, "create", true},
		{herdr, "start", true},
		{herdr, "delete", false},
		{projectExecutionGrant{WorkloadID: "herdr-client", Operation: "herdr-stop"}, "stop", true},
		{projectExecutionGrant{WorkloadID: "herdr-client", Operation: "herdr-stop"}, "delete", false},
		{projectExecutionGrant{WorkloadID: "herdr-client", Operation: "herdr-remove"}, "delete", true},
		{projectExecutionGrant{WorkloadID: "herdr-client", Operation: "herdr-remove"}, "stop", false},
		{herdr, "deliver", false},
		{projectExecutionGrant{WorkloadID: "gateway-credentials", Operation: "reconcile"}, "deliver", false},
	} {
		e := LocalNativeEffectRecord{Resource: tc.grant.WorkloadID, Target: tc.grant.WorkloadID, Action: tc.action}
		if tc.grant.permits(e) != tc.ok {
			t.Fatalf("wrong effect authorization: %s %s", tc.grant.Operation, tc.action)
		}
	}
	ordinary := projectExecutionGrant{WorkloadID: gateway.WorkloadID, Operation: "inspect"}
	if ordinary.inspects(gateway) {
		t.Fatal("ordinary inspection inherited gateway authority")
	}
	ordinary.Operation = "gateway-inspect"
	if !ordinary.inspects(gateway) {
		t.Fatal("explicit gateway inspection denied")
	}
}

func TestComponentTeardownGrantsRemainScopedWriters(t *testing.T) {
	for _, tc := range []struct{ workload, operation, inspect string }{
		{"gateway-credentials", "gateway-remove-litellm", "gateway-inspect"},
		{"gateway-credentials", "gateway-remove-postgres", "gateway-inspect"},
		{"herdr-client", "herdr-stop", "herdr-inspect"},
		{"herdr-client", "herdr-remove", "herdr-inspect"},
	} {
		grant := projectExecutionGrant{WorkloadID: tc.workload, Operation: tc.operation}
		if !grant.writer() || !grant.domainScope() {
			t.Errorf("%s must be a component-scoped writer", tc.operation)
		}
		if (projectExecutionGrant{WorkloadID: tc.workload, Operation: "inspect"}).inspects(grant) {
			t.Errorf("ordinary inspection must not inspect %s", tc.operation)
		}
		if !(projectExecutionGrant{WorkloadID: tc.workload, Operation: tc.inspect}).inspects(grant) {
			t.Errorf("component inspection must inspect %s", tc.operation)
		}
	}
}
