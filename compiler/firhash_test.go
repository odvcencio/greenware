package compiler

import (
	"testing"

	"m31labs.dev/greenware/ast"
	"m31labs.dev/greenware/diag"
	"m31labs.dev/greenware/lang"
)

func buildTestSource(t *testing.T, src string) *OutputProduct {
	t.Helper()
	tree := lang.Parse([]byte(src))
	f, lds := ast.Lower(tree)
	if diag.HasErrors(lds) {
		t.Fatalf("lower errors: %v", lds)
	}
	prod, ds := Build(f, "")
	if diag.HasErrors(ds) {
		t.Fatalf("build errors: %v", ds)
	}
	if prod == nil || len(prod.Outputs) == 0 || len(prod.Outputs[0].Files) == 0 {
		t.Fatalf("empty build output")
	}
	return prod.Outputs[0]
}

// TestFIRHashIncludesIndexedArrayCopies verifies P0.5: indexed arrays that
// match on copy 0 but diverge on copy >= 1 must produce distinct FIR and GLB
// hashes, while comment-only edits must preserve both hashes byte-for-byte.
func TestFIRHashIncludesIndexedArrayCopies(t *testing.T) {
	base := func(comment, stepExpr string) string {
		return `greenware 1
` + comment + `
asset pins {
  title = "Indexed pins"
  root = pins
  length = m
  angle = deg
  up = y
  forward = -z
}

material steel = pbr {
  base = #8a94a0
  roughness = 0.4
  metallic = 0.8
}

part pins {
  material = steel
  array row {
    count = 3
    step = (0.2m, 0, 0)
    index = i
    cylinder pin {
      at = (0, 0.05m, 0)
      radius = 0.04m + ` + stepExpr + `
      height = 0.1m
      caps = on
    }
  }
}

output main {
  file = "pins.glb"
}
`
	}

	a := buildTestSource(t, base("// comment A", "i * 0.005m"))
	aComment := buildTestSource(t, base("// completely different comment B\n// extra line", "i * 0.005m"))
	b := buildTestSource(t, base("// comment A", "i * 0.025m"))

	if a.FirSHA256 != aComment.FirSHA256 {
		t.Fatalf("comment-only change altered FirSHA256: %s vs %s", a.FirSHA256, aComment.FirSHA256)
	}
	if a.Files[0].SHA256 != aComment.Files[0].SHA256 {
		t.Fatalf("comment-only change altered GLB SHA256: %s vs %s", a.Files[0].SHA256, aComment.Files[0].SHA256)
	}
	if a.FirSHA256 == b.FirSHA256 {
		t.Fatalf("indexed arrays differing after copy 0 collided on FirSHA256: %s", a.FirSHA256)
	}
	if a.Files[0].SHA256 == b.Files[0].SHA256 {
		t.Fatalf("indexed arrays differing after copy 0 collided on GLB SHA256: %s", a.Files[0].SHA256)
	}
}
