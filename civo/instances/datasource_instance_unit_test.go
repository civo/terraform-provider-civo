package instances

import "testing"

// TestDataSourceInstance_initialPasswordSensitive keeps the data source's initial_password,
// an instance credential, out of plan output, matching the civo_instance resource.
func TestDataSourceInstance_initialPasswordSensitive(t *testing.T) {
	if !DataSourceInstance().Schema["initial_password"].Sensitive {
		t.Error("initial_password on the civo_instance data source should be Sensitive")
	}
	if !ResourceInstance().Schema["initial_password"].Sensitive {
		t.Error("initial_password on the civo_instance resource should be Sensitive")
	}
}
