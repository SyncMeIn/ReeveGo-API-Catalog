package aliyun

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/syncmein/reevego-api-catalog/internal/fetch"
	"github.com/syncmein/reevego-api-catalog/internal/schema"
)

const sampleESADocs = `{
  "info": {"title": "Edge Security Acceleration", "product": "ESA", "version": "2024-09-10"},
  "endpoints": [{"regionId": "cn-hangzhou", "endpoint": "esa.cn-hangzhou.aliyuncs.com"}],
  "components": {
    "schemas": {
      "FieldItem": {
        "type": "object",
        "properties": {
          "FieldName": {"type": "string", "enum": ["Traffic", "Request"]},
          "Dimension": {"type": "array", "items": {"type": "string"}}
        }
      },
      "SelfRef": {
        "type": "object",
        "properties": {"next": {"$ref": "#/components/schemas/SelfRef"}}
      }
    }
  },
  "apis": {
    "DescribeSiteTimeSeriesData": {
      "summary": "Query site time-series traffic data",
      "methods": ["POST", "GET"],
      "path": "/",
      "parameters": [
        {"name": "SiteId", "in": "query", "required": true, "schema": {"type": "string"}},
        {"name": "Fields", "in": "body", "required": true, "schema": {"type": "array", "items": {"$ref": "#/components/schemas/FieldItem"}}},
        {"name": "Loop", "in": "body", "required": false, "schema": {"$ref": "#/components/schemas/SelfRef"}}
      ],
      "responses": {"200": {"description": "ok"}}
    }
  }
}`

func TestParseAPIDocsAndCycleGuard(t *testing.T) {
	src := schema.SourceConfig{Provider: "alibaba", SourceID: "aliyun-meta", Format: "aliyun-meta-v1"}
	b, err := ParseAPIDocs(src, "ESA", "2024-09-10", "rev1", "https://api.aliyun.com/esa", []byte(sampleESADocs))
	if err != nil {
		t.Fatalf("ParseAPIDocs: %v", err)
	}
	if len(b.Products) != 1 || len(b.Operations) != 1 || len(b.Docs) != 1 {
		t.Fatalf("unexpected bundle counts: %+v", b)
	}
	doc := b.Docs[0]
	if !strings.Contains(doc.RequestSchemaJSON, "FieldName") || !strings.Contains(doc.RequestSchemaJSON, "Dimension") {
		t.Fatalf("expected nested $ref FieldItem expanded: %s", doc.RequestSchemaJSON)
	}
	if !strings.Contains(doc.RequestSchemaJSON, "circular") {
		t.Fatalf("expected circular $ref flagged safely: %s", doc.RequestSchemaJSON)
	}
	if doc.CallingHint == nil || doc.CallingHint.ToolHint != "cloud_api_query" || doc.CallingHint.Method != "POST" {
		t.Fatalf("unexpected calling hint: %+v", doc.CallingHint)
	}
}

func TestFetchAndParse(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/meta/v1/products/ESA/versions/2024-09-10/api-docs.json" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", `"etag-1"`)
		_, _ = w.Write([]byte(sampleESADocs))
	}))
	defer ts.Close()
	u, _ := url.Parse(ts.URL)
	src := schema.SourceConfig{
		Provider:    "alibaba",
		SourceID:    "aliyun-meta",
		Format:      "aliyun-meta-v1",
		BaseURL:     ts.URL,
		AllowedHost: u.Hostname(),
		Include:     []schema.IncludeFilter{{Product: "ESA", Versions: []string{"2024-09-10"}}},
	}
	b, err := FetchAndParse(context.Background(), fetch.New(0, 0), src)
	if err != nil {
		t.Fatalf("FetchAndParse: %v", err)
	}
	if len(b.Operations) != 1 || !strings.Contains(b.SourceRevision, "etag-1") {
		t.Fatalf("unexpected fetch result: rev=%q ops=%d", b.SourceRevision, len(b.Operations))
	}
}

func TestGetOnlyEndpointWithOptionalArrayStaysGET(t *testing.T) {
	raw := `{
		"info": {"title": "ESA", "product": "ESA", "version": "2024-09-10"},
		"apis": {
			"ListSites": {
				"summary": "List sites",
				"methods": ["GET"],
				"path": "/",
				"parameters": [
					{"name": "SiteName", "in": "query", "required": false, "schema": {"type": "string"}},
					{"name": "TagFilter", "in": "query", "required": false, "schema": {"type": "array", "items": {"type": "object"}}}
				]
			}
		}
	}`
	src := schema.SourceConfig{Provider: "alibaba", SourceID: "aliyun-meta", Format: "aliyun-meta-v1"}
	b, err := ParseAPIDocs(src, "ESA", "2024-09-10", "r1", "https://api.aliyun.com/esa", []byte(raw))
	if err != nil {
		t.Fatalf("ParseAPIDocs: %v", err)
	}
	h := b.Docs[0].CallingHint
	if h == nil || h.Method != "GET" || len(h.RequiredHeaders) != 0 {
		t.Fatalf("GET-only ListSites with optional array must stay GET without Content-Type header, got %+v", h)
	}
}
