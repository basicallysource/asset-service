package catalog

import (
	"context"
	"fmt"
	"time"
)

// ResourceAsset is an asset bound to a resource of an identity service: a
// browser holding a grant for the resource may read it (internal/grants).
type ResourceAsset struct {
	Key       string
	Namespace string
}

// ResourceAssets lists the assets bound to a resource, in key order.
func (db *DB) ResourceAssets(ctx context.Context, resource string) ([]ResourceAsset, error) {
	rows, err := db.sql.QueryContext(ctx,
		`SELECT asset_key, namespace FROM resource_assets WHERE resource = ? ORDER BY asset_key`, resource)
	if err != nil {
		return nil, fmt.Errorf("catalog: assets of %s: %w", resource, err)
	}
	defer rows.Close()
	bound := []ResourceAsset{}
	for rows.Next() {
		var a ResourceAsset
		if err := rows.Scan(&a.Key, &a.Namespace); err != nil {
			return nil, fmt.Errorf("catalog: read resource asset: %w", err)
		}
		bound = append(bound, a)
	}
	return bound, rows.Err()
}

// ReplaceResourceAssets binds add to a resource and unbinds remove, in one
// transaction. Binding an asset twice is a no-op.
func (db *DB) ReplaceResourceAssets(ctx context.Context, resource string, add []ResourceAsset, remove []string, now time.Time) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("catalog: begin resource assets: %w", err)
	}
	defer tx.Rollback()
	for _, key := range remove {
		if _, err := tx.ExecContext(ctx, `DELETE FROM resource_assets WHERE resource = ? AND asset_key = ?`, resource, key); err != nil {
			return fmt.Errorf("catalog: unbind %s: %w", key, err)
		}
	}
	for _, a := range add {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO resource_assets (resource, asset_key, namespace, created_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT (resource, asset_key) DO NOTHING`,
			resource, a.Key, a.Namespace, now.UTC().Format(time.RFC3339Nano)); err != nil {
			return fmt.Errorf("catalog: bind %s: %w", a.Key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("catalog: commit resource assets: %w", err)
	}
	return nil
}

// ResourcesOf lists the resources an asset is bound to.
func (db *DB) ResourcesOf(ctx context.Context, key string) ([]string, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT resource FROM resource_assets WHERE asset_key = ? ORDER BY resource`, key)
	if err != nil {
		return nil, fmt.Errorf("catalog: resources of %s: %w", key, err)
	}
	defer rows.Close()
	var resources []string
	for rows.Next() {
		var resource string
		if err := rows.Scan(&resource); err != nil {
			return nil, fmt.Errorf("catalog: read resource: %w", err)
		}
		resources = append(resources, resource)
	}
	return resources, rows.Err()
}
