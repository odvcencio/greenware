package mesh

import (
	"math"
	"testing"
)

func makeUnitCube() *Mesh {
	// Watertight 1m x 1m x 1m cube from (0,0,0) to (1,1,1) with outward normals.
	m := &Mesh{
		Positions: []Vec3{
			{0, 0, 0}, {1, 0, 0}, {1, 1, 0}, {0, 1, 0},
			{0, 0, 1}, {1, 0, 1}, {1, 1, 1}, {0, 1, 1},
		},
	}
	type face struct {
		a, b, c, d int32
		n          Vec3
	}
	faces := []face{
		{4, 5, 6, 7, Vec3{0, 0, 1}},  // +Z
		{1, 0, 3, 2, Vec3{0, 0, -1}}, // -Z
		{5, 1, 2, 6, Vec3{1, 0, 0}},  // +X
		{0, 4, 7, 3, Vec3{-1, 0, 0}}, // -X
		{7, 6, 2, 3, Vec3{0, 1, 0}},  // +Y
		{0, 1, 5, 4, Vec3{0, -1, 0}}, // -Y
	}
	for _, f := range faces {
		base := int32(len(m.Corners))
		m.Corners = append(m.Corners,
			Corner{Pos: f.a, Normal: f.n, UV: Vec2{0, 0}},
			Corner{Pos: f.b, Normal: f.n, UV: Vec2{1, 0}},
			Corner{Pos: f.c, Normal: f.n, UV: Vec2{1, 1}},
			Corner{Pos: f.d, Normal: f.n, UV: Vec2{0, 1}},
		)
		m.Tris = append(m.Tris, Tri{base, base + 1, base + 2}, Tri{base, base + 2, base + 3})
		m.Shell = append(m.Shell, 0, 0)
	}
	return m
}

func TestAnalyzeManufacturabilityWatertightCube(t *testing.T) {
	cube := makeUnitCube()
	rep := AnalyzeManufacturability(cube)
	if !rep.Watertight {
		t.Fatalf("expected watertight cube, got boundary=%d non_manifold=%d", rep.BoundaryEdges, rep.NonManifoldEdges)
	}
	if rep.HasErrors() || rep.HasWarnings() {
		t.Fatalf("expected clean cube, got %+v", rep)
	}
	if math.Abs(rep.SurfaceAreaM2-6.0) > 1e-9 {
		t.Fatalf("area = %v, want 6.0", rep.SurfaceAreaM2)
	}
	if math.Abs(rep.SignedVolumeM3-1.0) > 1e-9 {
		t.Fatalf("volume = %v, want 1.0", rep.SignedVolumeM3)
	}
	rep2 := AnalyzeManufacturability(cube)
	if rep != rep2 {
		t.Fatalf("nondeterministic report: %+v vs %+v", rep, rep2)
	}
}

func TestAnalyzeManufacturabilityOpenMesh(t *testing.T) {
	cube := makeUnitCube()
	cube.Tris = cube.Tris[:len(cube.Tris)-2]
	cube.Shell = cube.Shell[:len(cube.Shell)-2]
	rep := AnalyzeManufacturability(cube)
	if rep.Watertight {
		t.Fatalf("expected non-watertight open cube")
	}
	if rep.BoundaryEdges != 4 {
		t.Fatalf("boundary edges = %d, want 4", rep.BoundaryEdges)
	}
	if !rep.HasWarnings() {
		t.Fatalf("expected warnings on open cube")
	}
}

// TestAnalyzeManufacturabilityP04Pathologies verifies P0.4:
// same-winding duplicate faces, bow-tie pinch vertex, reversed shell, and
// within-shell self-intersection each produce their distinct diagnostic and
// fail Watertight / ValidSolid.
func TestAnalyzeManufacturabilityP04Pathologies(t *testing.T) {
	// 1. Two identical same-winding triangles (previously fooled undirected counting!).
	dup := &Mesh{
		Positions: []Vec3{{0, 0, 0}, {1, 0, 0}, {0, 1, 0}},
		Corners: []Corner{
			{Pos: 0, Normal: Vec3{0, 0, 1}},
			{Pos: 1, Normal: Vec3{0, 0, 1}},
			{Pos: 2, Normal: Vec3{0, 0, 1}},
		},
		Tris:  []Tri{{0, 1, 2}, {0, 1, 2}},
		Shell: []int32{0, 0},
	}
	rDup := AnalyzeManufacturability(dup)
	if rDup.EdgeClosed || rDup.Watertight || rDup.NonManifoldOrientationEdge != 3 {
		t.Fatalf("same-winding duplicate faces must fail orientation check: %+v", rDup)
	}

	// 2. Bow-tie pinch vertex: two unit cubes kissing solely at corner (1,1,1).
	c1 := makeUnitCube()
	c2 := makeUnitCube().Translate(Vec3{1, 1, 1})
	bow := Merge(c1, c2)
	rBow := AnalyzeManufacturability(bow)
	if rBow.Watertight || rBow.NonManifoldVertices != 1 {
		t.Fatalf("bow-tie vertex must be detected (NonManifoldVertices=1, Watertight=false): %+v", rBow)
	}

	// 3. Reversed shell (unit cube with every triangle winding flipped).
	rev := makeUnitCube()
	for i := range rev.Tris {
		rev.Tris[i][1], rev.Tris[i][2] = rev.Tris[i][2], rev.Tris[i][1]
	}
	rRev := AnalyzeManufacturability(rev)
	if rRev.Watertight || rRev.ReversedShells != 1 || rRev.SignedVolumeM3 >= 0 {
		t.Fatalf("reversed shell must be detected: %+v", rRev)
	}

	// 4. Within-shell self-intersection: pull one face of a closed cube through its opposite face.
	selfInt := makeUnitCube()
	// Move top face (+Y at y=1, vertices 2,3,6,7) down to y=-0.5 so side quads cross bottom face y=0!
	// Even cleaner: push vertices 6 and 7 across the bottom face to y=-0.5 while keeping 2,3 at y=1.
	selfInt.Positions[6][1] = -0.5
	selfInt.Positions[7][1] = -0.5
	rSelf := AnalyzeManufacturability(selfInt)
	if rSelf.ValidSolid || rSelf.SelfIntersectingPairs == 0 {
		t.Fatalf("self-intersecting shell must fail ValidSolid with SelfIntersectingPairs > 0: %+v", rSelf)
	}

	// 5. Coplanar folded-back 2-shared-vertex overlap (sharing edge (0,0,0)-(1,0,0) on z=0
	//    with both opposite vertices on the +Y side of the shared edge).
	fold := &Mesh{
		Positions: []Vec3{{0, 0, 0}, {1, 0, 0}, {0.5, 1, 0}, {0.5, 0.5, 0}},
		Corners: []Corner{
			{Pos: 0}, {Pos: 1}, {Pos: 2},
			{Pos: 0}, {Pos: 1}, {Pos: 3},
		},
		Tris:  []Tri{{0, 1, 2}, {3, 4, 5}},
		Shell: []int32{0, 0},
	}
	rFold := AnalyzeManufacturability(fold)
	if rFold.SelfIntersectingPairs == 0 {
		t.Fatalf("folded-back coplanar 2-shared-vertex overlap must be detected: %+v", rFold)
	}
}
