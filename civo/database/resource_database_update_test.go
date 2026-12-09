package database

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/civo/civogo"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
)

// TestDatabaseUpdateKeepsStateWhenItFails applies a change the API refuses and
// checks the state still holds the values the database really has, so the
// next plan shows the change again.
func TestDatabaseUpdateKeepsStateWhenItFails(t *testing.T) {
	tests := []struct {
		name     string
		diff     map[string]*terraform.ResourceAttrDiff
		failPath string
		attr     string
		want     string
	}{
		{
			name:     "version upgrade refused",
			diff:     map[string]*terraform.ResourceAttrDiff{"version": {Old: "17", New: "18"}},
			failPath: "/v3alpha1/databases/db-1/upgrade-version",
			attr:     "version",
			want:     "17",
		},
		{
			name:     "update refused",
			diff:     map[string]*terraform.ResourceAttrDiff{"nodes": {Old: "1", New: "3"}},
			failPath: "/v2/databases/db-1",
			attr:     "nodes",
			want:     "1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			failed := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == tt.failPath && r.Method != http.MethodGet:
					failed = true
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"code":"database_update_failed","reason":"refused"}`))
				case r.Method == http.MethodGet && r.URL.Path == "/v2/databases":
					_, _ = w.Write([]byte(`{"page":1,"per_page":20,"pages":1,"items":[{"id":"db-1","name":"app","software":"PostgreSQL","software_version":"17","nodes":1}]}`))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			defer srv.Close()

			client, err := civogo.NewClientForTestingWithServer(srv)
			if err != nil {
				t.Fatal(err)
			}

			prior := &terraform.InstanceState{
				ID: "db-1",
				Attributes: map[string]string{
					"id": "db-1", "name": "app", "size": "g3.db.small", "engine": "PostgreSQL",
					"version": "17", "nodes": "1", "region": "TEST",
				},
			}
			state, diags := ResourceDatabase().Apply(context.Background(), prior, &terraform.InstanceDiff{Attributes: tt.diff}, client)

			if !diags.HasError() {
				t.Fatal("expected the update to fail")
			}
			if !failed {
				t.Fatalf("the update never reached %s", tt.failPath)
			}
			if !strings.Contains(diags[0].Summary, "refused") {
				t.Errorf("unexpected error %q", diags[0].Summary)
			}
			if state == nil {
				t.Fatal("expected the prior state to be kept")
			}
			if got := state.Attributes[tt.attr]; got != tt.want {
				t.Errorf("state %s = %q, want %q: the failed change was saved", tt.attr, got, tt.want)
			}
		})
	}
}
