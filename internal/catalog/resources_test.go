package catalog

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestResourceAssetsAreReplacedWithinTheGivenKeys(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := db.ReplaceResourceAssets(ctx, "folder-a", []ResourceAsset{{"docs/a.zip", "docs"}, {"other/b.zip", "other"}}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceResourceAssets(ctx, "folder-a", []ResourceAsset{{"docs/c.zip", "docs"}}, []string{"docs/a.zip"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	bound, err := db.ResourceAssets(ctx, "folder-a")
	if err != nil || len(bound) != 2 || bound[0].Key != "docs/c.zip" || bound[1].Key != "other/b.zip" {
		t.Fatalf("bound %v %v", bound, err)
	}
	if resources, err := db.ResourcesOf(ctx, "other/b.zip"); err != nil || !slices.Equal(resources, []string{"folder-a"}) {
		t.Fatalf("resources %v %v", resources, err)
	}
}
