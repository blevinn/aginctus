package gateway

import (
	"testing"
	"time"

	"github.com/blevinn/aginctus/internal/orchestration/environment"
)

func TestReplacementPairRequiresBothNewIncarnations(t *testing.T) {
	at := time.Unix(100, 0)
	r := GatewayCredentialDeliveryReceipt{Verified: true, PostgresCreatedAt: at, LiteLLMCreatedAt: at}
	if replacementPairAfter(r, at, at.Add(time.Second)) || replacementPairAfter(r, at.Add(time.Second), at) || !replacementPairAfter(r, at.Add(time.Second), at.Add(time.Second)) {
		t.Fatal("wrong replacement classification")
	}
	e := protectedExecution{revision: environment.AcceptedRevision{ID: "revision"}, provenance: &LocalGatewayImageProvenance{directory: t.TempDir()}}
	first := e.incarnationReceiptPath(at, at)
	if first == e.incarnationReceiptPath(at, at.Add(time.Second)) || first != e.incarnationReceiptPath(at.In(time.FixedZone("offset", 3600)), at) {
		t.Fatal("receipt key not bound to canonical pair")
	}
}
