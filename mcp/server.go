// Package mcp implements a zero-dependency stdio JSON-RPC 2.0 Model Context
// Protocol (MCP) server exposing Greenware's check, build, accept, render,
// diff, diff-glb, edit, describe, sockets, explain, registry, search, and
// fingerprint tools to AI agents and studio hosts (including Kiln).
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"m31labs.dev/greenware/accept"
	"m31labs.dev/greenware/ast"
	"m31labs.dev/greenware/compiler"
	"m31labs.dev/greenware/diag"
	"m31labs.dev/greenware/lang"
	"m31labs.dev/greenware/registry"
	"m31labs.dev/greenware/render"
	"m31labs.dev/greenware/resolve"
	"m31labs.dev/greenware/socket"
	"m31labs.dev/greenware/tools"
)

const ProtocolVersion = "2024-11-05"

// Request is a JSON-RPC 2.0 request envelope.
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response is a JSON-RPC 2.0 response envelope.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError is a standard JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// ContentBlock is one MCP tool response item (text or base64 image).
type ContentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// ToolResult is the MCP tools/call result envelope.
type ToolResult struct {
	Content []ContentBlock `json:"content"`
	IsError bool           `json:"isError,omitempty"`
}

// Tool describes one callable MCP tool.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Handler     func(ctx context.Context, args json.RawMessage) ToolResult `json:"-"`
}

// Server dispatches MCP JSON-RPC requests.
type Server struct {
	name    string
	version string
	tools   map[string]Tool
	order   []string

	propMu       sync.Mutex
	proposals    map[string][]byte // candidate_source_sha -> exact candidate bytes
	proposalKeys []string
}

func (s *Server) cacheProposal(sha string, data []byte) {
	if sha == "" || len(data) == 0 {
		return
	}
	s.propMu.Lock()
	defer s.propMu.Unlock()
	if s.proposals == nil {
		s.proposals = map[string][]byte{}
	}
	if _, exists := s.proposals[sha]; !exists {
		if len(s.proposalKeys) >= 64 {
			evict := s.proposalKeys[0]
			s.proposalKeys = s.proposalKeys[1:]
			delete(s.proposals, evict)
		}
		s.proposalKeys = append(s.proposalKeys, sha)
	}
	s.proposals[sha] = append([]byte(nil), data...)
}

func (s *Server) lookupProposal(sha string) ([]byte, bool) {
	s.propMu.Lock()
	defer s.propMu.Unlock()
	b, ok := s.proposals[strings.ToLower(strings.TrimSpace(sha))]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), b...), true
}

// NewServer constructs an MCP server preloaded with all Greenware tools.
func NewServer(version string) *Server {
	if version == "" {
		version = "0.2.0"
	}
	s := &Server{
		name:    "greenware",
		version: version,
		tools:   map[string]Tool{},
	}
	s.registerDefaults()
	return s
}

// Register adds or overrides a tool in deterministic registration order.
func (s *Server) Register(t Tool) {
	if _, ok := s.tools[t.Name]; !ok {
		s.order = append(s.order, t.Name)
	}
	s.tools[t.Name] = t
}

// Tools returns registered tools in registration order.
func (s *Server) Tools() []Tool {
	out := make([]Tool, 0, len(s.order))
	for _, k := range s.order {
		out = append(out, s.tools[k])
	}
	return out
}

// Serve runs a newline-delimited JSON-RPC 2.0 loop over in/out until EOF or ctx cancel.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	for sc.Scan() {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			_ = enc.Encode(Response{JSONRPC: "2.0", Error: &RPCError{Code: -32700, Message: "parse error: " + err.Error()}})
			continue
		}
		resp, notify := s.Dispatch(ctx, req)
		if notify {
			continue
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return sc.Err()
}

// Dispatch handles a single JSON-RPC request. The second return value is true
// for notifications (no ID) that require no response.
func (s *Server) Dispatch(ctx context.Context, req Request) (Response, bool) {
	if len(req.ID) == 0 || string(req.ID) == "null" {
		// Notification (e.g. notifications/initialized).
		return Response{}, true
	}
	resp := Response{JSONRPC: "2.0", ID: req.ID}
	if ctx != nil && ctx.Err() != nil {
		resp.Error = &RPCError{Code: -32000, Message: "request cancelled: " + ctx.Err().Error()}
		return resp, false
	}
	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": ProtocolVersion,
			"serverInfo":      map[string]string{"name": s.name, "version": s.version},
			"capabilities":    map[string]any{"tools": map[string]any{}},
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": s.Tools()}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = &RPCError{Code: -32602, Message: "invalid params: " + err.Error()}
			return resp, false
		}
		t, ok := s.tools[p.Name]
		if !ok {
			resp.Error = &RPCError{Code: -32601, Message: fmt.Sprintf("unknown tool %q", p.Name)}
			return resp, false
		}
		normArgs := p.Arguments
		if len(bytes.TrimSpace(normArgs)) == 0 || string(bytes.TrimSpace(normArgs)) == "null" {
			normArgs = json.RawMessage(`{}`)
		}
		if err := validateArgs(t.InputSchema, normArgs); err != nil {
			resp.Error = &RPCError{Code: -32602, Message: fmt.Sprintf("invalid arguments for %s: %v", p.Name, err)}
			return resp, false
		}
		resp.Result = t.Handler(ctx, normArgs)
	default:
		resp.Error = &RPCError{Code: -32601, Message: fmt.Sprintf("unknown method %q", req.Method)}
	}
	return resp, false
}

// validateArgs enforces the tool's declared JSON Schema (object shape, required
// fields, and primitive/array/object property types) before executing any handler.
func validateArgs(schema map[string]any, raw json.RawMessage) error {
	if schema == nil {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("arguments must be a JSON object: %v", err)
	}
	if obj == nil {
		return fmt.Errorf("arguments must be a JSON object")
	}
	if reqs, ok := schema["required"]; ok {
		switch list := reqs.(type) {
		case []string:
			for _, k := range list {
				v, present := obj[k]
				if !present || v == nil {
					return fmt.Errorf("missing required field %q", k)
				}
			}
		case []any:
			for _, item := range list {
				if k, ok := item.(string); ok {
					v, present := obj[k]
					if !present || v == nil {
						return fmt.Errorf("missing required field %q", k)
					}
				}
			}
		}
	}
	props, _ := schema["properties"].(map[string]any)
	allowExtra, _ := schema["additionalProperties"].(bool)
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := obj[k]
		ps, ok := props[k].(map[string]any)
		if !ok {
			if len(props) > 0 && !allowExtra {
				return fmt.Errorf("unknown field %q", k)
			}
			continue
		}
		if v == nil {
			continue
		}
		if err := validateValue(k, ps, v); err != nil {
			return err
		}
	}
	return nil
}

func validateValue(path string, schema map[string]any, val any) error {
	want, _ := schema["type"].(string)
	switch want {
	case "":
		return nil
	case "string":
		if _, ok := val.(string); !ok {
			return fmt.Errorf("field %q must be a string", path)
		}
	case "boolean":
		if _, ok := val.(bool); !ok {
			return fmt.Errorf("field %q must be a boolean", path)
		}
	case "number":
		f, ok := val.(float64)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Errorf("field %q must be a finite number", path)
		}
	case "integer":
		f, ok := val.(float64)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
			return fmt.Errorf("field %q must be an integer", path)
		}
	case "array":
		arr, ok := val.([]any)
		if !ok {
			return fmt.Errorf("field %q must be an array", path)
		}
		if itemSchema, ok := schema["items"].(map[string]any); ok {
			for i, elem := range arr {
				if err := validateValue(fmt.Sprintf("%s[%d]", path, i), itemSchema, elem); err != nil {
					return err
				}
			}
		}
	case "object":
		m, ok := val.(map[string]any)
		if !ok {
			return fmt.Errorf("field %q must be an object", path)
		}
		if subProps, ok := schema["properties"].(map[string]any); ok {
			subAllowExtra, _ := schema["additionalProperties"].(bool)
			subKeys := make([]string, 0, len(m))
			for k := range m {
				subKeys = append(subKeys, k)
			}
			sort.Strings(subKeys)
			for _, k := range subKeys {
				sv := m[k]
				ps, known := subProps[k].(map[string]any)
				if !known {
					if len(subProps) > 0 && !subAllowExtra {
						return fmt.Errorf("unknown field %q", path+"."+k)
					}
					continue
				}
				if sv == nil {
					continue
				}
				if err := validateValue(path+"."+k, ps, sv); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// OrderedEdit is one typed edit operation accepted by greenware_edit and Studio.
type OrderedEdit struct {
	Op      string `json:"op"`
	Path    string `json:"path"`
	Value   string `json:"value"`
	Parent  string `json:"parent"`
	Snippet string `json:"snippet"`
	Alias   string `json:"alias"`
}

// ApplyOrderedEdits applies legacy imports/sets/inserts/deletes followed by
// ordered typed edits cleanly to orig bytes, returning updated bytes and ops.
func ApplyOrderedEdits(orig []byte, edits []OrderedEdit, legacySets, legacyInserts, legacyDeletes, legacyImports []string) ([]byte, []tools.EditOp, error) {
	ordered := make([]OrderedEdit, 0, len(legacyImports)+len(legacySets)+len(legacyInserts)+len(legacyDeletes)+len(edits))
	for _, s := range legacyImports {
		ip, al, ok := strings.Cut(s, "=")
		if !ok {
			return nil, nil, fmt.Errorf("invalid import %q: want path=alias", s)
		}
		ordered = append(ordered, OrderedEdit{Op: "import", Path: strings.TrimSpace(ip), Alias: strings.TrimSpace(al)})
	}
	for _, s := range legacySets {
		lhs, rhs, ok := strings.Cut(s, "=")
		if !ok {
			return nil, nil, fmt.Errorf("invalid set %q: want path=value", s)
		}
		ordered = append(ordered, OrderedEdit{Op: "set", Path: strings.TrimSpace(lhs), Value: strings.TrimSpace(rhs)})
	}
	for _, s := range legacyInserts {
		parent, snip, ok := strings.Cut(s, "=")
		if !ok {
			return nil, nil, fmt.Errorf("invalid insert %q: want parent=snippet", s)
		}
		ordered = append(ordered, OrderedEdit{Op: "insert", Parent: strings.TrimSpace(parent), Snippet: strings.TrimSpace(snip)})
	}
	for _, s := range legacyDeletes {
		ordered = append(ordered, OrderedEdit{Op: "delete", Path: strings.TrimSpace(s)})
	}
	ordered = append(ordered, edits...)
	if len(ordered) == 0 {
		return nil, nil, fmt.Errorf("at least one edit operation is required")
	}

	updated := append([]byte(nil), orig...)
	var applied []tools.EditOp
	for idx, ed := range ordered {
		switch strings.ToLower(strings.TrimSpace(ed.Op)) {
		case "import":
			if ed.Path == "" || ed.Alias == "" {
				return nil, nil, fmt.Errorf("edits[%d]: import requires path and alias", idx)
			}
			next, added, eerr := tools.EnsureImport(updated, ed.Path, ed.Alias)
			if eerr != nil {
				return nil, nil, eerr
			}
			updated = next
			if added {
				applied = append(applied, tools.EditOp{Path: "import." + ed.Alias, Value: ed.Path, Action: "insert"})
			}
		case "set":
			if ed.Path == "" || ed.Value == "" {
				return nil, nil, fmt.Errorf("edits[%d]: set requires path and value", idx)
			}
			next, ops, eerr := tools.ApplyEditSpecs(updated, []tools.EditSpec{{Path: ed.Path, Value: ed.Value}})
			if eerr != nil {
				return nil, nil, eerr
			}
			updated = next
			applied = append(applied, ops...)
		case "insert":
			if ed.Snippet == "" {
				return nil, nil, fmt.Errorf("edits[%d]: insert requires snippet", idx)
			}
			var (
				next []byte
				eerr error
			)
			if strings.TrimSpace(ed.Parent) == "" || strings.TrimSpace(ed.Parent) == "root" {
				next, eerr = tools.InsertTopLevel(updated, ed.Snippet)
			} else {
				next, eerr = tools.InsertBlock(updated, ed.Parent, ed.Snippet)
			}
			if eerr != nil {
				return nil, nil, eerr
			}
			updated = next
			applied = append(applied, tools.EditOp{Path: ed.Parent, Value: ed.Snippet, Action: "insert"})
		case "delete":
			if ed.Path == "" {
				return nil, nil, fmt.Errorf("edits[%d]: delete requires path", idx)
			}
			next, eerr := tools.DeleteBlock(updated, ed.Path)
			if eerr != nil {
				return nil, nil, eerr
			}
			updated = next
			applied = append(applied, tools.EditOp{Path: ed.Path, Action: "delete"})
		default:
			return nil, nil, fmt.Errorf("edits[%d]: unknown op %q (use set, insert, delete, import)", idx, ed.Op)
		}
	}
	return updated, applied, nil
}

func textResult(v any, isErr bool) ToolResult {
	var text string
	switch x := v.(type) {
	case string:
		text = x
	default:
		b, _ := json.MarshalIndent(x, "", "  ")
		text = string(b)
	}
	return ToolResult{Content: []ContentBlock{{Type: "text", Text: text}}, IsError: isErr}
}

func (s *Server) registerDefaults() {
	s.Register(Tool{
		Name:        "greenware_check",
		Description: "Parse, lower, and resolve a .gw file or inline source and return structured diagnostics.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"file":    map[string]any{"type": "string", "description": "Path to .gw file"},
				"source":  map[string]any{"type": "string", "description": "Inline .gw source (alternative to file)"},
				"project": map[string]any{"type": "string", "description": "Optional project root"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) ToolResult {
			var in struct {
				File    string `json:"file"`
				Source  string `json:"source"`
				Project string `json:"project"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return textResult(err.Error(), true)
			}
			src := []byte(in.Source)
			if len(src) == 0 {
				if in.File == "" {
					return textResult("file or source is required", true)
				}
				var err error
				src, err = os.ReadFile(in.File)
				if err != nil {
					return textResult(err.Error(), true)
				}
			}
			tree := lang.Parse(src)
			var proj *ast.Project
			if in.File != "" {
				proj, _ = ast.OpenProject(in.File, in.Project)
			}
			f, ds := ast.LowerWith(tree, ast.Options{Project: proj})
			if !f.Broken {
				_, more := resolve.EvaluateAll(f)
				ds = append(ds, more...)
			}
			ds = diag.Dedup(ds)
			loc := func(off int) (int, int) {
				p := tree.Position(off)
				return p.Line, p.Column
			}
			b, err := diag.Marshal(ds, loc)
			if err != nil {
				return textResult(err.Error(), true)
			}
			return textResult(string(b), diag.HasErrors(ds))
		},
	})

	s.Register(Tool{
		Name:        "greenware_build",
		Description: "Compile a .gw file to deterministic GLB files and a build record.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"file"},
			"properties": map[string]any{
				"file":    map[string]any{"type": "string"},
				"out_dir": map[string]any{"type": "string"},
				"output":  map[string]any{"type": "string"},
				"project": map[string]any{"type": "string"},
			},
		},
		Handler: func(ctx context.Context, raw json.RawMessage) ToolResult {
			var in struct {
				File    string `json:"file"`
				OutDir  string `json:"out_dir"`
				Output  string `json:"output"`
				Project string `json:"project"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return textResult(err.Error(), true)
			}
			if in.OutDir == "" {
				in.OutDir = "out"
			}
			src, err := os.ReadFile(in.File)
			if err != nil {
				return textResult(err.Error(), true)
			}
			tree := lang.Parse(src)
			proj, _ := ast.OpenProject(in.File, in.Project)
			f, ds := ast.LowerWith(tree, ast.Options{Project: proj})
			if diag.HasErrors(ds) {
				loc := func(off int) (int, int) { p := tree.Position(off); return p.Line, p.Column }
				b, _ := diag.Marshal(ds, loc)
				return textResult(string(b), true)
			}
			prod, _, more := compiler.BuildWith(f, in.Output, compiler.Options{Context: ctx})
			ds = diag.Dedup(append(ds, more...))
			if prod == nil || diag.HasErrors(ds) {
				loc := func(off int) (int, int) { p := tree.Position(off); return p.Line, p.Column }
				b, _ := diag.Marshal(ds, loc)
				return textResult(string(b), true)
			}
			if err := compiler.Write(prod, in.OutDir); err != nil {
				return textResult(err.Error(), true)
			}
			type outFileDoc struct {
				Name      string `json:"name"`
				Level     int    `json:"level"`
				SHA256    string `json:"sha256"`
				Triangles int    `json:"triangles"`
				Size      int    `json:"size"`
			}
			type outDoc struct {
				Name      string       `json:"name"`
				FirSHA256 string       `json:"fir_sha256"`
				Files     []outFileDoc `json:"files"`
			}
			var outputs []outDoc
			for _, op := range prod.Outputs {
				od := outDoc{Name: op.Name, FirSHA256: op.FirSHA256}
				for _, fl := range op.Files {
					od.Files = append(od.Files, outFileDoc{
						Name: fl.Name, Level: fl.Level, SHA256: fl.SHA256,
						Triangles: fl.Triangles, Size: fl.Size,
					})
				}
				outputs = append(outputs, od)
			}
			return textResult(map[string]any{
				"ok":           true,
				"asset":        prod.Asset,
				"out_dir":      in.OutDir,
				"record":       prod.RecordName(),
				"input_sha256": prod.InputSHA256,
				"outputs":      outputs,
				"census":       prod.CensusRows(),
			}, false)
		},
	})

	s.Register(Tool{
		Name:        "greenware_render",
		Description: "Headlessly render any .glb or .gw asset to a deterministic PNG (shaded, normal, depth, wireframe, crease, object_id, silhouette, or 2x2 contact sheet) and return both metrics and the PNG image.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"file"},
			"properties": map[string]any{
				"file":         map[string]any{"type": "string", "description": "Path to .glb or .gw file"},
				"output":       map[string]any{"type": "string", "description": "Optional output name when file is .gw"},
				"lod":          map[string]any{"type": "integer", "description": "Optional LOD level (0 = source) when file is .gw"},
				"view":         map[string]any{"type": "string", "description": "three-quarter, front, back, left, right, side, top, bottom, or sheet"},
				"mode":         map[string]any{"type": "string", "description": "shaded, normal, depth, wireframe, crease, object_id, or silhouette"},
				"width":        map[string]any{"type": "integer"},
				"height":       map[string]any{"type": "integer"},
				"ssaa":         map[string]any{"type": "boolean", "description": "Enable deterministic 2x2 linear-light supersampling"},
				"clip":         map[string]any{"type": "string"},
				"time":         map[string]any{"type": "number"},
				"show_sockets": map[string]any{"type": "boolean"},
				"out_png":      map[string]any{"type": "string", "description": "Optional path to save the PNG"},
			},
		},
		Handler: func(ctx context.Context, raw json.RawMessage) ToolResult {
			var in struct {
				File        string  `json:"file"`
				Output      string  `json:"output"`
				LOD         int     `json:"lod"`
				View        string  `json:"view"`
				Mode        string  `json:"mode"`
				Width       int     `json:"width"`
				Height      int     `json:"height"`
				SSAA        bool    `json:"ssaa"`
				Clip        string  `json:"clip"`
				Time        float64 `json:"time"`
				ShowSockets bool    `json:"show_sockets"`
				OutPNG      string  `json:"out_png"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return textResult(err.Error(), true)
			}
			glbBytes, err := loadOrCompileGLB(ctx, in.File, in.Output, in.LOD)
			if err != nil {
				return textResult(err.Error(), true)
			}
			view, err := render.ParseView(in.View)
			if err != nil {
				return textResult(err.Error(), true)
			}
			mode, err := render.ParseMode(in.Mode)
			if err != nil {
				return textResult(err.Error(), true)
			}
			res, err := render.RenderGLB(glbBytes, render.Options{
				Width:       in.Width,
				Height:      in.Height,
				View:        view,
				Mode:        mode,
				SSAA:        in.SSAA,
				Clip:        in.Clip,
				Time:        in.Time,
				ShowSockets: in.ShowSockets,
			})
			if err != nil {
				return textResult(err.Error(), true)
			}
			if in.OutPNG != "" {
				if err := os.WriteFile(in.OutPNG, res.PNG, 0o644); err != nil {
					return textResult(err.Error(), true)
				}
			}
			metaJSON, _ := json.MarshalIndent(res, "", "  ")
			return ToolResult{
				Content: []ContentBlock{
					{Type: "text", Text: string(metaJSON)},
					{Type: "image", Data: base64.StdEncoding.EncodeToString(res.PNG), MimeType: "image/png"},
				},
			}
		},
	})

	s.Register(Tool{
		Name:        "greenware_accept",
		Description: "Run a .accept.gw acceptance contract against built GLBs (--glb-dir with source) or a standalone GLB (--glb without source).",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"accept_file"},
			"properties": map[string]any{
				"source_file": map[string]any{"type": "string"},
				"accept_file": map[string]any{"type": "string"},
				"glb_dir":     map[string]any{"type": "string"},
				"glb":         map[string]any{"type": "string"},
				"fail_dir":    map[string]any{"type": "string"},
				"project":     map[string]any{"type": "string"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) ToolResult {
			var in struct {
				Source  string `json:"source_file"`
				Accept  string `json:"accept_file"`
				GLBDir  string `json:"glb_dir"`
				GLB     string `json:"glb"`
				FailDir string `json:"fail_dir"`
				Project string `json:"project"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return textResult(err.Error(), true)
			}
			var args []string
			if in.GLB != "" {
				args = append(args, in.Accept, "--glb", in.GLB)
			} else {
				if in.Source == "" || in.GLBDir == "" {
					return textResult(map[string]any{
						"ok":    false,
						"error": "provide either glb, or both source_file and glb_dir",
					}, true)
				}
				args = append(args, in.Source, in.Accept, "--glb-dir", in.GLBDir)
			}
			if in.FailDir != "" {
				args = append(args, "--fail-dir", in.FailDir)
			}
			if in.Project != "" {
				args = append(args, "--project", in.Project)
			}
			args = append(args, "--json")
			var stdout, stderr bytes.Buffer
			code := accept.Command(args, &stdout, &stderr)
			out := stdout.String()
			if out == "" {
				out = stderr.String()
			}
			return textResult(out, code != 0)
		},
	})

	s.Register(Tool{
		Name:        "greenware_edit",
		Description: "Apply structure-preserving, comment-preserving edits to a .gw file with optional base_source_sha optimistic concurrency checking and ordered typed edits, then validate diagnostics.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"file"},
			"properties": map[string]any{
				"file":            map[string]any{"type": "string"},
				"base_source_sha": map[string]any{"type": "string", "description": "Optional SHA-256 hex digest of expected file contents; rejects with GW-CONFLICT if stale"},
				"project":         map[string]any{"type": "string", "description": "Optional project root for validation"},
				"edits": map[string]any{
					"type":        "array",
					"description": "Ordered typed edit operations: {op: set|insert|delete|import, path, value, parent, snippet, alias}",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"op":      map[string]any{"type": "string"},
							"path":    map[string]any{"type": "string"},
							"value":   map[string]any{"type": "string"},
							"parent":  map[string]any{"type": "string"},
							"snippet": map[string]any{"type": "string"},
							"alias":   map[string]any{"type": "string"},
						},
					},
				},
				"sets":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Legacy list of path=value strings, e.g. param.height=4m"},
				"inserts": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Legacy list of parent=snippet strings"},
				"deletes": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Legacy list of block paths to delete"},
				"imports": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Legacy list of path=alias imports"},
				"write":   map[string]any{"type": "boolean"},
				"force":   map[string]any{"type": "boolean"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) ToolResult {
			var in struct {
				File          string        `json:"file"`
				BaseSourceSHA string        `json:"base_source_sha"`
				Project       string        `json:"project"`
				Edits         []OrderedEdit `json:"edits"`
				Sets          []string      `json:"sets"`
				Inserts       []string      `json:"inserts"`
				Deletes       []string      `json:"deletes"`
				Imports       []string      `json:"imports"`
				Write         bool          `json:"write"`
				Force         bool          `json:"force"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return textResult(err.Error(), true)
			}
			if len(in.Edits) == 0 && len(in.Sets) == 0 && len(in.Inserts) == 0 && len(in.Deletes) == 0 && len(in.Imports) == 0 {
				return textResult(map[string]any{"ok": false, "error": "at least one edit operation is required"}, true)
			}

			orig, err := os.ReadFile(in.File)
			if err != nil {
				return textResult(map[string]any{"ok": false, "error": err.Error()}, true)
			}
			beforeSum := sha256.Sum256(orig)
			beforeSHA := hex.EncodeToString(beforeSum[:])
			if in.BaseSourceSHA != "" && !strings.EqualFold(strings.TrimSpace(in.BaseSourceSHA), beforeSHA) {
				return textResult(map[string]any{
					"ok":           false,
					"code":         "GW-CONFLICT",
					"error":        fmt.Sprintf("stale base_source_sha: expected %s, disk has %s", in.BaseSourceSHA, beforeSHA),
					"expected_sha": in.BaseSourceSHA,
					"actual_sha":   beforeSHA,
				}, true)
			}

			updated, applied, err := ApplyOrderedEdits(orig, in.Edits, in.Sets, in.Inserts, in.Deletes, in.Imports)
			if err != nil {
				return textResult(map[string]any{"ok": false, "error": err.Error()}, true)
			}

			// Validate edited source before writing.
			tree := lang.Parse(updated)
			proj, _ := ast.OpenProject(in.File, in.Project)
			f, ds := ast.LowerWith(tree, ast.Options{Project: proj})
			if !f.Broken {
				_, more := resolve.EvaluateAll(f)
				ds = append(ds, more...)
			}
			ds = diag.Dedup(ds)
			hasErr := diag.HasErrors(ds)
			type diagRow struct {
				Code     string `json:"code"`
				Severity string `json:"severity"`
				Line     int    `json:"line"`
				Column   int    `json:"column"`
				Message  string `json:"message"`
			}
			diagRows := make([]diagRow, 0, len(ds))
			for _, d := range ds {
				pos := tree.Position(d.Span.Start)
				diagRows = append(diagRows, diagRow{
					Code: string(d.Code), Severity: d.Severity.String(),
					Line: pos.Line, Column: pos.Column, Message: d.Message,
				})
			}

			afterSum := sha256.Sum256(updated)
			afterSHA := hex.EncodeToString(afterSum[:])
			changed := !bytes.Equal(orig, updated)
			written := false
			if in.Write && (!hasErr || in.Force) {
				if _, werr := tools.WriteFileChecked(in.File, beforeSHA, updated); werr != nil {
					if ce, isConf := tools.IsConflict(werr); isConf {
						return textResult(map[string]any{
							"ok":           false,
							"code":         "GW-CONFLICT",
							"error":        ce.Error(),
							"expected_sha": ce.ExpectedSHA,
							"actual_sha":   ce.ActualSHA,
						}, true)
					}
					return textResult(map[string]any{"ok": false, "error": werr.Error()}, true)
				}
				written = true
			}
			ok := !hasErr
			return textResult(map[string]any{
				"schema":        "greenware.edit/2",
				"ok":            ok,
				"file":          in.File,
				"changed":       changed,
				"written":       written,
				"before_sha256": beforeSHA,
				"after_sha256":  afterSHA,
				"edits_applied": applied,
				"diagnostics":   diagRows,
			}, !ok)
		},
	})

	s.Register(Tool{
		Name:        "greenware_diff_glb",
		Description: "Compare two GLB files geometrically (census, bounds, sockets, BVH Hausdorff surface distance) and visually (pixel diff).",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"old_glb", "new_glb"},
			"properties": map[string]any{
				"old_glb": map[string]any{"type": "string"},
				"new_glb": map[string]any{"type": "string"},
				"view":    map[string]any{"type": "string"},
				"width":   map[string]any{"type": "integer"},
				"height":  map[string]any{"type": "integer"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) ToolResult {
			var in struct {
				Old    string `json:"old_glb"`
				New    string `json:"new_glb"`
				View   string `json:"view"`
				Width  int    `json:"width"`
				Height int    `json:"height"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return textResult(err.Error(), true)
			}
			bA, err := os.ReadFile(in.Old)
			if err != nil {
				return textResult(err.Error(), true)
			}
			bB, err := os.ReadFile(in.New)
			if err != nil {
				return textResult(err.Error(), true)
			}
			view, _ := render.ParseView(in.View)
			if in.Width == 0 {
				in.Width = 256
			}
			if in.Height == 0 {
				in.Height = 256
			}
			rep, pngBytes, err := tools.CompareGLB(in.Old, bA, in.New, bB, view, in.Width, in.Height)
			if err != nil {
				return textResult(err.Error(), true)
			}
			metaJSON, _ := json.MarshalIndent(rep, "", "  ")
			return ToolResult{
				Content: []ContentBlock{
					{Type: "text", Text: string(metaJSON)},
					{Type: "image", Data: base64.StdEncoding.EncodeToString(pngBytes), MimeType: "image/png"},
				},
			}
		},
	})

	s.Register(Tool{
		Name:        "greenware_registry",
		Description: "Return Greenware's complete live language registry (kinds, fields, defaults, ranges, rows, child blocks) so agents never guess syntax or field names.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"kind": map[string]any{"type": "string", "description": "Optional kind filter (e.g. box, capsule, torus, extrude, sdf, nurbs_surface)"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) ToolResult {
			var in struct {
				Kind string `json:"kind"`
			}
			_ = json.Unmarshal(raw, &in)
			filter := strings.ToLower(strings.TrimSpace(in.Kind))
			type fieldDoc struct {
				Name        string   `json:"name"`
				Type        string   `json:"type"`
				Required    bool     `json:"required,omitempty"`
				Enum        []string `json:"enum,omitempty"`
				Default     string   `json:"default,omitempty"`
				Unsupported string   `json:"unsupported,omitempty"`
				Doc         string   `json:"doc,omitempty"`
			}
			type kindDoc struct {
				Name    string     `json:"name"`
				Context string     `json:"context"`
				IsShape bool       `json:"is_shape,omitempty"`
				Doc     string     `json:"doc,omitempty"`
				Blocks  []string   `json:"blocks,omitempty"`
				Fields  []fieldDoc `json:"fields"`
			}
			var out []kindDoc
			for _, k := range registry.Kinds() {
				if filter != "" && strings.ToLower(k.Name) != filter {
					continue
				}
				kd := kindDoc{Name: k.Name, Context: fmt.Sprint(k.Context), IsShape: k.IsShape, Doc: k.Doc, Blocks: k.Blocks}
				for _, f := range k.Fields {
					fd := fieldDoc{Name: f.Name, Type: fmt.Sprint(f.Type.Kind), Required: f.Required, Enum: f.Type.Enum, Unsupported: f.Unsupported, Doc: f.Doc}
					if f.Default != nil {
						fd.Default = f.Default.Format()
					}
					kd.Fields = append(kd.Fields, fd)
				}
				out = append(out, kd)
			}
			return textResult(map[string]any{"schema": "greenware.registry/1", "kinds": out}, false)
		},
	})

	s.Register(Tool{
		Name:        "greenware_fingerprint",
		Description: "Compute the deterministic 64D geometric shape fingerprint and manufacturability report for any GLB.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"file"},
			"properties": map[string]any{
				"file": map[string]any{"type": "string"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) ToolResult {
			var in struct {
				File string `json:"file"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return textResult(err.Error(), true)
			}
			data, err := os.ReadFile(in.File)
			if err != nil {
				return textResult(err.Error(), true)
			}
			rep, err := tools.AnalyzeGLBFingerprint(in.File, data)
			if err != nil {
				return textResult(err.Error(), true)
			}
			return textResult(rep, false)
		},
	})

	s.Register(Tool{
		Name:        "greenware_sockets",
		Description: "Inspect named attachment frames (sockets) and model-space transforms in any GLB.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"file"},
			"properties": map[string]any{
				"file": map[string]any{"type": "string"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) ToolResult {
			var in struct {
				File string `json:"file"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return textResult(err.Error(), true)
			}
			data, err := os.ReadFile(in.File)
			if err != nil {
				return textResult(err.Error(), true)
			}
			set, err := socket.ReadGLB(data)
			if err != nil {
				return textResult(err.Error(), true)
			}
			return textResult(set, false)
		},
	})

	s.Register(Tool{
		Name:        "greenware_describe",
		Description: "Summarize all declarations in a .gw source file.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"file"},
			"properties": map[string]any{
				"file": map[string]any{"type": "string"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) ToolResult {
			var in struct {
				File string `json:"file"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return textResult(err.Error(), true)
			}
			var stdout, stderr bytes.Buffer
			code := tools.Describe([]string{in.File, "--json"}, &stdout, &stderr)
			if stdout.Len() > 0 {
				return textResult(stdout.String(), code != 0)
			}
			return textResult(stderr.String(), true)
		},
	})

	s.Register(Tool{
		Name:        "greenware_explain",
		Description: "Explain a Greenware diagnostic code (e.g. GW-UNIT, GW-LOCK, GW-ACCEPT).",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"code"},
			"properties": map[string]any{
				"code": map[string]any{"type": "string"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) ToolResult {
			var in struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return textResult(err.Error(), true)
			}
			var stdout, stderr bytes.Buffer
			code := tools.Explain([]string{in.Code, "--json"}, &stdout, &stderr)
			if stdout.Len() > 0 {
				return textResult(stdout.String(), code != 0)
			}
			return textResult(stderr.String(), true)
		},
	})

	s.Register(Tool{
		Name:        "greenware_repair_propose",
		Description: "Deterministically search authorized bounded parameters for the smallest surgical .gw edit that satisfies a failing CAD witness expectation across every (output, LOD) cell without regressing any passing expectation. Strictly read-only.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"file", "accept_file"},
			"properties": map[string]any{
				"file":                  map[string]any{"type": "string", "description": "Path to .gw source file"},
				"accept_file":           map[string]any{"type": "string", "description": "Path to .accept.gw contract file"},
				"project":               map[string]any{"type": "string", "description": "Optional project root"},
				"target_expectation_id": map[string]any{"type": "string", "description": "Optional exact accept ExpectReport.ID; defaults to first failing CAD witness"},
				"max_candidates":        map[string]any{"type": "integer", "description": "Maximum candidate evaluations (default 64, cap 256)"},
				"params": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"name":         map[string]any{"type": "string"},
							"min":          map[string]any{"type": "number"},
							"max":          map[string]any{"type": "number"},
							"step":         map[string]any{"type": "number"},
							"unit":         map[string]any{"type": "string"},
							"prior_values": map[string]any{"type": "array", "items": map[string]any{"type": "number"}},
						},
					},
				},
			},
		},
		Handler: func(ctx context.Context, raw json.RawMessage) ToolResult {
			var in struct {
				File                string                  `json:"file"`
				AcceptFile          string                  `json:"accept_file"`
				Project             string                  `json:"project"`
				TargetExpectationID string                  `json:"target_expectation_id"`
				MaxCandidates       int                     `json:"max_candidates"`
				Params              []tools.RepairParamSpec `json:"params"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return textResult(err.Error(), true)
			}
			prop, err := tools.ProposeParametricRepair(tools.RepairRequest{
				SourcePath:          in.File,
				AcceptPath:          in.AcceptFile,
				ProjectDir:          in.Project,
				TargetExpectationID: in.TargetExpectationID,
				Params:              in.Params,
				MaxCandidates:       in.MaxCandidates,
				Context:             ctx,
			})
			if err != nil {
				return textResult(map[string]any{"ok": false, "error": err.Error(), "proposal": prop}, true)
			}
			if prop != nil && prop.Status == "found" && len(prop.CandidateSource) > 0 {
				s.cacheProposal(prop.CandidateSourceSHA, prop.CandidateSource)
			}
			isErr := prop == nil || prop.Status == "refused"
			return textResult(prop, isErr)
		},
	})

	s.Register(Tool{
		Name:        "greenware_repair_apply",
		Description: "Atomically apply a previously previewed witness-guided repair proposal after verifying base_source_sha, accept_sha, dependency_digest, and candidate_source_sha have not drifted.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"file", "accept_file", "base_source_sha", "accept_sha", "dependency_digest", "candidate_source_sha"},
			"properties": map[string]any{
				"file":                 map[string]any{"type": "string"},
				"accept_file":          map[string]any{"type": "string"},
				"project":              map[string]any{"type": "string"},
				"base_source_sha":      map[string]any{"type": "string"},
				"accept_sha":           map[string]any{"type": "string"},
				"dependency_digest":    map[string]any{"type": "string"},
				"candidate_source_sha": map[string]any{"type": "string"},
				"candidate_source":     map[string]any{"type": "string", "description": "Optional exact candidate source text (looked up from preview cache if omitted)"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) ToolResult {
			var in struct {
				File               string `json:"file"`
				AcceptFile         string `json:"accept_file"`
				Project            string `json:"project"`
				BaseSourceSHA      string `json:"base_source_sha"`
				AcceptSHA          string `json:"accept_sha"`
				DependencyDigest   string `json:"dependency_digest"`
				CandidateSourceSHA string `json:"candidate_source_sha"`
				CandidateSource    string `json:"candidate_source"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return textResult(err.Error(), true)
			}
			var candBytes []byte
			if in.CandidateSource != "" {
				candBytes = []byte(in.CandidateSource)
			} else if cached, ok := s.lookupProposal(in.CandidateSourceSHA); ok {
				candBytes = cached
			} else {
				return textResult(map[string]any{
					"ok":    false,
					"error": "candidate_source_sha not found in server preview cache; re-run greenware_repair_propose or pass candidate_source",
				}, true)
			}
			if actualCandSHA := tools.SHA256Hex(candBytes); !strings.EqualFold(actualCandSHA, strings.TrimSpace(in.CandidateSourceSHA)) {
				return textResult(map[string]any{
					"ok":           false,
					"code":         "GW-CONFLICT",
					"error":        "candidate_source bytes do not match candidate_source_sha",
					"expected_sha": in.CandidateSourceSHA,
					"actual_sha":   actualCandSHA,
				}, true)
			}
			writtenPath, err := tools.VerifyAndApplyRepairFile(
				in.File, in.AcceptFile, in.Project,
				in.BaseSourceSHA, in.AcceptSHA, in.DependencyDigest,
				candBytes,
			)
			if err != nil {
				if ce, isConf := tools.IsConflict(err); isConf {
					return textResult(map[string]any{
						"ok":           false,
						"code":         "GW-CONFLICT",
						"error":        ce.Error(),
						"expected_sha": ce.ExpectedSHA,
						"actual_sha":   ce.ActualSHA,
					}, true)
				}
				return textResult(map[string]any{"ok": false, "error": err.Error()}, true)
			}
			return textResult(map[string]any{
				"schema":               tools.RepairSchemaV1,
				"ok":                   true,
				"written":              true,
				"file":                 writtenPath,
				"base_source_sha":      in.BaseSourceSHA,
				"candidate_source_sha": in.CandidateSourceSHA,
			}, false)
		},
	})
}

func loadOrCompileGLB(ctx context.Context, path, output string, lod int) ([]byte, error) {
	if strings.EqualFold(filepath.Ext(path), ".gw") {
		src, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		tree := lang.Parse(src)
		proj, _ := ast.OpenProject(path, "")
		f, ds := ast.LowerWith(tree, ast.Options{Project: proj})
		if diag.HasErrors(ds) {
			return nil, fmt.Errorf("source %s has diagnostics: %s", path, ds[0].Message)
		}
		prod, _, more := compiler.BuildWith(f, output, compiler.Options{Context: ctx})
		ds = append(ds, more...)
		if prod == nil || diag.HasErrors(ds) || len(prod.Outputs) == 0 || len(prod.Outputs[0].Files) == 0 {
			if len(ds) > 0 {
				return nil, fmt.Errorf("build %s failed: %s", path, ds[0].Message)
			}
			return nil, fmt.Errorf("build %s produced no GLB output", path)
		}
		op := prod.Outputs[0]
		if lod > 0 {
			for _, fl := range op.Files {
				if fl.Level == lod {
					return fl.GLB, nil
				}
			}
			return nil, fmt.Errorf("output %q has no LOD level %d", op.Name, lod)
		}
		return op.Files[0].GLB, nil
	}
	return os.ReadFile(path)
}
