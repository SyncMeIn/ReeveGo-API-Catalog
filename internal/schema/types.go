// Package schema defines the neutral cloud API metadata model stored in cloud_api_docs.db.
package schema

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode"
)

const (
	// SchemaVersion is incremented whenever the SQLite table layout changes incompatibly.
	SchemaVersion = 1

	// MaxSchemaExpandDepth limits recursive $ref / shape expansion to avoid blowup and cycles.
	MaxSchemaExpandDepth = 10

	// MaxDocJSONBytes caps serialized request/response schema JSON per operation.
	MaxDocJSONBytes = 64 << 10 // 64 KiB
)

// CallingHint gives Reeve-Go agents the protocol-level invocation skeleton without granting permission.
type CallingHint struct {
	Protocol        string   `json:"protocol"`
	ToolHint        string   `json:"tool_hint"`
	Method          string   `json:"method,omitempty"`
	DefaultPath     string   `json:"default_path,omitempty"`
	RequiredHeaders []string `json:"required_headers,omitempty"`
	Notes           string   `json:"notes,omitempty"`
}

// SourceConfig describes an allowlisted upstream metadata source in manifests/sources.json.
type SourceConfig struct {
	Provider    string          `json:"provider"`     // alibaba | cloudflare | aws
	SourceID    string          `json:"source_id"`    // stable identifier
	Format      string          `json:"format"`       // aliyun-meta-v1 | openapi-v3 | smithy-ast-v2
	BaseURL     string          `json:"base_url"`     // fixed allowlisted HTTPS base URL
	AllowedHost string          `json:"allowed_host"` // exact host required for all outbound fetches
	License     string          `json:"license"`
	Enabled     bool            `json:"enabled"`
	Refresh     string          `json:"refresh"` // daily | weekly
	Include     []IncludeFilter `json:"include,omitempty"`
}

// IncludeFilter narrows which products/services and API versions are included in a snapshot.
type IncludeFilter struct {
	Product  string   `json:"product"`
	Versions []string `json:"versions,omitempty"`
}

// Product describes a cloud service/product catalog entry.
type Product struct {
	Provider        string `json:"provider"`
	Product         string `json:"product"`
	DisplayName     string `json:"display_name"`
	APIVersion      string `json:"api_version"`
	EndpointSummary string `json:"endpoint_summary"`
	Coverage        string `json:"coverage"` // complete | partial | preview | unknown
	SourceID        string `json:"source_id"`
	SourceRevision  string `json:"source_revision"`
}

// Operation is the lightweight searchable summary row stored in cloud_api_operations.
type Operation struct {
	OperationID    string   `json:"operation_id"`
	Provider       string   `json:"provider"`
	Product        string   `json:"product"`
	APIVersion     string   `json:"api_version"`
	Name           string   `json:"name"`
	Summary        string   `json:"summary"`
	Method         string   `json:"method"`
	PathOrAction   string   `json:"path_or_action"`
	Deprecated     bool     `json:"deprecated"`
	ReadOnlyHint   bool     `json:"read_only_hint"` // informational only; never authorizes execution
	ParamNames     []string `json:"param_names,omitempty"`
	SourceID       string   `json:"source_id"`
	SourceRef      string   `json:"source_ref"`
	SourceURL      string   `json:"source_url"`
	SourceRevision string   `json:"source_revision"`
}

// OperationDoc holds the detailed, bounded contract JSON for lazy loading.
type OperationDoc struct {
	OperationID        string       `json:"operation_id"`
	Description        string       `json:"description"`
	RequestSchemaJSON  string       `json:"request_schema_json"`
	ResponseSchemaJSON string       `json:"response_schema_json"`
	ExamplesJSON       string       `json:"examples_json"`
	CallingHint        *CallingHint `json:"calling_hint,omitempty"`
	RawRef             string       `json:"raw_ref"`
	ContentHash        string       `json:"content_hash"`
}

// ParsedBundle is the output returned by a provider adapter.
type ParsedBundle struct {
	Source         SourceConfig
	SourceRevision string
	Products       []Product
	Operations     []Operation
	Docs           []OperationDoc
}

// SnapshotManifest is published alongside cloud_api_docs.db for verification and rollback.
type SnapshotManifest struct {
	SchemaVersion  int               `json:"schema_version"`
	SnapshotID     string            `json:"snapshot_id"`
	BuiltAt        string            `json:"built_at"`
	DBFile         string            `json:"db_file"`
	DBSHA256       string            `json:"db_sha256"`
	DBSizeBytes    int64             `json:"db_size_bytes"`
	GzipFile       string            `json:"gzip_file,omitempty"`
	GzipSHA256     string            `json:"gzip_sha256,omitempty"`
	GzipSizeBytes  int64             `json:"gzip_size_bytes,omitempty"`
	ProductCount   int               `json:"product_count"`
	OperationCount int               `json:"operation_count"`
	ByProvider     map[string]int    `json:"by_provider"`
	Revisions      map[string]string `json:"revisions"`
}

// SHA256Hex returns the lowercase hex SHA-256 digest of b.
func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// SplitSearchTokens splits CamelCase, snake_case, kebab-case, and path delimiters into lowercase tokens
// so SQLite FTS5 matches natural-language and partial API queries reliably.
func SplitSearchTokens(parts ...string) string {
	var tokens []string
	seen := map[string]struct{}{}
	add := func(tok string) {
		t := strings.ToLower(strings.TrimSpace(tok))
		if len(t) < 2 {
			return
		}
		if _, ok := seen[t]; ok {
			return
		}
		seen[t] = struct{}{}
		tokens = append(tokens, t)
	}
	for _, p := range parts {
		runes := []rune(p)
		var buf []rune
		flush := func() {
			if len(buf) > 0 {
				add(string(buf))
				buf = buf[:0]
			}
		}
		for i, r := range runes {
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				flush()
				continue
			}
			if i > 0 && unicode.IsUpper(r) && len(buf) > 0 {
				prev := runes[i-1]
				nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
				if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
					flush()
				}
			}
			buf = append(buf, r)
		}
		flush()
	}
	return strings.Join(tokens, " ")
}

// TruncateJSON returns compact JSON capped at maxBytes with a safe marker if oversized.
func TruncateJSON(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "{}"
	}
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	return `{"truncated":true,"original_bytes":` + intToStr(len(s)) + `}`
}

func intToStr(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
