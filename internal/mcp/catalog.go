package mcp

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// Param is a path or query parameter.
type Param struct {
	Name        string
	In          string // path | query
	Required    bool
	Schema      map[string]any
	Description string
}

// Op is one API operation, read from the OpenAPI document.
type Op struct {
	ID, Method, Path, Tag, Summary string
	Params                         []Param
	Body                           map[string]any // JSON schema, references resolved
}

// Catalog is every operation the API has.
type Catalog struct{ ops map[string]Op }

// NewCatalog reads an OpenAPI document; it panics on one that does not parse,
// as the document is built in.
func NewCatalog(spec []byte) *Catalog {
	var doc struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		panic(err)
	}
	c := &Catalog{ops: map[string]Op{}}
	for path, methods := range doc.Paths {
		for method, raw := range methods {
			var o struct {
				OperationID string   `json:"operationId"`
				Summary     string   `json:"summary"`
				Tags        []string `json:"tags"`
				Parameters  []struct {
					Name        string         `json:"name"`
					In          string         `json:"in"`
					Required    bool           `json:"required"`
					Schema      map[string]any `json:"schema"`
					Description string         `json:"description"`
				} `json:"parameters"`
				RequestBody struct {
					Content map[string]struct {
						Schema map[string]any `json:"schema"`
					} `json:"content"`
				} `json:"requestBody"`
			}
			if json.Unmarshal(raw, &o) != nil || o.OperationID == "" {
				continue
			}
			op := Op{ID: o.OperationID, Method: strings.ToUpper(method), Path: path, Summary: o.Summary}
			if len(o.Tags) > 0 {
				op.Tag = o.Tags[0]
			}
			for _, p := range o.Parameters {
				if p.Name == "" {
					continue // a shared one: the path ones are added below
				}
				op.Params = append(op.Params, Param{Name: p.Name, In: p.In, Required: p.Required || p.In == "path", Schema: p.Schema, Description: p.Description})
			}
			// Some path parameters are only written in the path.
			for _, seg := range strings.Split(path, "/") {
				name := strings.Trim(seg, "{}")
				if name != seg && !slices.ContainsFunc(op.Params, func(p Param) bool { return p.Name == name }) {
					op.Params = append(op.Params, Param{Name: name, In: "path", Required: true})
				}
			}
			if b := o.RequestBody.Content["application/json"].Schema; b != nil {
				op.Body, _ = resolve(b, doc.Components.Schemas, 0).(map[string]any)
			}
			c.ops[op.ID] = op
		}
	}
	return c
}

func resolve(v any, schemas map[string]any, depth int) any {
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := x["$ref"].(string); ok {
			if depth > 6 {
				return map[string]any{}
			}
			return resolve(schemas[ref[strings.LastIndex(ref, "/")+1:]], schemas, depth+1)
		}
		out := map[string]any{}
		for k, val := range x {
			out[k] = resolve(val, schemas, depth)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = resolve(val, schemas, depth)
		}
		return out
	}
	return v
}

// Get returns an operation.
func (c *Catalog) Get(id string) (Op, bool) { o, ok := c.ops[id]; return o, ok }

// All lists the operations by id.
func (c *Catalog) All() []Op {
	out := make([]Op, 0, len(c.ops))
	for _, o := range c.ops {
		out = append(out, o)
	}
	slices.SortFunc(out, func(a, b Op) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// Target fills the operation's path and query from named values. Every value
// must name a parameter.
func (o Op) Target(values map[string]any) (string, url.Values, error) {
	path, query := o.Path, url.Values{}
	used := 0
	for _, p := range o.Params {
		v, ok := values[p.Name]
		if !ok || v == nil || v == "" {
			if p.Required {
				return "", nil, fmt.Errorf("%s needs %q", o.ID, p.Name)
			}
			if ok {
				used++
			}
			continue
		}
		used++
		s := text(v)
		if p.In != "path" {
			query.Set(p.Name, s)
			continue
		}
		// A value must stay one segment, or it would reach another route.
		if s == "." || s == ".." || strings.ContainsAny(s, "/\\?#%") {
			return "", nil, fmt.Errorf("%q is not a valid %s", s, p.Name)
		}
		path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(s))
	}
	if used != len(values) {
		names := make([]string, len(o.Params))
		for i, p := range o.Params {
			names[i] = p.Name
		}
		return "", nil, fmt.Errorf("%s takes these parameters: %s", o.ID, strings.Join(names, ", "))
	}
	return path, query, nil
}

func text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}
