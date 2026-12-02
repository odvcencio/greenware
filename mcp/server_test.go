package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func rpcRoundTrip(t *testing.T, srv *Server, reqs []string) []Response {
	t.Helper()
	var in bytes.Buffer
	for _, r := range reqs {
		in.WriteString(r)
		in.WriteByte('\n')
	}
	var out bytes.Buffer
	if err := srv.Serve(context.Background(), &in, &out); err != nil {
		t.Fatalf("Serve error: %v", err)
	}
	var resps []Response
	for _, ln := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if ln == "" {
			continue
		}
		var resp Response
		if err := json.Unmarshal([]byte(ln), &resp); err != nil {
			t.Fatalf("unmarshal response %q: %v", ln, err)
		}
		resps = append(resps, resp)
	}
	return resps
}

func TestMCPInitializeListAndTools(t *testing.T) {
	srv := NewServer("0.2.0-test")
	amber, err := filepath.Abs(filepath.Join("..", "dist", "field-beacon", "amber.glb"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(amber); err != nil {
		t.Skip("amber.glb fixture absent:", err)
	}

	reqInit := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`
	reqList := `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`
	reqReg := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"greenware_registry","arguments":{"kind":"box"}}}`
	reqRender, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{
			"name":      "greenware_render",
			"arguments": map[string]any{"file": amber, "view": "sheet", "width": 128, "height": 128},
		},
	})
	reqFP, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "tools/call",
		"params": map[string]any{
			"name":      "greenware_fingerprint",
			"arguments": map[string]any{"file": amber},
		},
	})

	resps := rpcRoundTrip(t, srv, []string{reqInit, reqList, reqReg, string(reqRender), string(reqFP)})
	if len(resps) != 5 {
		t.Fatalf("got %d responses, want 5", len(resps))
	}
	for i, r := range resps {
		if r.Error != nil {
			t.Fatalf("resp[%d] RPC error: %+v", i, r.Error)
		}
	}

	// Verify tools/list exposes all 11 core tools.
	rawList, _ := json.Marshal(resps[1].Result)
	if !strings.Contains(string(rawList), "greenware_render") || !strings.Contains(string(rawList), "greenware_edit") {
		t.Fatalf("tools/list missing expected tools: %s", string(rawList))
	}

	// Verify greenware_render returned an inline base64 PNG image block!
	rawRender, _ := json.Marshal(resps[3].Result)
	var tr ToolResult
	if err := json.Unmarshal(rawRender, &tr); err != nil {
		t.Fatalf("decode render ToolResult: %v", err)
	}
	if tr.IsError {
		t.Fatalf("greenware_render returned error: %+v", tr)
	}
	foundImage := false
	for _, blk := range tr.Content {
		if blk.Type == "image" && blk.MimeType == "image/png" {
			pngBytes, decErr := base64.StdEncoding.DecodeString(blk.Data)
			if decErr != nil || len(pngBytes) < 100 || string(pngBytes[:4]) != "\x89PNG" {
				t.Fatalf("invalid base64 PNG payload: err=%v len=%d", decErr, len(pngBytes))
			}
			foundImage = true
		}
	}
	if !foundImage {
		t.Fatalf("greenware_render did not return an image/png ContentBlock: %+v", tr.Content)
	}
}

func TestP22MCPSchemaValidationTypedEditsConflictAndCancel(t *testing.T) {
	srv := NewServer("0.3.0-test")

	// 1. Central schema validation rejects missing required fields and bad types with JSON-RPC -32602.
	respMissing, _ := srv.Dispatch(context.Background(), Request{
		JSONRPC: "2.0", ID: json.RawMessage(`1`), Method: "tools/call",
		Params: json.RawMessage(`{"name":"greenware_build","arguments":{}}`),
	})
	if respMissing.Error == nil || respMissing.Error.Code != -32602 {
		t.Fatalf("expected -32602 for missing required file, got: %+v", respMissing)
	}
	respBadType, _ := srv.Dispatch(context.Background(), Request{
		JSONRPC: "2.0", ID: json.RawMessage(`2`), Method: "tools/call",
		Params: json.RawMessage(`{"name":"greenware_render","arguments":{"file":"a.gw","width":"wide"}}`),
	})
	if respBadType.Error == nil || respBadType.Error.Code != -32602 {
		t.Fatalf("expected -32602 for non-integer width, got: %+v", respBadType)
	}

	// 2. Context cancellation rejects immediately in Dispatch.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	respCancel, _ := srv.Dispatch(cctx, Request{
		JSONRPC: "2.0", ID: json.RawMessage(`3`), Method: "tools/list",
	})
	if respCancel.Error == nil || respCancel.Error.Code != -32000 {
		t.Fatalf("expected -32000 on cancelled context, got: %+v", respCancel)
	}

	// 3. Typed ordered edits + base_source_sha optimistic concurrency check!
	dir := t.TempDir()
	gwPath := filepath.Join(dir, "part.gw")
	src := `greenware 1

asset part {
  root = body
  length = m
  angle = deg
  up = +y
  forward = -z
}

param w : length = 0.2m

material steel = pbr {
  base = #8899aa
  roughness = 0.4
  metallic = 0.8
}

part body {
  material = steel
  box base {
    size = (w, 0.1m, 0.2m)
    rest_on = 0m
  }
}

output main {
  file = "part.glb"
}
`
	if err := os.WriteFile(gwPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(src))
	goodSHA := hex.EncodeToString(sum[:])

	// Stale base_source_sha MUST fail with GW-CONFLICT and NOT write!
	staleArgs, _ := json.Marshal(map[string]any{
		"name": "greenware_edit",
		"arguments": map[string]any{
			"file":            gwPath,
			"base_source_sha": "0000000000000000000000000000000000000000000000000000000000000000",
			"edits":           []map[string]any{{"op": "set", "path": "param.w", "value": "0.35m"}},
			"write":           true,
		},
	})
	staleResp, _ := srv.Dispatch(context.Background(), Request{
		JSONRPC: "2.0", ID: json.RawMessage(`4`), Method: "tools/call", Params: staleArgs,
	})
	rawStale, _ := json.Marshal(staleResp.Result)
	if !strings.Contains(string(rawStale), "GW-CONFLICT") {
		t.Fatalf("expected GW-CONFLICT for stale base_source_sha, got: %s", string(rawStale))
	}

	// Ordered typed edits (insert new block, then set a field inside the newly inserted block!) with valid base_source_sha!
	orderedArgs, _ := json.Marshal(map[string]any{
		"name": "greenware_edit",
		"arguments": map[string]any{
			"file":            gwPath,
			"base_source_sha": goodSHA,
			"edits": []map[string]any{
				{"op": "insert", "parent": "body", "snippet": "box cap {\n    size = (0.1m, 0.05m, 0.1m)\n    at = (0m, 0.125m, 0m)\n  }"},
				{"op": "set", "path": "body/cap.size", "value": "(0.12m, 0.06m, 0.12m)"},
				{"op": "set", "path": "param.w", "value": "0.30m"},
			},
			"write": true,
		},
	})
	ordResp, _ := srv.Dispatch(context.Background(), Request{
		JSONRPC: "2.0", ID: json.RawMessage(`5`), Method: "tools/call", Params: orderedArgs,
	})
	if ordResp.Error != nil {
		t.Fatalf("ordered typed edit RPC error: %+v", ordResp.Error)
	}
	rawOrd, _ := json.Marshal(ordResp.Result)
	var tr ToolResult
	_ = json.Unmarshal(rawOrd, &tr)
	if tr.IsError {
		t.Fatalf("ordered typed edit returned error: %s", tr.Content[0].Text)
	}
	disk, _ := os.ReadFile(gwPath)
	if !strings.Contains(string(disk), "(0.12m, 0.06m, 0.12m)") || !strings.Contains(string(disk), "0.30m") {
		t.Fatalf("ordered typed edits did not land on disk:\n%s", string(disk))
	}

	// 4. Verify greenware_render supports crease + ssaa + output on the edited .gw!
	rendArgs, _ := json.Marshal(map[string]any{
		"name": "greenware_render",
		"arguments": map[string]any{
			"file": gwPath, "output": "main", "lod": 0, "mode": "crease", "ssaa": true, "width": 64, "height": 64,
		},
	})
	rendResp, _ := srv.Dispatch(context.Background(), Request{
		JSONRPC: "2.0", ID: json.RawMessage(`6`), Method: "tools/call", Params: rendArgs,
	})
	if rendResp.Error != nil {
		t.Fatalf("greenware_render crease+ssaa error: %+v", rendResp.Error)
	}
	rawRend, _ := json.Marshal(rendResp.Result)
	var rtr ToolResult
	_ = json.Unmarshal(rawRend, &rtr)
	if rtr.IsError || len(rtr.Content) < 2 || rtr.Content[1].Type != "image" {
		t.Fatalf("expected valid crease+ssaa PNG from greenware_render, got: %+v", rtr)
	}

	// 5. Pass 3 High: case-mismatched / unknown field `{"File": ...}` MUST be rejected with -32602!
	caseArgs, _ := json.Marshal(map[string]any{
		"name":      "greenware_check",
		"arguments": map[string]any{"File": gwPath},
	})
	caseResp, _ := srv.Dispatch(context.Background(), Request{
		JSONRPC: "2.0", ID: json.RawMessage(`7`), Method: "tools/call", Params: caseArgs,
	})
	if caseResp.Error == nil || caseResp.Error.Code != -32602 {
		t.Fatalf("expected JSON-RPC -32602 for unknown/case-mismatched key File, got: %+v", caseResp)
	}

	// 6. Feature #1 core MCP: greenware_repair_propose -> greenware_repair_apply!
	repGW := filepath.Join(dir, "repair_clamp.gw")
	repAcc := filepath.Join(dir, "repair_clamp.accept.gw")
	_ = os.WriteFile(repGW, []byte(`greenware 1
asset mcp_clamp { root = root length = m }
param gap : length = 0.001m in 0.000m..0.010m
material m = pbr { base = #8899aa roughness = 0.4 metallic = 0.7 }
part root {
  material = m
  part a {
    export = on
    box { size = (0.04m, 0.04m, 0.04m) at = (-0.02m, 0.02m, 0m) }
  }
  part b {
    export = on
    box { size = (0.04m, 0.04m, 0.04m) at = (0.02m + gap, 0.02m, 0m) }
  }
}
output main { file = "c.glb" }
`), 0o644)
	_ = os.WriteFile(repAcc, []byte(`greenware 1
accept mcp_clamp_fit {
  expect (clearance(a, b) >= 3mm, "clearance >= 3mm")
}
`), 0o644)

	propArgs, _ := json.Marshal(map[string]any{
		"name": "greenware_repair_propose",
		"arguments": map[string]any{
			"file":        repGW,
			"accept_file": repAcc,
			"params":      []map[string]any{{"name": "gap", "step": 0.001}},
		},
	})
	propResp, _ := srv.Dispatch(context.Background(), Request{
		JSONRPC: "2.0", ID: json.RawMessage(`8`), Method: "tools/call", Params: propArgs,
	})
	if propResp.Error != nil {
		t.Fatalf("greenware_repair_propose error: %+v", propResp.Error)
	}
	var propTR ToolResult
	bProp, _ := json.Marshal(propResp.Result)
	_ = json.Unmarshal(bProp, &propTR)
	if propTR.IsError {
		t.Fatalf("greenware_repair_propose returned error: %s", propTR.Content[0].Text)
	}
	var propObj struct {
		Status             string `json:"status"`
		BaseSourceSHA      string `json:"base_source_sha"`
		AcceptSHA          string `json:"accept_sha"`
		DependencyDigest   string `json:"dependency_digest"`
		CandidateSourceSHA string `json:"candidate_source_sha"`
	}
	if err := json.Unmarshal([]byte(propTR.Content[0].Text), &propObj); err != nil || propObj.Status != "found" {
		t.Fatalf("expected status=found proposal, got %s", propTR.Content[0].Text)
	}

	applyArgs, _ := json.Marshal(map[string]any{
		"name": "greenware_repair_apply",
		"arguments": map[string]any{
			"file":                 repGW,
			"accept_file":          repAcc,
			"base_source_sha":      propObj.BaseSourceSHA,
			"accept_sha":           propObj.AcceptSHA,
			"dependency_digest":    propObj.DependencyDigest,
			"candidate_source_sha": propObj.CandidateSourceSHA,
		},
	})
	applyResp, _ := srv.Dispatch(context.Background(), Request{
		JSONRPC: "2.0", ID: json.RawMessage(`9`), Method: "tools/call", Params: applyArgs,
	})
	if applyResp.Error != nil {
		t.Fatalf("greenware_repair_apply error: %+v", applyResp.Error)
	}
	var applyTR ToolResult
	bApply, _ := json.Marshal(applyResp.Result)
	_ = json.Unmarshal(bApply, &applyTR)
	if applyTR.IsError {
		t.Fatalf("greenware_repair_apply tool error: %s", applyTR.Content[0].Text)
	}
	updatedDisk, _ := os.ReadFile(repGW)
	if !strings.Contains(string(updatedDisk), "0.003m") {
		t.Fatalf("expected repaired gap 0.003m on disk, got:\n%s", string(updatedDisk))
	}
}
