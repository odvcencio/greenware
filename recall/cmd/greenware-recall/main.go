// Command greenware-recall indexes and queries Greenware 3D assets, standard
// libraries, schema docs, 64D geometric shape fingerprints, and HLC design
// trajectories inside an embedded CorkScrewDB, and can expose them via an
// upgraded MCP server alongside all core Greenware MCP tools.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"m31labs.dev/corkscrewdb"
	"m31labs.dev/greenware/mcp"
	"m31labs.dev/greenware/recall"
)

const usage = `usage:
  greenware-recall --db DIR index [workspace_dir] [--compile]
  greenware-recall --db DIR search <query> [--k N] [--kind KIND] [--watertight]
  greenware-recall --db DIR similar <file.glb> [--k N] [--watertight]
  greenware-recall --db DIR context <task> [--k N] [--watertight] [--accept-pass]
  greenware-recall --db DIR history <asset_id>
  greenware-recall --db DIR mcp
`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	dbDir := ".greenware-recall.csdb"
	var rest []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--db" && i+1 < len(args) {
			dbDir = args[i+1]
			i++
		} else if strings.HasPrefix(args[i], "--db=") {
			dbDir = strings.TrimPrefix(args[i], "--db=")
		} else {
			rest = append(rest, args[i])
		}
	}
	if len(rest) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	cmd, sub := rest[0], rest[1:]
	store, err := recall.Open(dbDir, recall.Options{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "greenware-recall: %v\n", err)
		return 1
	}
	defer store.Close()

	switch cmd {
	case "index":
		dir := "."
		compile := false
		for _, a := range sub {
			if a == "--compile" {
				compile = true
			} else if !strings.HasPrefix(a, "-") {
				dir = a
			}
		}
		regN, err := store.IndexRegistry()
		if err != nil {
			fmt.Fprintf(os.Stderr, "greenware-recall index: %v\n", err)
			return 1
		}
		stdN, err := store.IndexStd()
		if err != nil {
			fmt.Fprintf(os.Stderr, "greenware-recall index: %v\n", err)
			return 1
		}
		ws, err := store.IndexWorkspace(dir, compile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "greenware-recall index: %v\n", err)
			return 1
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{
			"db":                 dbDir,
			"registry_indexed":   regN,
			"std_indexed":        stdN,
			"components_indexed": ws.ComponentsIndexed,
			"shapes_indexed":     ws.ShapesIndexed,
			"files_visited":      ws.FilesVisited,
		})
		return 0

	case "search":
		if len(sub) == 0 {
			fmt.Fprint(os.Stderr, usage)
			return 2
		}
		q := sub[0]
		k := 8
		var filters []corkscrewdb.FilterOption
		for i := 1; i < len(sub); i++ {
			switch sub[i] {
			case "--watertight":
				filters = append(filters, corkscrewdb.Filter("watertight", "true"))
			case "--kind":
				if i+1 < len(sub) {
					filters = append(filters, corkscrewdb.Filter("kind", sub[i+1]))
					i++
				}
			case "--k":
				if i+1 < len(sub) {
					k, _ = strconv.Atoi(sub[i+1])
					i++
				}
			}
		}
		hits, err := store.Search(q, k, filters...)
		if err != nil {
			fmt.Fprintf(os.Stderr, "greenware-recall search: %v\n", err)
			return 1
		}
		writeJSON(hits)
		return 0

	case "similar":
		if len(sub) == 0 {
			fmt.Fprint(os.Stderr, usage)
			return 2
		}
		glb, err := os.ReadFile(sub[0])
		if err != nil {
			fmt.Fprintf(os.Stderr, "greenware-recall similar: %v\n", err)
			return 2
		}
		k := 8
		var filters []corkscrewdb.FilterOption
		for i := 1; i < len(sub); i++ {
			if sub[i] == "--watertight" {
				filters = append(filters, corkscrewdb.Filter("watertight", "true"))
			} else if sub[i] == "--k" && i+1 < len(sub) {
				k, _ = strconv.Atoi(sub[i+1])
				i++
			}
		}
		hits, err := store.SimilarToGLB(glb, k, filters...)
		if err != nil {
			fmt.Fprintf(os.Stderr, "greenware-recall similar: %v\n", err)
			return 1
		}
		writeJSON(hits)
		return 0

	case "context":
		if len(sub) == 0 {
			fmt.Fprint(os.Stderr, usage)
			return 2
		}
		req := recall.ContextRequest{Task: sub[0], TopK: 5}
		for i := 1; i < len(sub); i++ {
			switch sub[i] {
			case "--watertight":
				req.RequireWatertight = true
			case "--accept-pass":
				req.RequireAcceptPass = true
			case "--k":
				if i+1 < len(sub) {
					req.TopK, _ = strconv.Atoi(sub[i+1])
					i++
				}
			}
		}
		prov, _ := recall.NewGreenwareContextProvider(store, req.TopK, 4096)
		block, _, err := prov.RetrieveContext(context.Background(), req)
		if err != nil {
			fmt.Fprintf(os.Stderr, "greenware-recall context: %v\n", err)
			return 1
		}
		fmt.Print(block)
		return 0

	case "history":
		if len(sub) == 0 {
			fmt.Fprint(os.Stderr, usage)
			return 2
		}
		vers, err := store.History(sub[0])
		if err != nil {
			fmt.Fprintf(os.Stderr, "greenware-recall history: %v\n", err)
			return 1
		}
		writeJSON(vers)
		return 0

	case "mcp":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		srv := buildRecallMCPServer(store)
		if err := srv.Serve(ctx, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "greenware-recall mcp: %v\n", err)
			return 1
		}
		return 0

	default:
		fmt.Fprintf(os.Stderr, "greenware-recall: unknown command %q\n%s", cmd, usage)
		return 2
	}
}

func buildRecallMCPServer(store *recall.Store) *mcp.Server {
	srv := mcp.NewServer("0.2.0-recall")
	ctxProv, _ := recall.NewGreenwareContextProvider(store, 6, 4096)

	srv.Register(mcp.Tool{
		Name:        "greenware_recall",
		Description: "Hybrid Dense + code-aware BM25F search over Greenware assets, templates, materials, std/ libraries, and schema docs in CorkScrewDB with roaring-bitset metadata filters.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"query"},
			"properties": map[string]any{
				"query":       map[string]any{"type": "string"},
				"k":           map[string]any{"type": "integer"},
				"kind":        map[string]any{"type": "string"},
				"watertight":  map[string]any{"type": "boolean"},
				"accept_pass": map[string]any{"type": "boolean"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) mcp.ToolResult {
			var in struct {
				Query      string `json:"query"`
				K          int    `json:"k"`
				Kind       string `json:"kind"`
				Watertight bool   `json:"watertight"`
				AcceptPass bool   `json:"accept_pass"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return errResult(err.Error())
			}
			var filters []corkscrewdb.FilterOption
			if in.Kind != "" {
				filters = append(filters, corkscrewdb.Filter("kind", in.Kind))
			}
			if in.Watertight {
				filters = append(filters, corkscrewdb.Filter("watertight", "true"))
			}
			if in.AcceptPass {
				filters = append(filters, corkscrewdb.Filter("accept_status", "pass"))
			}
			hits, err := store.Search(in.Query, in.K, filters...)
			if err != nil {
				return errResult(err.Error())
			}
			return jsonResult(hits)
		},
	})

	srv.Register(mcp.Tool{
		Name:        "greenware_similar_shape",
		Description: "Find geometrically similar 3D assets in CorkScrewDB using Greenware's deterministic 64D geometric shape fingerprint.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"file"},
			"properties": map[string]any{
				"file":       map[string]any{"type": "string", "description": "Path to .glb file"},
				"k":          map[string]any{"type": "integer"},
				"watertight": map[string]any{"type": "boolean"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) mcp.ToolResult {
			var in struct {
				File       string `json:"file"`
				K          int    `json:"k"`
				Watertight bool   `json:"watertight"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return errResult(err.Error())
			}
			glb, err := os.ReadFile(in.File)
			if err != nil {
				return errResult(err.Error())
			}
			var filters []corkscrewdb.FilterOption
			if in.Watertight {
				filters = append(filters, corkscrewdb.Filter("watertight", "true"))
			}
			hits, err := store.SimilarToGLB(glb, in.K, filters...)
			if err != nil {
				return errResult(err.Error())
			}
			return jsonResult(hits)
		},
	})

	srv.Register(mcp.Tool{
		Name:        "greenware_context",
		Description: "Retrieve compact verified <|gw_ctx|> snippets for a modeling task with hard watertight/acceptance filters.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"task"},
			"properties": map[string]any{
				"task":        map[string]any{"type": "string"},
				"kind":        map[string]any{"type": "string"},
				"watertight":  map[string]any{"type": "boolean"},
				"accept_pass": map[string]any{"type": "boolean"},
				"k":           map[string]any{"type": "integer"},
			},
		},
		Handler: func(ctx context.Context, raw json.RawMessage) mcp.ToolResult {
			var in struct {
				Task       string `json:"task"`
				Kind       string `json:"kind"`
				Watertight bool   `json:"watertight"`
				AcceptPass bool   `json:"accept_pass"`
				K          int    `json:"k"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return errResult(err.Error())
			}
			block, _, err := ctxProv.RetrieveContext(ctx, recall.ContextRequest{
				Task:              in.Task,
				Kind:              in.Kind,
				RequireWatertight: in.Watertight,
				RequireAcceptPass: in.AcceptPass,
				TopK:              in.K,
			})
			if err != nil {
				return errResult(err.Error())
			}
			return mcp.ToolResult{Content: []mcp.ContentBlock{{Type: "text", Text: block}}}
		},
	})

	srv.Register(mcp.Tool{
		Name:        "greenware_record_iteration",
		Description: "Record an HLC-stamped design iteration checkpoint into CorkScrewDB trajectories.",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []string{"asset_id", "summary"},
			"properties": map[string]any{
				"asset_id":        map[string]any{"type": "string"},
				"summary":         map[string]any{"type": "string"},
				"source":          map[string]any{"type": "string"},
				"accept_passed":   map[string]any{"type": "integer"},
				"accept_failed":   map[string]any{"type": "integer"},
				"failure_summary": map[string]any{"type": "string"},
				"watertight":      map[string]any{"type": "boolean"},
				"triangles":       map[string]any{"type": "integer"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) mcp.ToolResult {
			var rec recall.IterationRecord
			if err := json.Unmarshal(raw, &rec); err != nil {
				return errResult(err.Error())
			}
			clk, err := store.RecordIteration(rec)
			if err != nil {
				return errResult(err.Error())
			}
			return jsonResult(map[string]any{"asset_id": rec.AssetID, "lamport_clock": clk})
		},
	})

	srv.Register(mcp.Tool{
		Name:        "greenware_history",
		Description: "Inspect HLC-versioned design history for an asset or run a point-in-time trajectory search at a specific Lamport clock.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"asset_id": map[string]any{"type": "string"},
				"query":    map[string]any{"type": "string"},
				"at_clock": map[string]any{"type": "integer"},
				"k":        map[string]any{"type": "integer"},
			},
		},
		Handler: func(_ context.Context, raw json.RawMessage) mcp.ToolResult {
			var in struct {
				AssetID string `json:"asset_id"`
				Query   string `json:"query"`
				AtClock uint64 `json:"at_clock"`
				K       int    `json:"k"`
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return errResult(err.Error())
			}
			if in.Query != "" {
				hits, err := store.SearchTrajectoriesAt(in.AtClock, in.Query, in.K)
				if err != nil {
					return errResult(err.Error())
				}
				return jsonResult(hits)
			}
			vers, err := store.History(in.AssetID)
			if err != nil {
				return errResult(err.Error())
			}
			return jsonResult(vers)
		},
	})

	return srv
}

func jsonResult(v any) mcp.ToolResult {
	b, _ := json.MarshalIndent(v, "", "  ")
	return mcp.ToolResult{Content: []mcp.ContentBlock{{Type: "text", Text: string(b)}}}
}

func errResult(msg string) mcp.ToolResult {
	return mcp.ToolResult{IsError: true, Content: []mcp.ContentBlock{{Type: "text", Text: msg}}}
}

func writeJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
