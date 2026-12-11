package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Rendition is one derived form of an asset.
type Rendition struct {
	AssetKey    string
	Name        string
	Key         string
	ContentType string
	Width       int
	Height      int
	Size        int64
	Digest      string
	CreatedAt   time.Time
}

// DefaultJobAttempts is how many times a job may fail before it is left alone.
// It lives here because FailJob is what enforces it, and because more than one
// caller decides a job's fate now that work can happen on another machine --
// a zero passed to FailJob means "give up after the first failure", which is
// never what anybody meant.
const DefaultJobAttempts = 4

// Job states. A job that finishes is deleted, so there is no done state.
const (
	JobPending = "pending"
	JobRunning = "running"
	JobFailed  = "failed"
)

// Job is outstanding work for one asset.
type Job struct {
	AssetKey  string
	State     string
	Attempts  int
	LastError string
}

// InsertRendition records a derived form. Producing the same rendition twice
// is not an error: the bytes are identical, so the row is too.
func (db *DB) InsertRendition(ctx context.Context, r Rendition) error {
	_, err := db.sql.ExecContext(ctx, `
		INSERT INTO renditions (asset_key, name, key, content_type, width, height, size, digest, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (asset_key, name) DO NOTHING`,
		r.AssetKey, r.Name, r.Key, r.ContentType, r.Width, r.Height, r.Size, r.Digest,
		r.CreatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("catalog: insert rendition %s of %s: %w", r.Name, r.AssetKey, err)
	}
	return nil
}

// RenditionsFor returns an asset's derived forms, smallest first.
func (db *DB) RenditionsFor(ctx context.Context, assetKey string) ([]Rendition, error) {
	rows, err := db.sql.QueryContext(ctx, `
		SELECT asset_key, name, key, content_type, width, height, size, digest, created_at
		FROM renditions WHERE asset_key = ? ORDER BY width, name`, assetKey)
	if err != nil {
		return nil, fmt.Errorf("catalog: renditions of %s: %w", assetKey, err)
	}
	defer rows.Close()

	var renditions []Rendition
	for rows.Next() {
		var r Rendition
		var created string
		if err := rows.Scan(&r.AssetKey, &r.Name, &r.Key, &r.ContentType, &r.Width, &r.Height,
			&r.Size, &r.Digest, &created); err != nil {
			return nil, fmt.Errorf("catalog: read rendition: %w", err)
		}
		r.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		renditions = append(renditions, r)
	}
	return renditions, rows.Err()
}

// Enqueue asks for an asset's renditions to be produced. Asking twice while
// the first is outstanding changes nothing. Cost ranks the work, cheapest
// first; derive.Cost says what a given content type is.
func (db *DB) Enqueue(ctx context.Context, assetKey string, cost int, now time.Time) error {
	stamp := now.UTC().Format(time.RFC3339Nano)
	_, err := db.sql.ExecContext(ctx, `
		INSERT INTO jobs (asset_key, state, attempts, next_attempt_at, cost, created_at, updated_at)
		VALUES (?, 'pending', 0, ?, ?, ?, ?)
		ON CONFLICT (asset_key) DO NOTHING`,
		assetKey, stamp, cost, stamp, stamp)
	if err != nil {
		return fmt.Errorf("catalog: enqueue %s: %w", assetKey, err)
	}
	return nil
}

// ClaimJob takes the cheapest job that is due, the oldest among equals, or
// returns ErrNotFound when there is nothing to do.
func (db *DB) ClaimJob(ctx context.Context, now time.Time) (Job, error) {
	stamp := now.UTC().Format(time.RFC3339Nano)
	row := db.sql.QueryRowContext(ctx, `
		UPDATE jobs SET state = 'running', updated_at = ?
		WHERE asset_key = (
			SELECT asset_key FROM jobs
			WHERE state = 'pending' AND next_attempt_at <= ?
			ORDER BY cost, next_attempt_at LIMIT 1
		)
		RETURNING asset_key, state, attempts, last_error`, stamp, stamp)

	var job Job
	err := row.Scan(&job.AssetKey, &job.State, &job.Attempts, &job.LastError)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("catalog: claim job: %w", err)
	}
	return job, nil
}

// CompleteJob removes finished work, recording what it was and how long it
// took in the derivations log on the way out.
func (db *DB) CompleteJob(ctx context.Context, assetKey string) error {
	db.logDerivation(ctx, assetKey, "ok", "", time.Now().UTC())
	if _, err := db.sql.ExecContext(ctx, `DELETE FROM jobs WHERE asset_key = ?`, assetKey); err != nil {
		return fmt.Errorf("catalog: complete %s: %w", assetKey, err)
	}
	return nil
}

// FailJob records an attempt that did not work. It goes back in the queue
// until it has failed maxAttempts times, after which it stays failed and stops
// consuming the worker -- a job that cannot succeed should be visible, not
// retried forever.
func (db *DB) FailJob(ctx context.Context, assetKey, reason string, retryAt time.Time, maxAttempts int) error {
	db.logDerivation(ctx, assetKey, "failed", reason, time.Now().UTC())
	_, err := db.sql.ExecContext(ctx, `
		UPDATE jobs
		SET attempts = attempts + 1,
		    state = CASE WHEN attempts + 1 >= ? THEN 'failed' ELSE 'pending' END,
		    next_attempt_at = ?,
		    last_error = ?,
		    updated_at = ?
		WHERE asset_key = ?`,
		maxAttempts, retryAt.UTC().Format(time.RFC3339Nano), reason,
		time.Now().UTC().Format(time.RFC3339Nano), assetKey)
	if err != nil {
		return fmt.Errorf("catalog: fail %s: %w", assetKey, err)
	}
	return nil
}

// AbandonJob fails a job for good, whatever attempts it has left. It is for a
// worker that has seen something no retry can change -- bytes that are not
// what they claim, an image too large to decode -- so the reason is recorded
// and shown rather than tried again.
func (db *DB) AbandonJob(ctx context.Context, assetKey, reason string) error {
	db.logDerivation(ctx, assetKey, "failed", reason, time.Now().UTC())
	_, err := db.sql.ExecContext(ctx, `
		UPDATE jobs
		SET attempts = attempts + 1, state = 'failed', last_error = ?, updated_at = ?
		WHERE asset_key = ?`,
		reason, time.Now().UTC().Format(time.RFC3339Nano), assetKey)
	if err != nil {
		return fmt.Errorf("catalog: abandon %s: %w", assetKey, err)
	}
	return nil
}

// ReleaseClaimedJobs puts work that was in flight back in the queue. A process
// that dies mid-job leaves its row saying "running"; without this, that asset
// would never get its renditions.
//
// The release counts as an attempt, which is the whole point: a job that KILLS
// its worker never reaches FailJob, so before this it went back to 'pending'
// with attempts still 0 and was handed straight back to the restarted worker,
// for ever. See releaseSQL.
func (db *DB) ReleaseClaimedJobs(ctx context.Context, maxAttempts int) (int64, error) {
	res, err := db.sql.ExecContext(ctx, releaseSQL(false),
		maxAttempts, maxAttempts, deathReason,
		time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, fmt.Errorf("catalog: release claimed jobs: %w", err)
	}
	return res.RowsAffected()
}

// deathReason is what a job says when it ran out of attempts without any
// worker ever reporting on it. Distinct from a reported failure on purpose:
// this is the shape of a poison pill, and it should read like one.
const deathReason = "worker stopped without reporting; out of attempts"

// releaseSQL puts running jobs back, charging each one an attempt and retiring
// it once it has used them all.
//
// Charging the attempt here is the fix for a job that takes the worker down
// with it. On 2026-08-23 a 4K video OOM-killed the rendition worker; systemd
// restarted it, it claimed the same job, and died again, and because nothing
// ever called FailJob the attempt count stayed at zero and the queue was
// blocked for every namespace until a human noticed. Bounding it here means
// the worst case is maxAttempts crashes, not an outage.
func releaseSQL(stale bool) string {
	where := "WHERE state = 'running'"
	if stale {
		where += " AND updated_at < ?"
	}
	return `
		UPDATE jobs
		SET attempts = attempts + 1,
		    state = CASE WHEN attempts + 1 >= ? THEN 'failed' ELSE 'pending' END,
		    last_error = CASE WHEN attempts + 1 >= ? THEN ? ELSE last_error END,
		    updated_at = ?
		` + where
}

// DeleteRenditions forgets an asset's derived forms so they can be made again.
//
// It removes rows, not objects: the old bytes stay in storage under their own
// keys, unreferenced and harmless, because a key names its content and there
// is no delete in this service. This is what makes changing what a rendition
// looks like -- a different format, a different width -- something an operator
// can do rather than a reason to re-upload everything.
func (db *DB) DeleteRenditions(ctx context.Context, assetKey string) error {
	if _, err := db.sql.ExecContext(ctx, `DELETE FROM renditions WHERE asset_key = ?`, assetKey); err != nil {
		return fmt.Errorf("catalog: delete renditions of %s: %w", assetKey, err)
	}
	return nil
}

// ReleaseStaleJobs puts back work that has been claimed for too long. With the
// worker in this process, a crash is caught at startup; with the worker on
// another machine, nothing local notices it dying, so a claim that has gone
// quiet has to time out instead.
func (db *DB) ReleaseStaleJobs(ctx context.Context, before time.Time, maxAttempts int) (int64, error) {
	res, err := db.sql.ExecContext(ctx, releaseSQL(true),
		maxAttempts, maxAttempts, deathReason,
		time.Now().UTC().Format(time.RFC3339Nano), before.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, fmt.Errorf("catalog: release stale jobs: %w", err)
	}
	return res.RowsAffected()
}

// JobFor returns the outstanding job for an asset, or ErrNotFound when there
// is none -- which means either it finished or it was never asked for.
func (db *DB) JobFor(ctx context.Context, assetKey string) (Job, error) {
	row := db.sql.QueryRowContext(ctx,
		`SELECT asset_key, state, attempts, last_error FROM jobs WHERE asset_key = ?`, assetKey)

	var job Job
	err := row.Scan(&job.AssetKey, &job.State, &job.Attempts, &job.LastError)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("catalog: job for %s: %w", assetKey, err)
	}
	return job, nil
}
