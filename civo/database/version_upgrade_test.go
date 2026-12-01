package database

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/civo/civogo"
)

// fakeUpgrader answers the upgrade request and then one database per poll,
// repeating the last.
type fakeUpgrader struct {
	requests []civogo.UpgradeDatabaseVersionRequest
	response *civogo.UpgradeDatabaseVersionResponse
	err      error
	polls    []*civogo.DatabaseVersionUpgrade
	polled   int
}

func (f *fakeUpgrader) UpgradeDatabaseVersion(_ string, v *civogo.UpgradeDatabaseVersionRequest) (*civogo.UpgradeDatabaseVersionResponse, error) {
	f.requests = append(f.requests, *v)
	return f.response, f.err
}

func (f *fakeUpgrader) GetDatabaseV3alpha1(id string) (*civogo.Database, error) {
	i := f.polled
	if i >= len(f.polls) {
		i = len(f.polls) - 1
	}
	f.polled++
	return &civogo.Database{ID: id, VersionUpgrade: f.polls[i]}, nil
}

func TestUpgradeDatabaseVersion(t *testing.T) {
	interval := versionUpgradePollInterval
	versionUpgradePollInterval = time.Millisecond
	t.Cleanup(func() { versionUpgradePollInterval = interval })

	started := &civogo.UpgradeDatabaseVersionResponse{FromVersion: "17", ToVersion: "18", Started: true, BackupName: "pre-upgrade-pg18"}
	phase := func(p, target, msg string) *civogo.DatabaseVersionUpgrade {
		return &civogo.DatabaseVersionUpgrade{Phase: p, FromVersion: "17", TargetVersion: target, Message: msg, BackupName: "pre-upgrade-pg18"}
	}

	cases := []struct {
		name         string
		engine       string
		response     *civogo.UpgradeDatabaseVersionResponse
		err          error
		polls        []*civogo.DatabaseVersionUpgrade
		wantErr      string
		wantRequests int
		wantPolls    int
	}{
		{name: "waits for the upgrade to complete", engine: "PostgreSQL", response: started,
			polls:        []*civogo.DatabaseVersionUpgrade{nil, phase("BackingUp", "18", ""), phase("Upgrading", "18", ""), phase("Finalizing", "18", ""), phase("Completed", "18", "")},
			wantRequests: 1, wantPolls: 5},
		{name: "an earlier upgrade's result is not this one's", engine: "postgresql", response: started,
			polls:        []*civogo.DatabaseVersionUpgrade{phase("Completed", "17", ""), phase("Upgrading", "18", ""), phase("Completed", "18", "")},
			wantRequests: 1, wantPolls: 3},
		{name: "an earlier failed attempt at the same version is not this one's", engine: "PostgreSQL", response: started,
			polls: []*civogo.DatabaseVersionUpgrade{
				{Phase: "Failed", FromVersion: "17", TargetVersion: "18", Message: "pg_upgrade failed", BackupName: "pre-upgrade-pg18-20261129"},
				phase("Completed", "18", "")},
			wantRequests: 1, wantPolls: 2},
		{name: "a failed upgrade is an error naming the backup", engine: "PostgreSQL", response: started,
			polls:   []*civogo.DatabaseVersionUpgrade{phase("Upgrading", "18", ""), phase("Failed", "18", "pg_upgrade failed")},
			wantErr: "pg_upgrade failed; the backup pre-upgrade-pg18", wantRequests: 1, wantPolls: 2},
		{name: "failed checks change nothing", engine: "PostgreSQL", err: errors.New("pre-flight checks failed: extensions_available"),
			wantErr: "extensions_available", wantRequests: 1},
		{name: "an upgrade that did not start is an error", engine: "PostgreSQL", response: &civogo.UpgradeDatabaseVersionResponse{ToVersion: "18"},
			wantErr: "did not start", wantRequests: 1},
		{name: "other engines are refused before any request", engine: "MySQL", wantErr: "only PostgreSQL"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeUpgrader{response: c.response, err: c.err, polls: c.polls}
			err := upgradeDatabaseVersion(context.Background(), f, "db-1", c.engine, "18", 5*time.Second)
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %s", err)
			case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
				t.Fatalf("expected an error containing %q, got %v", c.wantErr, err)
			}
			if len(f.requests) != c.wantRequests {
				t.Fatalf("expected %d upgrade requests, got %+v", c.wantRequests, f.requests)
			}
			if c.wantRequests == 1 && (f.requests[0].TargetVersion != "18" || f.requests[0].ValidateOnly || f.requests[0].ScheduledAt != nil) {
				t.Errorf("expected an immediate upgrade to 18, got %+v", f.requests[0])
			}
			if f.polled != c.wantPolls {
				t.Errorf("expected %d polls, got %d", c.wantPolls, f.polled)
			}
		})
	}
}
