package gateway

import (
	"net/http/httptest"
	"testing"
)

func TestGatewayRelayRouteRestrictsAdministrativeSurface(t *testing.T) {
	for _,tc:=range []struct{method,path string;want bool}{
		{"POST","/v1/responses",true},{"GET","/v1/models",true},{"POST","/v1/chat/completions",true},
		{"POST","/key/generate",false},{"POST","/model/new",false},{"GET","/health/readiness/details",false},
		{"POST","/v1/responses?x=1",false},{"CONNECT","/v1/responses",false},{"GET","/v1/%6dodels",false},
	}{
		r:=httptest.NewRequest(tc.method,tc.path,nil)
		r.Header.Set("Authorization","Bearer synthetic-key")
		if relayRoute(r)!=tc.want{t.Fatalf("unexpected route decision: %s %s",tc.method,tc.path)}
		r.Header.Add("Authorization","Bearer conflicting")
		if relayRoute(r){t.Fatal("duplicate authorization allowed")}
	}
	for _,s:=range []string{"0.0.0.0","127.0.0.1","8.8.8.8","::1","example.com"}{
		if _,err:=relayAddress(s);err==nil{t.Fatal("unsafe relay address accepted")}
	}
}
