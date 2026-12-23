// Package aliyun parses Alibaba Cloud OpenAPI Metadata v1 (api-docs.json) into the neutral catalog model.
package aliyun

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/syncmein/reevego-api-catalog/internal/fetch"
	"github.com/syncmein/reevego-api-catalog/internal/schema"
)

type apiDocsDoc struct {
	Info struct {
		Title       string `json:"title"`
		Product     string `json:"product"`
		Version     string `json:"version"`
		Description string `json:"description"`
	} `json:"info"`
	Endpoints []struct {
		RegionID string `json:"regionId"`
		Endpoint string `json:"endpoint"`
	} `json:"endpoints"`
	Components struct {
		Schemas map[string]any `json:"schemas"`
	} `json:"components"`
	APIs map[string]apiEntry `json:"apis"`
}

type apiEntry struct {
	Summary     string         `json:"summary"`
	Description string         `json:"description"`
	Methods     []string       `json:"methods"`
	Path        string         `json:"path"`
	Deprecated  bool           `json:"deprecated"`
	Parameters  []apiParameter `json:"parameters"`
	Responses   map[string]any `json:"responses"`
}

type apiParameter struct {
	Name        string         `json:"name"`
	In          string         `json:"in"`
	Description string         `json:"description"`
	Required    bool           `json:"required"`
	Schema      map[string]any `json:"schema"`
}

// FetchAndParse downloads configured product/version api-docs.json documents and parses them.
func FetchAndParse(ctx context.Context, fc *fetch.Client, src schema.SourceConfig) (schema.ParsedBundle, error) {
	bundle := schema.ParsedBundle{Source: src}
	if fc == nil {
		fc = fetch.New(0, 0)
	}
	base := strings.TrimRight(src.BaseURL, "/")
	revs := make([]string, 0, len(src.Include))
	for _, inc := range src.Include {
		for _, ver := range inc.Versions {
			docURL := fmt.Sprintf("%s/meta/v1/products/%s/versions/%s/api-docs.json", base, inc.Product, ver)
			raw, etag, err := fc.GetJSON(ctx, docURL, src.AllowedHost)
			if err != nil {
				return schema.ParsedBundle{}, fmt.Errorf("aliyun: fetch %s/%s: %w", inc.Product, ver, err)
			}
			rev := strings.Trim(etag, `"`)
			if rev == "" {
				rev = schema.SHA256Hex(raw)[:12]
			}
			revs = append(revs, fmt.Sprintf("%s@%s:%s", inc.Product, ver, rev))
			sub, err := ParseAPIDocs(src, inc.Product, ver, rev, docURL, raw)
			if err != nil {
				return schema.ParsedBundle{}, fmt.Errorf("aliyun: parse %s/%s: %w", inc.Product, ver, err)
			}
			bundle.Products = append(bundle.Products, sub.Products...)
			bundle.Operations = append(bundle.Operations, sub.Operations...)
			bundle.Docs = append(bundle.Docs, sub.Docs...)
		}
	}
	bundle.SourceRevision = strings.Join(revs, ",")
	return bundle, nil
}

// ParseAPIDocs parses a single Alibaba Cloud api-docs.json payload offline.
func ParseAPIDocs(src schema.SourceConfig, product, version, revision, sourceURL string, raw []byte) (schema.ParsedBundle, error) {
	var doc apiDocsDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return schema.ParsedBundle{}, err
	}
	if product == "" {
		product = doc.Info.Product
	}
	if version == "" {
		version = doc.Info.Version
	}
	if revision == "" {
		revision = schema.SHA256Hex(raw)[:12]
	}
	display := doc.Info.Title
	if display == "" {
		display = product
	}
	endpoint := ""
	if len(doc.Endpoints) > 0 {
		endpoint = doc.Endpoints[0].Endpoint
	}
	bundle := schema.ParsedBundle{
		Source:         src,
		SourceRevision: revision,
		Products: []schema.Product{{
			Provider:        "alibaba",
			Product:         product,
			DisplayName:     display,
			APIVersion:      version,
			EndpointSummary: endpoint,
			Coverage:        "complete",
			SourceID:        src.SourceID,
			SourceRevision:  revision,
		}},
	}

	names := make([]string, 0, len(doc.APIs))
	for name := range doc.APIs {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		api := doc.APIs[name]
		hasGET, hasPOST := false, false
		for _, m := range api.Methods {
			switch strings.ToUpper(m) {
			case "GET":
				hasGET = true
			case "POST":
				hasPOST = true
			}
		}
		method := "GET"
		if len(api.Methods) > 0 {
			method = strings.ToUpper(api.Methods[0])
		}
		path := api.Path
		if path == "" {
			path = "/"
		}
		opID := fmt.Sprintf("alibaba/%s/%s/%s", product, version, name)

		paramNames := make([]string, 0, len(api.Parameters))
		reqProps := map[string]any{}
		var reqRequired []string
		hasRequiredComplex := false
		for _, p := range api.Parameters {
			paramNames = append(paramNames, p.Name)
			expanded := expandRef(p.Schema, doc.Components.Schemas, 0, map[string]bool{})
			if expanded == nil {
				expanded = map[string]any{}
			}
			if p.In != "" {
				expanded["in"] = p.In
			}
			if p.Description != "" {
				expanded["description"] = p.Description
			}
			if p.Required {
				reqRequired = append(reqRequired, p.Name)
			}
			if t, _ := expanded["type"].(string); p.Required && (t == "array" || t == "object") {
				hasRequiredComplex = true
			}
			if p.Required && strings.EqualFold(p.In, "body") {
				hasRequiredComplex = true
			}
			reqProps[p.Name] = expanded
		}
		sort.Strings(paramNames)
		sort.Strings(reqRequired)

		reqSchemaObj := map[string]any{"type": "object", "properties": reqProps}
		if len(reqRequired) > 0 {
			reqSchemaObj["required"] = reqRequired
		}
		reqBytes, _ := json.Marshal(reqSchemaObj)
		respBytes, _ := json.Marshal(expandAny(api.Responses, doc.Components.Schemas, 0, map[string]bool{}))

		readHint := isLikelyReadOnlyAction(name)
		toolHint := "cloud_api_call"
		if readHint {
			toolHint = "cloud_api_query"
		}
		// 仅在接口支持 POST 且（不支持 GET 或存在必填数组/对象/body 参数）时使用 POST，避免误把 GET-only 接口（如 ListSites）标成 POST。
		if hasPOST && (!hasGET || hasRequiredComplex) {
			method = "POST"
		} else if hasGET {
			method = "GET"
		}
		notes := "ACS3 proxy automatically injects x-acs-date (ISO 8601) and signature headers. In cloud_api_query, query and headers values MUST be string arrays (e.g. {\"SiteId\":[\"123\"],\"PageNumber\":[\"1\"]}); never duplicate the same key in both query and body."
		reqHeaders := []string{}
		if method == "POST" {
			reqHeaders = append(reqHeaders, `Content-Type: ["application/json"]`)
			notes += " Send array/object parameters inside JSON body via POST rather than repeated query keys."
		}

		reqJSON := schema.TruncateJSON(string(reqBytes), schema.MaxDocJSONBytes)
		respJSON := schema.TruncateJSON(string(respBytes), schema.MaxDocJSONBytes)
		desc := strings.TrimSpace(api.Description)
		if desc == "" {
			desc = strings.TrimSpace(api.Summary)
		}
		bundle.Operations = append(bundle.Operations, schema.Operation{
			OperationID:    opID,
			Provider:       "alibaba",
			Product:        product,
			APIVersion:     version,
			Name:           name,
			Summary:        strings.TrimSpace(api.Summary),
			Method:         method,
			PathOrAction:   name,
			Deprecated:     api.Deprecated,
			ReadOnlyHint:   readHint,
			ParamNames:     paramNames,
			SourceID:       src.SourceID,
			SourceRef:      fmt.Sprintf("#/apis/%s", name),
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
				Protocol:        "api_aliyun_acs3",
				ToolHint:        toolHint,
				Method:          method,
				DefaultPath:     path,
				RequiredHeaders: reqHeaders,
				Notes:           notes,
			},
			RawRef:      fmt.Sprintf("%s#/apis/%s", sourceURL, name),
			ContentHash: schema.SHA256Hex([]byte(reqJSON + "\x00" + respJSON + "\x00" + desc)),
		})
	}
	return bundle, nil
}

func isLikelyReadOnlyAction(name string) bool {
	for _, p := range []string{"List", "Get", "Describe", "Query", "Check", "Lookup", "BatchGet"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func resolveRefName(ref string) string {
	for _, prefix := range []string{"#/components/schemas/", "#/definitions/"} {
		if strings.HasPrefix(ref, prefix) {
			return strings.TrimPrefix(ref, prefix)
		}
	}
	return ""
}

func expandRef(node map[string]any, defs map[string]any, depth int, seen map[string]bool) map[string]any {
	if node == nil {
		return nil
	}
	if depth >= schema.MaxSchemaExpandDepth {
		return map[string]any{"type": node["type"], "truncated_depth": true}
	}
	if ref, ok := node["$ref"].(string); ok && ref != "" {
		name := resolveRefName(ref)
		if name == "" || seen[name] {
			return map[string]any{"$ref": ref, "circular": seen[name]}
		}
		target, ok := defs[name].(map[string]any)
		if !ok {
			return map[string]any{"$ref": ref}
		}
		next := cloneSeen(seen)
		next[name] = true
		return expandRef(target, defs, depth+1, next)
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
		return expandRef(x, defs, depth, seen)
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

func cloneSeen(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}
