package index

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syncmein/reevego-api-catalog/internal/adapter/aliyun"
	"github.com/syncmein/reevego-api-catalog/internal/schema"
)

func TestBuildSearchGetAndEmptyFailClosed(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "cloud_api_docs.db")

	// Empty catalog must fail closed.
	if _, err := Build(ctx, dbPath, "empty", nil); err == nil {
		t.Fatal("expected error building empty catalog")
	}

	raw := `{
		"info": {"title": "ESA", "product": "ESA", "version": "2024-09-10"},
		"endpoints": [{"regionId": "cn-hangzhou", "endpoint": "esa.cn-hangzhou.aliyuncs.com"}],
		"components": {"schemas": {"FieldItem": {"type": "object", "properties": {"FieldName": {"type": "string"}}}}},
		"apis": {
			"DescribeSiteTimeSeriesData": {
				"summary": "Query site time series traffic metrics",
				"methods": ["POST"],
				"path": "/",
				"parameters": [
					{"name": "SiteId", "in": "query", "required": true, "schema": {"type": "string"}},
					{"name": "Fields", "in": "body", "required": true, "schema": {"type": "array", "items": {"$ref": "#/components/schemas/FieldItem"}}}
				],
				"responses": {}
			}
		}
	}`
	src := schema.SourceConfig{Provider: "alibaba", SourceID: "aliyun-meta", Format: "aliyun-meta-v1", BaseURL: "https://api.aliyun.com", License: "Apache-2.0"}
	bundle, err := aliyun.ParseAPIDocs(src, "ESA", "2024-09-10", "r1", "https://api.aliyun.com/esa", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := Build(ctx, dbPath, "snap-1", []schema.ParsedBundle{bundle})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if manifest.OperationCount != 1 || manifest.ProductCount != 1 || manifest.DBSHA256 == "" {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}

	ro, err := OpenReadOnly(dbPath)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer ro.Close()

	// CamelCase split search should match "time series" -> DescribeSiteTimeSeriesData.
	hits, err := SearchOperations(ctx, ro, "alibaba", "ESA", "time series", 10)
	if err != nil || len(hits) != 1 || hits[0].Name != "DescribeSiteTimeSeriesData" {
		t.Fatalf("SearchOperations failed: hits=%+v err=%v", hits, err)
	}
	det, err := GetOperation(ctx, ro, hits[0].OperationID)
	if err != nil || !strings.Contains(det.RequestSchemaJSON, "FieldName") || det.CallingHint == nil {
		t.Fatalf("GetOperation failed: det=%+v err=%v", det, err)
	}
}
