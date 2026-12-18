package database

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/civo/civogo"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/retry"
)

// Version upgrade phases reported by the API. An upgrade is over on
// Completed or Failed.
const (
	versionUpgradeCompleted = "Completed"
	versionUpgradeFailed    = "Failed"
	versionUpgradeRunning   = "Running"
)

// versionUpgradePollInterval is how often a running upgrade is checked.
var versionUpgradePollInterval = 10 * time.Second

// versionUpgrader is what a version upgrade needs from the API client.
type versionUpgrader interface {
	UpgradeDatabaseVersion(id string, v *civogo.UpgradeDatabaseVersionRequest) (*civogo.UpgradeDatabaseVersionResponse, error)
	GetDatabaseV3alpha1(id string) (*civogo.Database, error)
}

// upgradeDatabaseVersion upgrades a PostgreSQL database in place to a newer
// major version and waits for the upgrade to be over. The API takes a backup
// first and keeps it; the database is down for a few minutes while its data
// is upgraded. There is no downgrade, and other engines cannot change their
// version in place.
//
// A failed pre-flight check comes back as the API's error, which lists what
// to fix, before anything changes.
func upgradeDatabaseVersion(ctx context.Context, client versionUpgrader, id, engine, target string, timeout time.Duration) error {
	if !strings.EqualFold(engine, "postgresql") {
		return fmt.Errorf("the version of a %s database cannot be changed in place; only PostgreSQL major versions can be upgraded", engine)
	}

	result, err := client.UpgradeDatabaseVersion(id, &civogo.UpgradeDatabaseVersionRequest{TargetVersion: target})
	if err != nil {
		return fmt.Errorf("failed to upgrade the database to PostgreSQL %s: %w", target, err)
	}
	if !result.Started {
		return fmt.Errorf("the upgrade to PostgreSQL %s did not start", target)
	}

	wait := &retry.StateChangeConf{
		Pending: []string{versionUpgradeRunning},
		Target:  []string{versionUpgradeCompleted},
		Refresh: func() (interface{}, string, error) {
			db, err := client.GetDatabaseV3alpha1(id)
			if err != nil {
				return nil, "", err
			}
			u := db.VersionUpgrade
			switch {
			case u == nil || u.TargetVersion != result.ToVersion || (result.BackupName != "" && u.BackupName != result.BackupName):
				// Not reported yet: what is there is an earlier upgrade,
				// which this one's backup name tells apart from a retry.
				return db, versionUpgradeRunning, nil
			case u.Phase == versionUpgradeFailed:
				backup := ""
				if u.BackupName != "" {
					backup = fmt.Sprintf("; the backup %s taken before it is kept", u.BackupName)
				}
				return db, u.Phase, fmt.Errorf("the upgrade to PostgreSQL %s failed: %s%s", result.ToVersion, u.Message, backup)
			case u.Phase == versionUpgradeCompleted:
				return db, u.Phase, nil
			}
			return db, versionUpgradeRunning, nil
		},
		Timeout:      timeout,
		PollInterval: versionUpgradePollInterval,
	}
	if _, err := wait.WaitForStateContext(ctx); err != nil {
		return fmt.Errorf("waiting for the upgrade to PostgreSQL %s: %w", result.ToVersion, err)
	}
	return nil
}
