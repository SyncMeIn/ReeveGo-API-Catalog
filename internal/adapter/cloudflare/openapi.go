// Package cloudflare parses Cloudflare OpenAPI v3 schemas into the neutral catalog model.
package cloudflare

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/syncmein/reevego-api-catalog/internal/schema"
)

type openAPIDoc struct {
	Info struct {
		Title   string `json:"title"`
		Version string `json:"version"`
	} `json:"info"`
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas map[string]any `json:"schemas"`
	} `json:"components"`
}

type operationObj struct {
	OperationID string `json:"operationId"`
	Summary     string `json:"summary"`
	Description string `json:"description"`
	Deprecated  bool   `json:"deprecated"`
	Tags        []string
	Parameters  []struct {
		Name        string         `json:"name"`
		In          string         `json:"in"`
		Required    bool           `json:"required"`
		Description string         `json:"description"`
		Schema      map[string]any `json:"schema"`
	} `json:"parameters"`
	RequestBody struct {
		Content map[string]struct {
			Schema map[string]any `json:"schema"`
		} `json:"content"`
	} `json:"requestBody"`
	Responses map[string]any `json:"responses"`
}

// ParseOpenAPI parses an OpenAPI v3 JSON document (with $ref expansion capped at depth 4).
func ParseOpenAPI(src schema.SourceConfig, product, revision, sourceURL string, raw []byte) (schema.ParsedBundle, error) {
	var doc openAPIDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return schema.ParsedBundle{}, err
	}
	if product == "" {
		product = "cloudflare"
	}
	ver := doc.Info.Version
	if ver == "" {
		ver = "v4"
	}
	if revision == "" {
		revision = schema.SHA256Hex(raw)[:12]
	}
	display := doc.Info.Title
	if display == "" {
		display = product
	}
	bundle := schema.ParsedBundle{
		Source:         src,
		SourceRevision: revision,
		Products: []schema.Product{{
			Provider:        "cloudflare",
			Product:         product,
			DisplayName:     display,
			APIVersion:      ver,
			EndpointSummary: "api.cloudflare.com",
			Coverage:        "complete",
			SourceID:        src.SourceID,
			SourceRevision:  revision,
		}},
	}

	paths := make([]string, 0, len(doc.Paths))
	for p := range doc.Paths {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	for _, p := range paths {
		methods := doc.Paths[p]
		for m, rawOp := range methods {
			ml := strings.ToUpper(m)
			switch ml {
			case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD":
			default:
				continue
			}
			var op operationObj
			if err := json.Unmarshal(rawOp, &op); err != nil {
				continue
			}
			name := op.OperationID
			if name == "" {
				name = ml + " " + p
			}
			opID := fmt.Sprintf("cloudflare/%s/%s/%s", product, ver, name)
			paramNames := make([]string, 0, len(op.Parameters))
			reqProps := map[string]any{}
			var required []string
			for _, prm := range op.Parameters {
				paramNames = append(paramNames, prm.Name)
				s := expandSchema(prm.Schema, doc.Components.Schemas, 0, map[string]bool{})
				if s == nil {
					s = map[string]any{}
				}
				s["in"] = prm.In
				if prm.Description != "" {
					s["description"] = prm.Description
				}
				if prm.Required {
					required = append(required, prm.Name)
				}
				reqProps[prm.Name] = s
			}
			if body, ok := op.RequestBody.Content["application/json"]; ok && body.Schema != nil {
				reqProps["body"] = expandSchema(body.Schema, doc.Components.Schemas, 0, map[string]bool{})
				paramNames = append(paramNames, "body")
			}
			sort.Strings(paramNames)
			sort.Strings(required)
			reqObj := map[string]any{"type": "object", "properties": reqProps}
			if len(required) > 0 {
				reqObj["required"] = required
			}
			reqBytes, _ := json.Marshal(reqObj)
			respBytes, _ := json.Marshal(expandAny(op.Responses, doc.Components.Schemas, 0, map[string]bool{}))
			reqJSON := schema.TruncateJSON(string(reqBytes), schema.MaxDocJSONBytes)
			respJSON := schema.TruncateJSON(string(respBytes), schema.MaxDocJSONBytes)
			readOnly := ml == "GET" || ml == "HEAD"
			toolHint := "cloud_api_call"
			if readOnly {
				toolHint = "cloud_api_query"
			}
			desc := strings.TrimSpace(op.Description)
			if desc == "" {
				desc = strings.TrimSpace(op.Summary)
			}
			bundle.Operations = append(bundle.Operations, schema.Operation{
				OperationID:    opID,
				Provider:       "cloudflare",
				Product:        product,
				APIVersion:     ver,
				Name:           name,
				Summary:        strings.TrimSpace(op.Summary),
				Method:         ml,
				PathOrAction:   p,
				Deprecated:     op.Deprecated,
				ReadOnlyHint:   readOnly,
				ParamNames:     paramNames,
				SourceID:       src.SourceID,
				SourceRef:      fmt.Sprintf("#/paths/%s/%s", p, strings.ToLower(ml)),
				SourceURL:      sourceURL,
				SourceRevision: revision,
			})
			bundle.Docs = append(bundle.Docs, schema.OperationDoc{
				OperationID:        opID,
				Description:        desc,
				RequestSchemaJSON:  reqJSON,
				ResponseSchemaJSON: respJSON,
				ExamplesJSON:       "{}",
				CallingHint: &schema.CallingHint{
					Protocol:    "api_bearer",
					ToolHint:    toolHint,
					Method:      ml,
					DefaultPath: p,
				},
				RawRef:      fmt.Sprintf("%s#/paths/%s/%s", sourceURL, p, strings.ToLower(ml)),
				ContentHash: schema.SHA256Hex([]byte(reqJSON + "\x00" + respJSON + "\x00" + desc)),
			})
		}
	}
	return bundle, nil
}

func expandSchema(node map[string]any, defs map[string]any, depth int, seen map[string]bool) map[string]any {
	if node == nil {
		return nil
	}
	if depth >= schema.MaxSchemaExpandDepth {
		return map[string]any{"type": node["type"], "truncated_depth": true}
	}
	if ref, ok := node["$ref"].(string); ok && strings.HasPrefix(ref, "#/components/schemas/") {
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		if seen[name] {
			return map[string]any{"$ref": ref, "circular": true}
		}
		target, ok := defs[name].(map[string]any)
		if !ok {
			return map[string]any{"$ref": ref}
		}
		next := map[string]bool{}
		for k, v := range seen {
			next[k] = v
		}
		next[name] = true
		return expandSchema(target, defs, depth+1, next)
	}
	out := make(map[string]any, len(node))
	for k, v := range node {
		out[k] = expandAny(v, defs, depth+1, seen)
	}
	return out
}

func expandAny(v any, defs map[string]any, depth int, seen map[string]bool) any {
	if depth >= schema.MaxSchemaExpandDepth {
		return nil
	}
	switch x := v.(type) {
	case map[string]any:
		return expandSchema(x, defs, depth, seen)
	case []any:
		out := make([]any, 0, len(x))
		for _, item := range x {
			out = append(out, expandAny(item, defs, depth+1, seen))
		}
		return out
	default:
		return v
	}
}
