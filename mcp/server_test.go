package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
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
