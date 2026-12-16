package kubernetes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/civo/civogo"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

// statusAPI answers every cluster and pool lookup with the given status and
// body, as the API does on a 404 or during an outage.
func statusAPI(t *testing.T, clusterStatus int, clusterBody string, poolStatus int, poolBody string) *civogo.Client {
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v2/kubernetes/clusters/c1":
			rw.WriteHeader(clusterStatus)
			rw.Write([]byte(clusterBody))
		case "/v2/kubernetes/clusters/c1/pools/p1":
			rw.WriteHeader(poolStatus)
			rw.Write([]byte(poolBody))
		default:
			t.Errorf("unexpected request %s", req.URL)
			rw.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(server.Close)

	client, err := civogo.NewClientForTestingWithServer(server)
	if err != nil {
		t.Fatalf("could not build the test client: %v", err)
	}
	client.Region = "LON1"
	return client
}

const (
	clusterOK       = `{"id":"c1","name":"c1"}`
	clusterNotFound = `{"code":"database_kubernetes_cluster_not_found","reason":"not found"}`
	poolOK          = `{"id":"p1","count":2,"size":"g4s.kube.small"}`
	poolNotFound    = `{"code":"database_cluster_pool_not_found","reason":"not found"}`
	serverError     = `{"code":"internal_server_error","reason":"boom"}`
)

func TestClusterReadKeepsStateOnAPIError(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusTooManyRequests} {
		client := statusAPI(t, status, serverError, http.StatusOK, poolOK)
		d := schema.TestResourceDataRaw(t, ResourceKubernetesCluster().Schema, map[string]interface{}{"region": "LON1"})
		d.SetId("c1")

		diags := resourceKubernetesClusterRead(context.Background(), d, client)
		if !diags.HasError() {
			t.Errorf("status %d: want an error, got none", status)
		}
		if d.Id() != "c1" {
			t.Errorf("status %d: cluster dropped from state", status)
		}
	}
}

func TestClusterReadClearsStateOn404(t *testing.T) {
	client := statusAPI(t, http.StatusNotFound, clusterNotFound, http.StatusOK, poolOK)
	d := schema.TestResourceDataRaw(t, ResourceKubernetesCluster().Schema, map[string]interface{}{"region": "LON1"})
	d.SetId("c1")

	if diags := resourceKubernetesClusterRead(context.Background(), d, client); diags.HasError() || d.Id() != "" {
		t.Fatalf("want cluster cleared from state, got diags=%v id=%q", diags, d.Id())
	}
}

func TestNodePoolReadKeepsStateOnAPIError(t *testing.T) {
	cases := map[string]*civogo.Client{
		"cluster lookup fails": statusAPI(t, http.StatusInternalServerError, serverError, http.StatusOK, poolOK),
		"pool lookup fails":    statusAPI(t, http.StatusOK, clusterOK, http.StatusInternalServerError, serverError),
	}
	for name, client := range cases {
		d := schema.TestResourceDataRaw(t, nodePoolSchema(true), map[string]interface{}{"cluster_id": "c1", "region": "LON1"})
		d.SetId("p1")

		diags := resourceKubernetesClusterNodePoolRead(context.Background(), d, client)
		if !diags.HasError() {
			t.Errorf("%s: want an error, got none", name)
		}
		if d.Id() != "p1" {
			t.Errorf("%s: pool dropped from state", name)
		}
	}
}

func TestNodePoolReadClearsStateOn404(t *testing.T) {
	cases := map[string]*civogo.Client{
		"cluster gone": statusAPI(t, http.StatusNotFound, clusterNotFound, http.StatusOK, poolOK),
		"pool gone":    statusAPI(t, http.StatusOK, clusterOK, http.StatusNotFound, poolNotFound),
	}
	for name, client := range cases {
		d := schema.TestResourceDataRaw(t, nodePoolSchema(true), map[string]interface{}{"cluster_id": "c1", "region": "LON1"})
		d.SetId("p1")

		if diags := resourceKubernetesClusterNodePoolRead(context.Background(), d, client); diags.HasError() || d.Id() != "" {
			t.Errorf("%s: want pool cleared from state, got diags=%v id=%q", name, diags, d.Id())
		}
	}
}
