// Package index builds and queries the standalone read-only cloud_api_docs.db SQLite + FTS5 catalog.
package index

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/syncmein/reevego-api-catalog/internal/schema"
)

const ddl = `
CREATE TABLE cloud_api_sources (
	source_id    TEXT PRIMARY KEY,
	provider     TEXT NOT NULL,
	source_url   TEXT NOT NULL,
	format       TEXT NOT NULL,
	license      TEXT NOT NULL,
	last_sync_at INTEGER NOT NULL
) WITHOUT ROWID;

CREATE TABLE cloud_api_snapshots (
	snapshot_id    TEXT PRIMARY KEY,
	schema_version INTEGER NOT NULL,
	built_at       INTEGER NOT NULL,
	product_count  INTEGER NOT NULL,
	op_count       INTEGER NOT NULL,
	revisions_json TEXT NOT NULL
) WITHOUT ROWID;

CREATE TABLE cloud_api_products (
	provider         TEXT NOT NULL,
	product          TEXT NOT NULL,
	display_name     TEXT NOT NULL,
	api_version      TEXT NOT NULL,
	endpoint_summary TEXT NOT NULL DEFAULT '',
	coverage         TEXT NOT NULL DEFAULT 'unknown',
	source_id        TEXT NOT NULL,
	source_revision  TEXT NOT NULL,
	PRIMARY KEY (provider, product, api_version)
) WITHOUT ROWID;

CREATE TABLE cloud_api_operations (
	operation_id    TEXT PRIMARY KEY,
	provider        TEXT NOT NULL,
	product         TEXT NOT NULL,
	api_version     TEXT NOT NULL,
	name            TEXT NOT NULL,
	summary         TEXT NOT NULL DEFAULT '',
	method          TEXT NOT NULL DEFAULT '',
	path_or_action  TEXT NOT NULL DEFAULT '',
	deprecated      INTEGER NOT NULL DEFAULT 0,
	read_only_hint  INTEGER NOT NULL DEFAULT 0,
	param_names_csv TEXT NOT NULL DEFAULT '',
	search_tokens   TEXT NOT NULL DEFAULT '',
	source_id       TEXT NOT NULL,
	source_ref      TEXT NOT NULL DEFAULT '',
	source_url      TEXT NOT NULL DEFAULT '',
	source_revision TEXT NOT NULL DEFAULT ''
) WITHOUT ROWID;

CREATE INDEX idx_ops_lookup ON cloud_api_operations(provider, product, api_version, name);

CREATE TABLE cloud_api_operation_docs (
	operation_id         TEXT PRIMARY KEY,
	description          TEXT NOT NULL DEFAULT '',
	request_schema_json  TEXT NOT NULL DEFAULT '{}',
	response_schema_json TEXT NOT NULL DEFAULT '{}',
	examples_json        TEXT NOT NULL DEFAULT '{}',
	calling_hint_json    TEXT NOT NULL DEFAULT '',
	raw_ref              TEXT NOT NULL DEFAULT '',
	content_hash         TEXT NOT NULL
) WITHOUT ROWID;

CREATE VIRTUAL TABLE cloud_api_fts USING fts5(
	operation_id UNINDEXED,
	provider,
	product,
	name,
	summary,
	param_names,
	search_tokens
);
`

// SearchHit is a compact result returned by SearchOperations.
type SearchHit struct {
	OperationID    string   `json:"operation_id"`
	Provider       string   `json:"provider"`
	Product        string   `json:"product"`
	APIVersion     string   `json:"api_version"`
	Name           string   `json:"name"`
	Summary        string   `json:"summary"`
	Method         string   `json:"method"`
	PathOrAction   string   `json:"path_or_action"`
	ReadOnlyHint   bool     `json:"read_only_hint"`
	ParamNames     []string `json:"param_names,omitempty"`
	SourceURL      string   `json:"source_url"`
	SourceRevision string   `json:"source_revision"`
}

// OperationDetail combines summary and lazy-loaded schema docs.
type OperationDetail struct {
	SearchHit
	Description        string              `json:"description"`
	RequestSchemaJSON  string              `json:"request_schema_json"`
	ResponseSchemaJSON string              `json:"response_schema_json"`
	CallingHint        *schema.CallingHint `json:"calling_hint,omitempty"`
	RawRef             string              `json:"raw_ref"`
	ContentHash        string              `json:"content_hash"`
}

// Build writes a brand-new SQLite FTS5 catalog atomically to outPath and verifies integrity.
func Build(ctx context.Context, outPath, snapshotID string, bundles []schema.ParsedBundle) (schema.SnapshotManifest, error) {
	totalOps := 0
	for _, b := range bundles {
		totalOps += len(b.Operations)
	}
	if totalOps == 0 {
		return schema.SnapshotManifest{}, errors.New("index: refusing to publish empty catalog (0 operations)")
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return schema.SnapshotManifest{}, err
	}
	tmpPath := outPath + ".tmp"
	_ = os.Remove(tmpPath)

	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(tmpPath)+"?_pragma=journal_mode(DELETE)&_pragma=synchronous(FULL)")
	if err != nil {
		return schema.SnapshotManifest{}, err
	}
	defer func() {
		_ = db.Close()
		_ = os.Remove(tmpPath)
	}()
	db.SetMaxOpenConns(1)

	if _, err := db.ExecContext(ctx, ddl); err != nil {
		return schema.SnapshotManifest{}, fmt.Errorf("index: init schema: %w", err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return schema.SnapshotManifest{}, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	revisions := map[string]string{}
	byProvider := map[string]int{}
	productCount := 0
	opCount := 0
	seenOps := map[string]struct{}{}

	for _, b := range bundles {
		revisions[b.Source.SourceID] = b.SourceRevision
		if _, err := tx.ExecContext(ctx, `
			INSERT OR REPLACE INTO cloud_api_sources(source_id, provider, source_url, format, license, last_sync_at)
			VALUES (?, ?, ?, ?, ?, ?)`,
			b.Source.SourceID, b.Source.Provider, b.Source.BaseURL, b.Source.Format, b.Source.License, now.Unix(),
		); err != nil {
			return schema.SnapshotManifest{}, err
		}
		for _, p := range b.Products {
			if _, err := tx.ExecContext(ctx, `
				INSERT OR REPLACE INTO cloud_api_products(provider, product, display_name, api_version, endpoint_summary, coverage, source_id, source_revision)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				p.Provider, p.Product, p.DisplayName, p.APIVersion, p.EndpointSummary, p.Coverage, p.SourceID, p.SourceRevision,
			); err != nil {
				return schema.SnapshotManifest{}, err
			}
			productCount++
		}
		docByID := make(map[string]schema.OperationDoc, len(b.Docs))
		for _, d := range b.Docs {
			docByID[d.OperationID] = d
		}
		for _, op := range b.Operations {
			if _, dup := seenOps[op.OperationID]; dup {
				continue
			}
			seenOps[op.OperationID] = struct{}{}
			paramCSV := strings.Join(op.ParamNames, ",")
			tokens := schema.SplitSearchTokens(op.Provider, op.Product, op.Name, op.Summary, op.PathOrAction, paramCSV)
			dep, ro := 0, 0
			if op.Deprecated {
				dep = 1
			}
			if op.ReadOnlyHint {
				ro = 1
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO cloud_api_operations(
					operation_id, provider, product, api_version, name, summary, method, path_or_action,
					deprecated, read_only_hint, param_names_csv, search_tokens, source_id, source_ref, source_url, source_revision
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				op.OperationID, op.Provider, op.Product, op.APIVersion, op.Name, op.Summary, op.Method, op.PathOrAction,
				dep, ro, paramCSV, tokens, op.SourceID, op.SourceRef, op.SourceURL, op.SourceRevision,
			); err != nil {
				return schema.SnapshotManifest{}, err
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO cloud_api_fts(operation_id, provider, product, name, summary, param_names, search_tokens)
				VALUES (?, ?, ?, ?, ?, ?, ?)`,
				op.OperationID, op.Provider, op.Product, op.Name, op.Summary, paramCSV, tokens,
			); err != nil {
				return schema.SnapshotManifest{}, err
			}
			if d, ok := docByID[op.OperationID]; ok {
				hintJSON := ""
				if d.CallingHint != nil {
					if hb, merr := json.Marshal(d.CallingHint); merr == nil {
						hintJSON = string(hb)
					}
				}
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO cloud_api_operation_docs(
						operation_id, description, request_schema_json, response_schema_json,
						examples_json, calling_hint_json, raw_ref, content_hash
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
					d.OperationID, d.Description, d.RequestSchemaJSON, d.ResponseSchemaJSON,
					d.ExamplesJSON, hintJSON, d.RawRef, d.ContentHash,
				); err != nil {
					return schema.SnapshotManifest{}, err
				}
			}
			byProvider[op.Provider]++
			opCount++
		}
	}

	revJSON, _ := json.Marshal(revisions)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO cloud_api_snapshots(snapshot_id, schema_version, built_at, product_count, op_count, revisions_json)
		VALUES (?, ?, ?, ?, ?, ?)`,
		snapshotID, schema.SchemaVersion, now.Unix(), productCount, opCount, string(revJSON),
	); err != nil {
		return schema.SnapshotManifest{}, err
	}
	if err := tx.Commit(); err != nil {
		return schema.SnapshotManifest{}, err
	}
	if _, err := db.ExecContext(ctx, `VACUUM`); err != nil {
		return schema.SnapshotManifest{}, err
	}
	if err := db.Close(); err != nil {
		return schema.SnapshotManifest{}, err
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		return schema.SnapshotManifest{}, err
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		return schema.SnapshotManifest{}, err
	}
	return schema.SnapshotManifest{
		SchemaVersion:  schema.SchemaVersion,
		SnapshotID:     snapshotID,
		BuiltAt:        now.Format(time.RFC3339),
		DBFile:         filepath.Base(outPath),
		DBSHA256:       schema.SHA256Hex(raw),
		DBSizeBytes:    int64(len(raw)),
		ProductCount:   productCount,
		OperationCount: opCount,
		ByProvider:     byProvider,
		Revisions:      revisions,
	}, nil
}

// OpenReadOnly opens an existing cloud_api_docs.db in read-only mode.
func OpenReadOnly(path string) (*sql.DB, error) {
	dsn := "file:" + filepath.ToSlash(path) + "?mode=ro&_pragma=busy_timeout(3000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// SearchOperations performs FTS5 search with optional provider/product filters (default limit 10).
func SearchOperations(ctx context.Context, db *sql.DB, provider, product, query string, limit int) ([]SearchHit, error) {
	if limit <= 0 || limit > 25 {
		limit = 10
	}
	ftsTokens := schema.SplitSearchTokens(query)
	if ftsTokens == "" {
		return nil, nil
	}
	parts := strings.Fields(ftsTokens)
	matchParts := make([]string, 0, len(parts))
	for _, p := range parts {
		matchParts = append(matchParts, `"`+strings.ReplaceAll(p, `"`, `""`)+`"*`)
	}
	matchExpr := strings.Join(matchParts, " ")

	sqlStr := `
		SELECT o.operation_id, o.provider, o.product, o.api_version, o.name, o.summary,
		       o.method, o.path_or_action, o.read_only_hint, o.param_names_csv, o.source_url, o.source_revision
		FROM cloud_api_fts f
		JOIN cloud_api_operations o ON o.operation_id = f.operation_id
		WHERE cloud_api_fts MATCH ?`
	args := []any{matchExpr}
	if provider != "" {
		sqlStr += ` AND o.provider = ?`
		args = append(args, provider)
	}
	if product != "" {
		sqlStr += ` AND LOWER(o.product) = LOWER(?)`
		args = append(args, product)
	}
	sqlStr += ` ORDER BY bm25(cloud_api_fts) LIMIT ?`
	args = append(args, limit)

	rows, err := db.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SearchHit
	for rows.Next() {
		var h SearchHit
		var ro int
		var csv string
		if err := rows.Scan(&h.OperationID, &h.Provider, &h.Product, &h.APIVersion, &h.Name, &h.Summary,
			&h.Method, &h.PathOrAction, &ro, &csv, &h.SourceURL, &h.SourceRevision); err != nil {
			return nil, err
		}
		h.ReadOnlyHint = ro != 0
		if csv != "" {
			h.ParamNames = strings.Split(csv, ",")
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// GetOperation returns the full detail record for a single operation_id.
func GetOperation(ctx context.Context, db *sql.DB, operationID string) (OperationDetail, error) {
	var d OperationDetail
	var ro int
	var csv, hintJSON string
	err := db.QueryRowContext(ctx, `
		SELECT o.operation_id, o.provider, o.product, o.api_version, o.name, o.summary,
		       o.method, o.path_or_action, o.read_only_hint, o.param_names_csv, o.source_url, o.source_revision,
		       doc.description, doc.request_schema_json, doc.response_schema_json, doc.calling_hint_json, doc.raw_ref, doc.content_hash
		FROM cloud_api_operations o
		JOIN cloud_api_operation_docs doc ON doc.operation_id = o.operation_id
		WHERE o.operation_id = ?`, operationID).Scan(
		&d.OperationID, &d.Provider, &d.Product, &d.APIVersion, &d.Name, &d.Summary,
		&d.Method, &d.PathOrAction, &ro, &csv, &d.SourceURL, &d.SourceRevision,
		&d.Description, &d.RequestSchemaJSON, &d.ResponseSchemaJSON, &hintJSON, &d.RawRef, &d.ContentHash,
	)
	if err != nil {
		return OperationDetail{}, err
	}
	d.ReadOnlyHint = ro != 0
	if csv != "" {
		d.ParamNames = strings.Split(csv, ",")
	}
	if hintJSON != "" {
		var h schema.CallingHint
		if json.Unmarshal([]byte(hintJSON), &h) == nil {
			d.CallingHint = &h
		}
	}
	return d, nil
}
