// Package aws parses AWS Smithy JSON AST v2 models into the neutral catalog model.
package aws

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/syncmein/reevego-api-catalog/internal/schema"
)

type smithyModel struct {
	Smithy string                 `json:"smithy"`
	Shapes map[string]smithyShape `json:"shapes"`
}

type smithyShape struct {
	Type    string                  `json:"type"`
	Version string                  `json:"version"`
	Traits  map[string]any          `json:"traits"`
	Input   *smithyTarget           `json:"input"`
	Output  *smithyTarget           `json:"output"`
	Members map[string]smithyTarget `json:"members"`
	Member  *smithyTarget           `json:"member"`
	Ops     []smithyTarget          `json:"operations"`
}

type smithyTarget struct {
	Target string         `json:"target"`
	Traits map[string]any `json:"traits"`
}

// ParseSmithy parses an AWS Smithy JSON AST model offline with nested shape expansion.
func ParseSmithy(src schema.SourceConfig, product, revision, sourceURL string, raw []byte) (schema.ParsedBundle, error) {
	var m smithyModel
	if err := json.Unmarshal(raw, &m); err != nil {
		return schema.ParsedBundle{}, err
	}
	if revision == "" {
		revision = schema.SHA256Hex(raw)[:12]
	}
	bundle := schema.ParsedBundle{
		Source:         src,
		SourceRevision: revision,
	}

	var svcID string
	var svc smithyShape
	for id, sh := range m.Shapes {
		if sh.Type == "service" {
			svcID, svc = id, sh
			break
		}
	}
	if svcID == "" {
		return schema.ParsedBundle{}, fmt.Errorf("aws: no service shape found in Smithy model")
	}
	if product == "" {
		product = shortName(svcID)
	}
	ver := svc.Version
	if ver == "" {
		ver = "latest"
	}
	bundle.Products = append(bundle.Products, schema.Product{
		Provider:       "aws",
		Product:        product,
		DisplayName:    product,
		APIVersion:     ver,
		Coverage:       "complete",
		SourceID:       src.SourceID,
		SourceRevision: revision,
	})

	opTargets := make([]string, 0, len(svc.Ops))
	for _, op := range svc.Ops {
		opTargets = append(opTargets, op.Target)
	}
	sort.Strings(opTargets)

	for _, target := range opTargets {
		sh, ok := m.Shapes[target]
		if !ok || sh.Type != "operation" {
			continue
		}
		name := shortName(target)
		opID := fmt.Sprintf("aws/%s/%s/%s", product, ver, name)
		method, path := "POST", "/"
		if httpTrait, ok := sh.Traits["smithy.api#http"].(map[string]any); ok {
			if mm, ok := httpTrait["method"].(string); ok && mm != "" {
				method = strings.ToUpper(mm)
			}
			if uu, ok := httpTrait["uri"].(string); ok && uu != "" {
				path = uu
			}
		}
		_, readOnly := sh.Traits["smithy.api#readonly"]
		_, deprecated := sh.Traits["smithy.api#deprecated"]
		docText, _ := sh.Traits["smithy.api#documentation"].(string)

		var paramNames []string
		reqObj := map[string]any{"type": "object", "properties": map[string]any{}}
		if sh.Input != nil {
			reqObj = expandShape(sh.Input.Target, m.Shapes, 0, map[string]bool{})
			if props, ok := reqObj["properties"].(map[string]any); ok {
				for k := range props {
					paramNames = append(paramNames, k)
				}
				sort.Strings(paramNames)
			}
		}
		respObj := map[string]any{"type": "object"}
		if sh.Output != nil {
			respObj = expandShape(sh.Output.Target, m.Shapes, 0, map[string]bool{})
		}
		reqBytes, _ := json.Marshal(reqObj)
		respBytes, _ := json.Marshal(respObj)
		reqJSON := schema.TruncateJSON(string(reqBytes), schema.MaxDocJSONBytes)
		respJSON := schema.TruncateJSON(string(respBytes), schema.MaxDocJSONBytes)
		toolHint := "cloud_api_call"
		if readOnly {
			toolHint = "cloud_api_query"
		}
		bundle.Operations = append(bundle.Operations, schema.Operation{
			OperationID:    opID,
			Provider:       "aws",
			Product:        product,
			APIVersion:     ver,
			Name:           name,
			Summary:        strings.TrimSpace(docText),
			Method:         method,
			PathOrAction:   path,
			Deprecated:     deprecated,
			ReadOnlyHint:   readOnly,
			ParamNames:     paramNames,
			SourceID:       src.SourceID,
			SourceRef:      target,
			SourceURL:      sourceURL,
			SourceRevision: revision,
		})
		bundle.Docs = append(bundle.Docs, schema.OperationDoc{
			OperationID:        opID,
			Description:        strings.TrimSpace(docText),
			RequestSchemaJSON:  reqJSON,
			ResponseSchemaJSON: respJSON,
			ExamplesJSON:       "{}",
			CallingHint: &schema.CallingHint{
				Protocol:    "api_aws_sigv4",
				ToolHint:    toolHint,
				Method:      method,
				DefaultPath: path,
			},
			RawRef:      sourceURL + "#" + target,
			ContentHash: schema.SHA256Hex([]byte(reqJSON + "\x00" + respJSON + "\x00" + docText)),
		})
	}
	return bundle, nil
}

func expandShape(id string, shapes map[string]smithyShape, depth int, seen map[string]bool) map[string]any {
	if depth >= schema.MaxSchemaExpandDepth {
		return map[string]any{"type": shortName(id), "truncated_depth": true}
	}
	if seen[id] {
		return map[string]any{"shape": shortName(id), "circular": true}
	}
	sh, ok := shapes[id]
	if !ok {
		return map[string]any{"type": shortName(id)}
	}
	next := map[string]bool{}
	for k, v := range seen {
		next[k] = v
	}
	next[id] = true

	switch sh.Type {
	case "structure":
		props := map[string]any{}
		var req []string
		for mName, mem := range sh.Members {
			entry := expandShape(mem.Target, shapes, depth+1, next)
			if _, isReq := mem.Traits["smithy.api#required"]; isReq {
				req = append(req, mName)
			}
			if doc, ok := mem.Traits["smithy.api#documentation"].(string); ok && doc != "" {
				entry["description"] = doc
			}
			props[mName] = entry
		}
		sort.Strings(req)
		out := map[string]any{"type": "object", "properties": props}
		if len(req) > 0 {
			out["required"] = req
		}
		return out
	case "list":
		out := map[string]any{"type": "array"}
		if sh.Member != nil {
			out["items"] = expandShape(sh.Member.Target, shapes, depth+1, next)
		}
		return out
	case "enum":
		var vals []string
		for name := range sh.Members {
			vals = append(vals, name)
		}
		sort.Strings(vals)
		return map[string]any{"type": "string", "enum": vals}
	default:
		return map[string]any{"type": sh.Type}
	}
}

func shortName(id string) string {
	if idx := strings.LastIndex(id, "#"); idx >= 0 {
		return id[idx+1:]
	}
	return id
}
