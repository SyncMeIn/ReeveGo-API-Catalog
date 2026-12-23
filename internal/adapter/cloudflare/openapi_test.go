package cloudflare

import (
	"strings"
	"testing"

	"github.com/syncmein/reevego-api-catalog/internal/schema"
)

func TestParseOpenAPI(t *testing.T) {
	raw := `{
		"info": {"title": "Cloudflare Zones", "version": "4.0.0"},
		"components": {
			"schemas": {
				"Zone": {"type": "object", "properties": {"id": {"type": "string"}, "name": {"type": "string"}}}
			}
		},
		"paths": {
			"/zones": {
				"get": {
					"operationId": "listZones",
					"summary": "List zones in account",
					"parameters": [{"name": "name", "in": "query", "required": false, "schema": {"type": "string"}}],
					"responses": {"200": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/Zone"}}}}}
				}
			}
		}
	}`
	src := schema.SourceConfig{Provider: "cloudflare", SourceID: "cf", Format: "openapi-v3"}
	b, err := ParseOpenAPI(src, "zones", "commit-abc", "https://github.com/cloudflare/api-schemas", []byte(raw))
	if err != nil {
		t.Fatalf("ParseOpenAPI: %v", err)
	}
	if len(b.Operations) != 1 || !b.Operations[0].ReadOnlyHint || b.Operations[0].Name != "listZones" {
		t.Fatalf("unexpected op: %+v", b.Operations)
	}
	if !strings.Contains(b.Docs[0].ResponseSchemaJSON, `"name"`) {
		t.Fatalf("expected $ref Zone expanded in response schema: %s", b.Docs[0].ResponseSchemaJSON)
	}
}
