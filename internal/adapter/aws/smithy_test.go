package aws

import (
	"strings"
	"testing"

	"github.com/syncmein/reevego-api-catalog/internal/schema"
)

func TestParseSmithy(t *testing.T) {
	raw := `{
		"smithy": "2.0",
		"shapes": {
			"com.amazonaws.s3#S3": {
				"type": "service",
				"version": "2006-03-01",
				"operations": [{"target": "com.amazonaws.s3#ListBuckets"}]
			},
			"com.amazonaws.s3#ListBuckets": {
				"type": "operation",
				"traits": {
					"smithy.api#readonly": {},
					"smithy.api#http": {"method": "GET", "uri": "/"},
					"smithy.api#documentation": "Returns a list of all buckets."
				},
				"input": {"target": "com.amazonaws.s3#ListBucketsRequest"}
			},
			"com.amazonaws.s3#ListBucketsRequest": {
				"type": "structure",
				"members": {
					"BucketRegion": {"target": "smithy.api#String", "traits": {"smithy.api#required": {}}}
				}
			},
			"smithy.api#String": {"type": "string"}
		}
	}`
	src := schema.SourceConfig{Provider: "aws", SourceID: "aws-models", Format: "smithy-ast-v2"}
	b, err := ParseSmithy(src, "s3", "rev-s3", "https://github.com/aws/api-models-aws", []byte(raw))
	if err != nil {
		t.Fatalf("ParseSmithy: %v", err)
	}
	if len(b.Operations) != 1 || b.Operations[0].Name != "ListBuckets" || !b.Operations[0].ReadOnlyHint {
		t.Fatalf("unexpected operation: %+v", b.Operations)
	}
	if !strings.Contains(b.Docs[0].RequestSchemaJSON, "BucketRegion") {
		t.Fatalf("expected nested input shape expanded: %s", b.Docs[0].RequestSchemaJSON)
	}
}
