package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type tools struct {
	backend Backend
	catalog *Catalog
}

type args = map[string]any

// Tools that are one operation: their inputs come from the API document.
var operationTools = []struct{ name, op, description string }{
	{"get_service", "getService", "A service: its spec (variable names only), replicas and status."},
	{"query_logs", "queryLogs", "Stored log lines, oldest first. Narrow with project, service, task, search text and time."},
	{"scale_service", "scaleService", "Set a service's desired replicas. The person approves."},
	{"rollback_service", "rollbackService", "Return a service to an earlier revision. The person approves."},
	{"redeploy_service", "redeployService", "Restart a service's tasks from the same spec. The person approves."},
	{"restart_task", "restartTask", "Replace one task. The person approves."},
	{"run_job", "runJob", "Run a job now. The person approves."},
	{"start_build", "startBuild", "Build a service from its repository. The person approves."},
}

// longest an answer may be before the agent is told to ask for less.
const maxAnswer = 60_000

func (t *tools) register(s *sdk.Server) {
	read := &sdk.ToolAnnotations{ReadOnlyHint: true}
	add := func(name, description string, props map[string]any, required []string, note *sdk.ToolAnnotations,
		run func(context.Context, *sdk.CallToolRequest, Conn, args) (*sdk.CallToolResult, error)) {
		schema := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			schema["required"] = required
		}
		s.AddTool(&sdk.Tool{Name: name, Description: description, InputSchema: schema, Annotations: note},
			func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				var c Conn
				if req.Extra != nil && req.Extra.TokenInfo != nil {
					c, _ = req.Extra.TokenInfo.Extra[ConnKey].(Conn)
				}
				if c.ID == "" {
					return nil, errors.New("not signed in")
				}
				in := args{}
				if len(req.Params.Arguments) > 0 {
					if err := json.Unmarshal(req.Params.Arguments, &in); err != nil {
						return failed("arguments must be a JSON object"), nil
					}
				}
				res, err := run(ctx, req, c, in)
				if err != nil {
					return failed(err.Error()), nil
				}
				return res, nil
			})
	}
	str := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	object := func(description string) map[string]any {
		return map[string]any{"type": "object", "description": description}
	}

	add("whoami", "Who this connection acts for, what it is limited to, and any open approval window.", map[string]any{}, nil, read,
		func(ctx context.Context, _ *sdk.CallToolRequest, c Conn, _ args) (*sdk.CallToolResult, error) {
			info, err := t.backend.Info(ctx, c)
			return said(encode(info)), err
		})
	add("get_overview", "Cluster status, nodes, open incidents and firing alerts.", map[string]any{}, nil, read,
		func(ctx context.Context, _ *sdk.CallToolRequest, c Conn, _ args) (*sdk.CallToolResult, error) {
			return t.gather(ctx, c, []part{{"status", "getSystemStatus", nil}, {"nodes", "listNodes", nil},
				{"openIncidents", "listIncidents", args{"open": "1"}}, {"alerts", "listActiveAlerts", nil}})
		})
	add("list_services", "Every service you may see, with its status.", map[string]any{}, nil, read,
		func(ctx context.Context, _ *sdk.CallToolRequest, c Conn, _ args) (*sdk.CallToolResult, error) {
			return t.read(ctx, c, "listAllServices", nil)
		})
	service := map[string]any{"project": str(""), "env": str("environment name"), "service": str("")}
	ids := []string{"project", "env", "service"}
	add("get_service_activity", "Why something happened to a service: deployments, tasks and scaling events.", service, ids, read,
		func(ctx context.Context, _ *sdk.CallToolRequest, c Conn, in args) (*sdk.CallToolResult, error) {
			return t.gather(ctx, c, []part{{"deployments", "listServiceDeployments", in}, {"tasks", "listServiceTasks", in},
				{"scaling", "listScalingEvents", in}})
		})
	add("get_metrics", "Usage of a service (give project, env and service) or of the whole cluster (give nothing).", service, nil, read,
		func(ctx context.Context, _ *sdk.CallToolRequest, c Conn, in args) (*sdk.CallToolResult, error) {
			if len(in) == 0 {
				return t.read(ctx, c, "getOverviewMetrics", nil)
			}
			return t.read(ctx, c, "getServiceMetrics", in)
		})
	add("get_traffic", "HTTP traffic of a service (give project, env and service) or of the cluster (give nothing).", service, nil, read,
		func(ctx context.Context, _ *sdk.CallToolRequest, c Conn, in args) (*sdk.CallToolResult, error) {
			if len(in) == 0 {
				return t.read(ctx, c, "getTraffic", nil)
			}
			return t.read(ctx, c, "getServiceTraffic", in)
		})

	add("search_operations", "Find API operations by words in their name or description.",
		map[string]any{"query": str("words to look for")}, []string{"query"}, read, t.search)
	add("describe_operation", "An operation's parameters and body.", map[string]any{"operation": str("operation id")},
		[]string{"operation"}, read, t.describe)
	add("read_operation", "Call any read operation.",
		map[string]any{"operation": str("operation id"), "params": object("path and query parameters, and the body fields of a read that takes one")},
		[]string{"operation"}, read, func(ctx context.Context, _ *sdk.CallToolRequest, c Conn, in args) (*sdk.CallToolResult, error) {
			id, _ := in["operation"].(string)
			params, _ := in["params"].(map[string]any)
			return t.read(ctx, c, id, params)
		})
	add("change_operation", "Call any operation that changes something. The person approves it in their browser.",
		map[string]any{"operation": str("operation id"), "params": object("path and query parameters"), "body": object("request body")},
		[]string{"operation"}, nil, func(ctx context.Context, req *sdk.CallToolRequest, c Conn, in args) (*sdk.CallToolResult, error) {
			id, _ := in["operation"].(string)
			params, _ := in["params"].(map[string]any)
			body, _ := in["body"].(map[string]any)
			return t.change(ctx, req, c, id, params, body)
		})

	add("deploy_service", "Create a service or change one. spec is a merge patch over the current spec: give only what changes; "+
		"env sets the variables you name and a null removes one; other variables stay. The person approves.",
		map[string]any{"project": str(""), "env": str("environment name"), "service": str(""),
			"spec": object("e.g. {\"image\":\"nginx:1.27\",\"env\":{\"MODE\":\"prod\",\"OLD\":null},\"desiredCount\":2}")},
		[]string{"project", "env", "service", "spec"}, nil,
		func(ctx context.Context, req *sdk.CallToolRequest, c Conn, in args) (*sdk.CallToolResult, error) {
			spec, _ := in["spec"].(map[string]any)
			delete(in, "spec")
			return t.change(ctx, req, c, "applyService", in, spec)
		})

	for _, ot := range operationTools {
		op, ok := t.catalog.Get(ot.op)
		if !ok {
			panic("mcp: no operation " + ot.op)
		}
		props, required := map[string]any{}, []string{}
		for _, p := range op.Params {
			props[p.Name] = map[string]any{"type": "string", "description": p.Description}
			if p.Required {
				required = append(required, p.Name)
			}
		}
		fields, _ := op.Body["properties"].(map[string]any)
		maps.Copy(props, fields)
		note := read
		if ClassOf(op.ID) != Read {
			note = nil
		}
		add(ot.name, ot.description, props, required, note,
			func(ctx context.Context, req *sdk.CallToolRequest, c Conn, in args) (*sdk.CallToolResult, error) {
				if ClassOf(op.ID) == Read {
					return t.read(ctx, c, op.ID, in)
				}
				params, fields := split(op, in)
				return t.change(ctx, req, c, op.ID, params, fields)
			})
	}

	add("get_change", "What became of a change. Waits up to 50 seconds while the person has not decided.",
		map[string]any{"id": str("the change's id")}, []string{"id"}, read,
		func(ctx context.Context, _ *sdk.CallToolRequest, c Conn, in args) (*sdk.CallToolResult, error) {
			id, _ := in["id"].(string)
			ch, err := t.backend.Await(ctx, c, id, 50*time.Second)
			if err != nil {
				return nil, err
			}
			return t.outcome(ch), nil
		})
	add("wait_for_deployment", "Wait until a service's latest deployment finishes, up to 50 seconds.", service, ids, read, t.waitDeployment)
}

// read runs a read operation and returns what may be shown of it.
func (t *tools) read(ctx context.Context, c Conn, id string, params args) (*sdk.CallToolResult, error) {
	body, err := t.fetch(ctx, c, id, params)
	if err != nil {
		return nil, err
	}
	return said(string(body)), nil
}

func (t *tools) fetch(ctx context.Context, c Conn, id string, params args) ([]byte, error) {
	op, ok := t.catalog.Get(id)
	if !ok {
		return nil, fmt.Errorf("no operation %q: use search_operations", id)
	}
	if class := ClassOf(id); class != Read {
		return nil, refusal(id, class, "read_operation")
	}
	if !c.Logs && id == "queryLogs" {
		return nil, errors.New("logs are switched off for this connection")
	}
	params, fields := split(op, params)
	path, query, err := op.Target(params)
	if err != nil {
		return nil, err
	}
	call := Call{Op: id, Method: op.Method, Path: path, Query: query}
	if op.Method != http.MethodGet {
		if call.Body, err = json.Marshal(fields); err != nil {
			return nil, err
		}
	}
	status, body, err := t.backend.Read(ctx, c, call)
	if err != nil {
		return nil, err
	}
	body, err = Filter(id, body)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("%s answered %d: %s", id, status, body)
	}
	return body, nil
}

// split separates an operation's body fields from its parameters.
func split(op Op, in args) (params, fields args) {
	schema, _ := op.Body["properties"].(map[string]any)
	params, fields = args{}, args{}
	for k, v := range in {
		if _, ok := schema[k]; ok {
			fields[k] = v
		} else {
			params[k] = v
		}
	}
	return params, fields
}

type part struct {
	name, op string
	params   args
}

// gather reads several operations; a refused one is reported, not fatal.
func (t *tools) gather(ctx context.Context, c Conn, parts []part) (*sdk.CallToolResult, error) {
	out := map[string]any{}
	for _, p := range parts {
		body, err := t.fetch(ctx, c, p.op, p.params)
		if err != nil {
			out[p.name] = map[string]any{"unavailable": err.Error()}
		} else {
			out[p.name] = json.RawMessage(body)
		}
	}
	return said(encode(out)), nil
}

func refusal(id string, class Class, tool string) error {
	switch class {
	case Reveal:
		return fmt.Errorf("%s shows sensitive data and is not available to agents: the person can do it in the dashboard", id)
	case Self:
		return fmt.Errorf("%s would widen what an agent can do, so only the person can do it", id)
	case Read:
		return fmt.Errorf("%s only reads: use read_operation", id)
	case Change, Confirm:
		return fmt.Errorf("%s changes things: use change_operation, not %s", id, tool)
	}
	return fmt.Errorf("%s is not available to agents", id)
}

// Documents that hold values an agent cannot see are patched, not replaced.
var mergeable = map[string]bool{"applyService": true, "applyJob": true, "setSharedVariables": true}

func (t *tools) change(ctx context.Context, req *sdk.CallToolRequest, c Conn, id string, params, body args) (*sdk.CallToolResult, error) {
	// A retry after the client showed the approval page.
	if state := req.Params.RequestState; state != "" {
		ch, err := t.backend.Await(ctx, c, state, 50*time.Second)
		if err != nil {
			return nil, err
		}
		return t.outcome(ch), nil
	}
	op, ok := t.catalog.Get(id)
	if !ok {
		return nil, fmt.Errorf("no operation %q: use search_operations", id)
	}
	class := ClassOf(id)
	if class != Change && class != Confirm {
		return nil, refusal(id, class, "change_operation")
	}
	path, query, err := op.Target(params)
	if err != nil {
		return nil, err
	}
	p := Proposal{Call: Call{Op: id, Method: op.Method, Path: path, Query: query}, Merge: mergeable[id], Confirm: class == Confirm}
	if len(body) > 0 {
		if p.Body, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	p.Summary = summary(op, params)
	ch, err := t.backend.Propose(ctx, c, p)
	if err != nil {
		return nil, err
	}
	if ch.Status == Pending && opensURLs(req) {
		return &sdk.CallToolResult{
			InputRequests: sdk.InputRequestMap{"approve": &sdk.ElicitParams{Mode: "url", URL: ch.URL, ElicitationID: ch.ID,
				Message: "Approve this change in SynCloud: " + ch.Summary}},
			RequestState: ch.ID,
		}, nil
	}
	return t.outcome(ch), nil
}

func opensURLs(req *sdk.CallToolRequest) bool {
	if req.ProtocolVersion() < "2026-07-28" || req.Session == nil {
		return false
	}
	p := req.Session.InitializeParams()
	return p != nil && p.Capabilities != nil && p.Capabilities.Elicitation != nil && p.Capabilities.Elicitation.URL != nil
}

func summary(op Op, params args) string {
	s, _, _ := strings.Cut(op.Summary, ". ")
	if s == "" {
		s = op.ID
	}
	names := slices.Sorted(maps.Keys(params))
	on := make([]string, len(names))
	for i, n := range names {
		on[i] = n + " " + text(params[n])
	}
	if len(on) > 0 {
		s += " (" + strings.Join(on, ", ") + ")"
	}
	return s
}

func (t *tools) outcome(ch Approval) *sdk.CallToolResult {
	out := struct {
		Approval
		Result json.RawMessage `json:"result,omitempty"`
		Next   string          `json:"next,omitempty"`
	}{Approval: ch}
	if b, err := Filter(ch.Op, ch.Result); err == nil && len(b) > 0 {
		out.Result = b
	}
	switch ch.Status {
	case Pending:
		out.Next = "Ask the person to open approvalUrl and approve, then call get_change with this id."
	case Approved:
		out.Next = "It is running: call get_change again."
	}
	res := said(encode(out))
	res.IsError = ch.Status == Failed || ch.Status == Denied
	return res
}

func (t *tools) search(_ context.Context, _ *sdk.CallToolRequest, _ Conn, in args) (*sdk.CallToolResult, error) {
	query, _ := in["query"].(string)
	words := strings.Fields(strings.ToLower(query))
	found := []map[string]string{}
	for _, op := range t.catalog.All() {
		class := ClassOf(op.ID)
		if class != Read && class != Change && class != Confirm {
			continue
		}
		hay := strings.ToLower(op.ID + " " + op.Tag + " " + op.Summary + " " + op.Path)
		if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(hay, w) }) && len(found) < 40 {
			found = append(found, map[string]string{"operation": op.ID, "kind": string(class), "summary": op.Summary})
		}
	}
	return said(encode(found)), nil
}

func (t *tools) describe(_ context.Context, _ *sdk.CallToolRequest, _ Conn, in args) (*sdk.CallToolResult, error) {
	id, _ := in["operation"].(string)
	op, ok := t.catalog.Get(id)
	if !ok {
		return nil, fmt.Errorf("no operation %q: use search_operations", id)
	}
	params := []map[string]any{}
	for _, p := range op.Params {
		params = append(params, map[string]any{"name": p.Name, "in": p.In, "required": p.Required, "description": p.Description})
	}
	return said(encode(map[string]any{"operation": op.ID, "kind": ClassOf(op.ID), "summary": op.Summary, "params": params,
		"body": op.Body, "mergePatch": mergeable[op.ID]})), nil
}

func (t *tools) waitDeployment(ctx context.Context, _ *sdk.CallToolRequest, c Conn, in args) (*sdk.CallToolResult, error) {
	deadline := time.After(50 * time.Second)
	for {
		body, err := t.fetch(ctx, c, "listServiceDeployments", in)
		if err != nil {
			return nil, err
		}
		var list struct {
			Items []json.RawMessage `json:"items"`
		}
		var latest struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(body, &list) != nil || len(list.Items) == 0 {
			return said(`{"status":"no deployments"}`), nil
		}
		_ = json.Unmarshal(list.Items[0], &latest)
		if latest.Status != "in_progress" {
			return said(string(list.Items[0])), nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline:
			return said(string(list.Items[0])), nil
		case <-time.After(2 * time.Second):
		}
	}
}

func said(text string) *sdk.CallToolResult {
	if len(text) > maxAnswer {
		text = strings.ToValidUTF8(text[:maxAnswer], "") + "\n… cut off: narrow the question (a project, a service, a search text, a limit)."
	}
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}}
}

func failed(message string) *sdk.CallToolResult {
	res := said(Mask(message))
	res.IsError = true
	return res
}
