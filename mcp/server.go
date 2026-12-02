// Package mcp implements a zero-dependency stdio JSON-RPC 2.0 Model Context
// Protocol (MCP) server exposing Greenware's check, build, accept, render,
// diff, diff-glb, edit, describe, sockets, explain, registry, search, and
// fingerprint tools to AI agents and studio hosts (including Kiln).
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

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
		resp.Result = t.Handler(ctx, p.Arguments)
	default:
		resp.Error = &RPCError{Code: -32601, Message: fmt.Sprintf("unknown method %q", req.Method)}
	}
	return resp, false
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
		Handler: func(_ context.Context, raw json.RawMessage) ToolResult {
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
			prod, _, more := compiler.BuildWith(f, in.Output, compiler.Options{})
			ds = diag.Dedup(append(ds, more...))
			if prod == nil || diag.HasErrors(ds) {
				loc := func(off int) (int, int) { p := tree.Position(off); return p.Line, p.Column }
				b, _ := diag.Marshal(ds, loc)
				return textResult(string(b), true)
			}
			if err := compiler.Write(prod, in.OutDir); err != nil {
				return textResult(err.Error(), true)
			}
			return textResult(map[string]any{
				"ok":           true,
				"asset":        prod.Asset,
				"out_dir":      in.OutDir,
				"record":       prod.RecordName(),
				"input_sha256": prod.InputSHA256,
				"census":       prod.CensusRows(),
			}, false)
		},
	})

	s.Register(Tool{
		Name:        "greenware_render",
		Description: "Headlessly render any .glb or .gw asset to a deterministic PNG (shaded, normal, depth, wireframe, silhouette, or 2x2 contact sheet) and return both metrics and the PNG image.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"file"},
			"properties": map[string]any{
				"file":         map[string]any{"type": "string", "description": "Path to .glb or .gw file"},
				"view":         map[string]any{"type": "string", "description": "three-quarter, front, back, left, right, side, top, bottom, or sheet"},
				"mode":         map[string]any{"type": "string", "description": "shaded, normal, depth, wireframe, or silhouette"},
				"width":        map[string]any{"type": "integer"},
				"height":       map[string]any{"type": "integer"},
				"clip":         map[string]any{"type": "string"},
				"time":         map[string]any{"type": "number"},
				"show_sockets": map[string]any{"type": "boolean"},
				"out_png":      map[string]any{"type": "string", "description": "Optional path to save the PNG"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) ToolResult {
			var in struct {
				File        string  `json:"file"`
				View        string  `json:"view"`
				Mode        string  `json:"mode"`
				Width       int     `json:"width"`
				Height      int     `json:"height"`
				Clip        string  `json:"clip"`
				Time        float64 `json:"time"`
				ShowSockets bool    `json:"show_sockets"`
				OutPNG      string  `json:"out_png"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return textResult(err.Error(), true)
			}
			glbBytes, err := loadOrCompileGLB(in.File)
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
		Description: "Apply structure-preserving, comment-preserving --set, --insert, --delete, and --import edits to a .gw file and validate diagnostics.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"file"},
			"properties": map[string]any{
				"file":    map[string]any{"type": "string"},
				"sets":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "List of path=value strings, e.g. param.height=4m"},
				"inserts": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "List of parent=snippet strings, e.g. post=box cap { size = (0.1m, 0.1m, 0.1m) }"},
				"deletes": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "List of block paths to delete, e.g. post/cap"},
				"imports": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "List of path=alias imports, e.g. std/hardware=hw"},
				"write":   map[string]any{"type": "boolean"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) ToolResult {
			var in struct {
				File    string   `json:"file"`
				Sets    []string `json:"sets"`
				Inserts []string `json:"inserts"`
				Deletes []string `json:"deletes"`
				Imports []string `json:"imports"`
				Write   bool     `json:"write"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return textResult(err.Error(), true)
			}
			args := []string{in.File}
			for _, im := range in.Imports {
				args = append(args, "--import", im)
			}
			for _, st := range in.Sets {
				args = append(args, "--set", st)
			}
			for _, ins := range in.Inserts {
				args = append(args, "--insert", ins)
			}
			for _, del := range in.Deletes {
				args = append(args, "--delete", del)
			}
			if in.Write {
				args = append(args, "--write")
			}
			args = append(args, "--json")
			var stdout, stderr bytes.Buffer
			code := tools.Edit(args, &stdout, &stderr)
			out := stdout.String()
			if out == "" {
				out = stderr.String()
			}
			return textResult(out, code != 0)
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
}

func loadOrCompileGLB(path string) ([]byte, error) {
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
		prod, _, more := compiler.BuildWith(f, "", compiler.Options{})
		ds = append(ds, more...)
		if prod == nil || diag.HasErrors(ds) || len(prod.Outputs) == 0 || len(prod.Outputs[0].Files) == 0 {
			if len(ds) > 0 {
				return nil, fmt.Errorf("build %s failed: %s", path, ds[0].Message)
			}
			return nil, fmt.Errorf("build %s produced no GLB output", path)
		}
		return prod.Outputs[0].Files[0].GLB, nil
	}
	return os.ReadFile(path)
}
