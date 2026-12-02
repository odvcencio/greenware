package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/greenware/mcp"
	"m31labs.dev/greenware/recall"
)

func TestGreenwareRecallMCPServer(t *testing.T) {
	dbDir := filepath.Join(t.TempDir(), "mcp-recall.csdb")
	st, err := recall.Open(dbDir, recall.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := st.IndexRegistry(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.IndexStd(); err != nil {
		t.Fatal(err)
	}

	srv := buildRecallMCPServer(st)
	var in bytes.Buffer
	in.WriteString(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}` + "\n")
	in.WriteString(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"greenware_recall","arguments":{"query":"gusset_bracket","kind":"template","k":3}}}` + "\n")
	in.WriteString(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"greenware_record_iteration","arguments":{"asset_id":"demo","summary":"v1 pass","accept_passed":4,"watertight":true,"triangles":256}}}` + "\n")
	in.WriteString(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"greenware_history","arguments":{"asset_id":"demo"}}}` + "\n")

	var out bytes.Buffer
	if err := srv.Serve(context.Background(), &in, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 MCP responses, got %d:\n%s", len(lines), out.String())
	}
	for i, ln := range lines {
		var resp mcp.Response
		if err := json.Unmarshal([]byte(ln), &resp); err != nil {
			t.Fatalf("resp[%d] decode: %v", i, err)
		}
		if resp.Error != nil {
			t.Fatalf("resp[%d] error: %+v", i, resp.Error)
		}
	}
	if !strings.Contains(lines[0], "greenware_recall") || !strings.Contains(lines[0], "greenware_similar_shape") || !strings.Contains(lines[0], "greenware_render") {
		t.Fatalf("tools/list missing expected combined tools: %s", lines[0])
	}
	if !strings.Contains(lines[1], "gusset_bracket") {
		t.Fatalf("greenware_recall did not return gusset_bracket: %s", lines[1])
	}
	if !strings.Contains(lines[3], "v1 pass") {
		t.Fatalf("greenware_history missing recorded iteration: %s", lines[3])
	}
}
