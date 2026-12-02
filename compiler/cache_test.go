package compiler_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"m31labs.dev/greenware/ast"
	"m31labs.dev/greenware/compiler"
	"m31labs.dev/greenware/diag"
	"m31labs.dev/greenware/lang"
)

func TestP13MeshCacheBitIdenticalAndCancellation(t *testing.T) {
	bracketPath := filepath.Join("..", "examples", "bracket", "bracket.gw")
	src, err := os.ReadFile(bracketPath)
	if err != nil {
		t.Fatalf("read bracket.gw: %v", err)
	}
	f, ds := ast.Lower(lang.Parse(src))
	if diag.HasErrors(ds) {
		t.Fatalf("lower failed: %v", ds)
	}

	// 1. Cold build (no cache).
	cold, _, dsCold := compiler.BuildWith(f, "", compiler.Options{})
	if diag.HasErrors(dsCold) || cold == nil || len(cold.Outputs) == 0 {
		t.Fatalf("cold build failed: %v", dsCold)
	}
	if cold.Outputs[0].Resolved == nil {
		t.Fatal("expected BuildWith to populate OutputProduct.Resolved")
	}

	// 2. First build with cache populates entries (misses > 0, hits == 0).
	cache := compiler.NewMeshCache(64)
	p1, _, ds1 := compiler.BuildWith(f, "", compiler.Options{Cache: cache})
	if diag.HasErrors(ds1) || p1 == nil {
		t.Fatalf("cache populate build failed: %v", ds1)
	}
	if p1.Outputs[0].Files[0].SHA256 != cold.Outputs[0].Files[0].SHA256 {
		t.Fatalf("populated cache GLB SHA differs from cold: %s vs %s", p1.Outputs[0].Files[0].SHA256, cold.Outputs[0].Files[0].SHA256)
	}
	st1 := cache.Stats()
	if st1.Misses == 0 || st1.Entries == 0 {
		t.Fatalf("expected cache population, got %+v", st1)
	}

	// 3. Second warm build hits cache AND produces bit-for-bit identical GLB SHA-256!
	p2, _, ds2 := compiler.BuildWith(f, "", compiler.Options{Cache: cache})
	if diag.HasErrors(ds2) || p2 == nil {
		t.Fatalf("warm cache build failed: %v", ds2)
	}
	if p2.Outputs[0].Files[0].SHA256 != cold.Outputs[0].Files[0].SHA256 {
		t.Fatalf("warm cache GLB SHA differs from cold: %s vs %s", p2.Outputs[0].Files[0].SHA256, cold.Outputs[0].Files[0].SHA256)
	}
	st2 := cache.Stats()
	if st2.Hits < uint64(st1.Entries) {
		t.Fatalf("expected warm build cache hits >= %d, got %+v", st1.Entries, st2)
	}

	// 4. Cancelled context aborts compilation cleanly.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pc, _, dsc := compiler.BuildWith(f, "", compiler.Options{Cache: cache, Context: ctx})
	if pc != nil || !diag.HasErrors(dsc) {
		t.Fatalf("expected cancelled context to abort build, got prod=%v diags=%v", pc != nil, dsc)
	}
}
