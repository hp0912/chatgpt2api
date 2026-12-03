package repository

import (
	"context"
	"path/filepath"
	"testing"
)

func TestCPAColumnsMigrateExistingGoDatabase(t *testing.T) {
	databaseURL := "sqlite:///" + filepath.Join(t.TempDir(), "test.db")
	repo, err := Open(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	email := "a@example.com"
	if _, _, err := repo.SaveAccounts(ctx, []Account{{AccessToken: "old", Email: &email, Status: "正常", Success: 7}}); err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"cpa_pool_id", "cpa_file_name", "last_cpa_sync_at"} {
		if err := repo.db.Exec("ALTER TABLE accounts DROP COLUMN " + column).Error; err != nil {
			t.Fatal(err)
		}
	}
	repo.Close()
	repo, err = Open(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	item, err := repo.AccountByEmail(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	if item.Success != 7 || item.CPAPoolID != "" || item.LastCPASyncAt != nil {
		t.Fatal("schema migration changed existing account")
	}
	now := "2026-12-03T00:00:00Z"
	item.CPAPoolID, item.CPAFileName, item.LastCPASyncAt = "pool", "file.json", &now
	if _, _, err := repo.SaveAccounts(ctx, []Account{item}); err != nil {
		t.Fatal(err)
	}
	saved, err := repo.AccountByEmail(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	if saved.CPAPoolID != "pool" || saved.CPAFileName != "file.json" || saved.LastCPASyncAt == nil || *saved.LastCPASyncAt != now {
		t.Fatal("CPA source metadata did not persist")
	}
}
