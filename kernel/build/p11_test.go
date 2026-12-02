package build_test

import (
	"math"
	"testing"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/kernel/build"
	"m31labs.dev/greenware/kernel/geom"
	"m31labs.dev/greenware/kernel/mesh"
)

func TestP11BSPCoplanarDisjointTangent(t *testing.T) {
	boxA, err := build.Box(build.BoxParams{Size: mesh.Vec3{1, 1, 1}})
	if err != nil {
		t.Fatal(err)
	}
	// 1. Overlapping coplanar union (shared top/bottom/front/back planes).
	boxOverlap, err := build.Box(build.BoxParams{Centre: mesh.Vec3{0.5, 0, 0}, Size: mesh.Vec3{1, 1, 1}})
	if err != nil {
		t.Fatal(err)
	}
	uOverlap, err := build.Boolean(build.BoolUnion, boxA, boxOverlap, build.BooleanOptions{Resolution: 0})
	if err != nil {
		t.Fatalf("overlapping coplanar union failed: %v", err)
	}
	rep := mesh.AnalyzeManufacturability(uOverlap)
	if !rep.Watertight || !rep.ValidSolid {
		t.Fatalf("overlapping coplanar union not valid solid: %+v", rep)
	}
	if math.Abs(rep.SignedVolumeM3-1.5) > 1e-4 {
		t.Fatalf("overlapping coplanar union volume = %.6f, want 1.5", rep.SignedVolumeM3)
	}

	// 2. Flush side-by-side coplanar union (sharing face x = 0.5).
	boxFlush, err := build.Box(build.BoxParams{Centre: mesh.Vec3{1.0, 0, 0}, Size: mesh.Vec3{1, 1, 1}})
	if err != nil {
		t.Fatal(err)
	}
	uFlush, err := build.Boolean(build.BoolUnion, boxA, boxFlush, build.BooleanOptions{Resolution: 0})
	if err != nil {
		t.Fatalf("flush coplanar union failed: %v", err)
	}
	repFlush := mesh.AnalyzeManufacturability(uFlush)
	if !repFlush.Watertight || !repFlush.ValidSolid {
		t.Fatalf("flush coplanar union not valid solid: %+v", repFlush)
	}
	if math.Abs(repFlush.SignedVolumeM3-2.0) > 1e-4 {
		t.Fatalf("flush coplanar union volume = %.6f, want 2.0", repFlush.SignedVolumeM3)
	}

	// 3. Disjoint intersection returns error cleanly.
	boxFar, err := build.Box(build.BoxParams{Centre: mesh.Vec3{5, 0, 0}, Size: mesh.Vec3{1, 1, 1}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := build.Boolean(build.BoolIntersect, boxA, boxFar, build.BooleanOptions{Resolution: 0}); err == nil {
		t.Fatal("expected disjoint BSP intersection to return error")
	}

	// 4. Tangent (face-touching) intersection returns error rather than open sheet.
	if m, err := build.Boolean(build.BoolIntersect, boxA, boxFlush, build.BooleanOptions{Resolution: 0}); err == nil {
		t.Fatalf("expected tangent BSP intersection to error, got %d tris", len(m.Tris))
	}
}

func TestP11VolumetricMultiAndBVHParity(t *testing.T) {
	a, _ := build.Box(build.BoxParams{Size: mesh.Vec3{1, 1, 1}})
	b, _ := build.Box(build.BoxParams{Centre: mesh.Vec3{0.4, 0, 0}, Size: mesh.Vec3{0.6, 0.6, 0.6}})
	c, _ := build.Box(build.BoxParams{Centre: mesh.Vec3{-0.4, 0, 0}, Size: mesh.Vec3{0.6, 0.6, 0.6}})

	// Verify BVH.PointInside directly on interior, exterior, and box face/edge rays.
	tris := make([]geom.Tri, len(a.Tris))
	for i := range a.Tris {
		p0, p1, p2 := a.TriPositions(i)
		tris[i] = geom.Tri{p0, p1, p2}
	}
	bvh := geom.NewBVH(tris)
	if !bvh.PointInside(mesh.Vec3{0, 0, 0}) {
		t.Fatal("origin must be inside unit box")
	}
	if bvh.PointInside(mesh.Vec3{0.6, 0, 0}) {
		t.Fatal("(0.6,0,0) must be outside unit box")
	}

	out, err := build.BooleanVolumetricMulti(build.BoolSubtract, []*mesh.Mesh{a, b, c}, 24)
	if err != nil {
		t.Fatalf("BooleanVolumetricMulti failed: %v", err)
	}
	rep := mesh.AnalyzeManufacturability(out)
	if !rep.Watertight {
		t.Fatalf("multi-operand volumetric subtract not watertight: %+v", rep)
	}
}

func TestP11SDFQEFSharpSlotNestedTransformAndValidation(t *testing.T) {
	// Sharp box with a sharp rectangular slot cut out via QEF Dual Contouring.
	root := build.SDFNode{
		Kind: build.SDFSubtract,
		Children: []build.SDFNode{
			{Kind: build.SDFBox, Size: mesh.Vec3{1.0, 1.0, 1.0}},
			{Kind: build.SDFBox, Centre: mesh.Vec3{0, 0.25, 0}, Size: mesh.Vec3{0.4, 0.6, 1.2}},
		},
	}
	m, err := build.BuildSDF(build.SDFParams{Root: root, Resolution: 28})
	if err != nil {
		t.Fatalf("BuildSDF QEF slot failed: %v", err)
	}
	rep := mesh.AnalyzeManufacturability(m)
	if !rep.Watertight {
		t.Fatalf("QEF SDF slot not watertight: %+v", rep)
	}
	// Exact analytical volume = 1.0 - (0.4 * 0.55 * 1.0) = 0.78 (slot bottom at y = -0.05, top at y = 0.5).
	if math.Abs(rep.SignedVolumeM3-0.78) > 0.025 {
		t.Fatalf("QEF SDF slot volume = %.4f, want ~0.78 (sharp edge fidelity check)", rep.SignedVolumeM3)
	}
	// Verify sharp outer corners reach close to +/-0.5 (QEF preserves corners vs rounded Surface Nets).
	lo, hi, ok := m.Bounds()
	if !ok {
		t.Fatal("empty bounds")
	}
	if hi[0] < 0.485 || lo[0] > -0.485 || hi[1] < 0.485 {
		t.Fatalf("QEF failed to preserve sharp outer box bounds: lo=%v hi=%v", lo, hi)
	}

	// Nested combinator Centre must translate its children.
	shifted := build.SDFNode{
		Kind:   build.SDFUnion,
		Centre: mesh.Vec3{2.0, 0, 0},
		Children: []build.SDFNode{
			{Kind: build.SDFSphere, Radius: 0.25},
		},
	}
	ms, err := build.BuildSDF(build.SDFParams{Root: shifted, Resolution: 16})
	if err != nil {
		t.Fatalf("nested combinator Centre failed: %v", err)
	}
	slo, shi, _ := ms.Bounds()
	if slo[0] < 1.6 || shi[0] > 2.4 {
		t.Fatalf("nested combinator Centre dropped: bounds lo=%v hi=%v", slo, shi)
	}

	// Arity validation for shell / round.
	badShell := build.SDFNode{
		Kind:      build.SDFShell,
		Thickness: 0.05,
		Children: []build.SDFNode{
			{Kind: build.SDFSphere, Radius: 0.2},
			{Kind: build.SDFSphere, Radius: 0.1},
		},
	}
	if _, err := build.BuildSDF(build.SDFParams{Root: badShell, Resolution: 12}); err == nil {
		t.Fatal("expected SDFShell with 2 children to error")
	}

	// Short capsule validation.
	badCapsule := build.SDFNode{Kind: build.SDFCapsule, Radius: 0.5, Height: 0.5}
	if _, err := build.BuildSDF(build.SDFParams{Root: badCapsule, Resolution: 12}); err == nil {
		t.Fatal("expected SDFCapsule with Height < 2*Radius to error")
	}

	// Union with unbounded plane must report unbounded (error when explicit bounds omitted).
	unbounded := build.SDFNode{
		Kind: build.SDFUnion,
		Children: []build.SDFNode{
			{Kind: build.SDFSphere, Radius: 0.5},
			{Kind: build.SDFPlane, Normal: mesh.Vec3{0, 1, 0}},
		},
	}
	if _, _, ok := unbounded.EstimateBounds(); ok {
		t.Fatal("union with SDFPlane must be unbounded")
	}
	if _, err := build.BuildSDF(build.SDFParams{Root: unbounded, Resolution: 12}); err == nil {
		t.Fatal("expected BuildSDF on unbounded union without explicit bounds to error")
	}
}

func TestP11ExtrudeHolesMiterBevelAndTwist(t *testing.T) {
	// Concave U-profile with a square hole, mitered bevel, and caps.
	outer := [][2]float64{
		{-1.0, -1.0}, {1.0, -1.0}, {1.0, 1.0}, {0.4, 1.0},
		{0.4, 0.2}, {-0.4, 0.2}, {-0.4, 1.0}, {-1.0, 1.0},
	}
	hole := [][2]float64{
		{-0.6, -0.7}, {-0.2, -0.7}, {-0.2, -0.3}, {-0.6, -0.3},
	}
	m, err := build.Extrude(build.ExtrudeParams{
		Profile:  outer,
		Holes:    [][][2]float64{hole},
		Depth:    0.5,
		Bevel:    0.05,
		Caps:     true,
		Segments: 2,
	})
	if err != nil {
		t.Fatalf("Extrude U-profile with hole+bevel failed: %v", err)
	}
	rep := mesh.AnalyzeManufacturability(m)
	if !rep.Watertight || !rep.ValidSolid {
		t.Fatalf("Extrude U-profile with hole+bevel not valid solid: %+v", rep)
	}
	// Verify bevel inset on top cap is uniform (x=+0.4 inner notch wall moved OUT to +0.45,
	// outer walls at +/-1.0 moved IN to +/-0.95).
	var maxTopX float64
	for _, p := range m.Positions {
		if p[1] > 0.24 && p[0] > maxTopX {
			maxTopX = p[0]
		}
	}
	if math.Abs(maxTopX-0.95) > 1e-4 {
		t.Fatalf("bevel top cap max X = %.5f, want 0.95 (constant-distance miter offset)", maxTopX)
	}

	// Twisted extrude should remain closed with valid unit normals.
	mt, err := build.Extrude(build.ExtrudeParams{
		Profile:  [][2]float64{{-0.2, -0.2}, {0.2, -0.2}, {0.2, 0.2}, {-0.2, 0.2}},
		Depth:    1.0,
		Segments: 8,
		Twist:    math.Pi / 2,
		Caps:     true,
	})
	if err != nil {
		t.Fatalf("twisted extrude failed: %v", err)
	}
	for i, c := range mt.Corners {
		l := det.Sqrt(float64(c.Normal[0]*c.Normal[0]) + float64(c.Normal[1]*c.Normal[1]) + float64(c.Normal[2]*c.Normal[2]))
		if math.Abs(l-1.0) > 1e-4 {
			t.Fatalf("twisted extrude corner %d normal length %.5f != 1", i, l)
		}
	}
}

func TestP11NURBS1mmVerticalPatchAndKnotValidation(t *testing.T) {
	// 1mm x 1mm vertical patch in the XY plane (normal along +/-Z).
	pts := []build.NURBSPoint{
		{Pos: mesh.Vec3{0, 0, 0}, Weight: 1},
		{Pos: mesh.Vec3{0.001, 0, 0}, Weight: 1},
		{Pos: mesh.Vec3{0, 0.001, 0}, Weight: 1},
		{Pos: mesh.Vec3{0.001, 0.001, 0}, Weight: 1},
	}
	m, err := build.NURBSSurface(build.NURBSSurfaceParams{
		DegreeU: 1, DegreeV: 1,
		PointsU: 2, PointsV: 2,
		Points: pts,
		SegU:   4, SegV: 4,
	})
	if err != nil {
		t.Fatalf("1mm vertical NURBS failed: %v", err)
	}
	for i, c := range m.Corners {
		if math.Abs(math.Abs(c.Normal[2])-1.0) > 1e-5 {
			t.Fatalf("1mm vertical NURBS corner %d normal = %v, want (0,0,+/-1) via analytical derivatives", i, c.Normal)
		}
	}

	// Non-monotonic knots must be rejected.
	if _, err := build.NURBSSurface(build.NURBSSurfaceParams{
		DegreeU: 1, DegreeV: 1,
		PointsU: 2, PointsV: 2,
		Points: pts,
		KnotsU: []float64{0, 0.5, 0.2, 1},
		SegU:   4, SegV: 4,
	}); err == nil {
		t.Fatal("expected non-monotonic knot vector to error")
	}
}

func TestP11SubdivFourFaceEdgeAndUVSeam(t *testing.T) {
	// Non-manifold mesh with 4 triangles sharing edge (0,1): must not silently corrupt or panic.
	m := &mesh.Mesh{
		Positions: []mesh.Vec3{
			{0, 0, 0}, {1, 0, 0},
			{0.5, 1, 0}, {0.5, -1, 0}, {0.5, 0, 1}, {0.5, 0, -1},
		},
	}
	for i := range m.Positions {
		m.Corners = append(m.Corners, mesh.Corner{Pos: int32(i), Normal: mesh.Vec3{0, 1, 0}})
	}
	m.Tris = []mesh.Tri{{0, 1, 2}, {0, 1, 3}, {0, 1, 4}, {0, 1, 5}}
	m.Shell = []int32{0, 0, 0, 0}
	out, err := build.Subdivide(m, build.SubdivideOptions{Levels: 1})
	if err != nil {
		t.Fatalf("subdivide on 4-face edge errored unexpectedly: %v", err)
	}
	if len(out.Tris) == 0 {
		t.Fatal("subdivide on 4-face edge produced empty mesh")
	}

	// Two coplanar triangles with discontinuous UV seam across the shared diagonal
	// must NOT be merged into one quad.
	uvMesh := &mesh.Mesh{
		Positions: []mesh.Vec3{{0, 0, 0}, {1, 0, 0}, {1, 0, 1}, {0, 0, 1}},
		Corners: []mesh.Corner{
			{Pos: 0, Normal: mesh.Vec3{0, 1, 0}, UV: mesh.Vec2{0, 0}},
			{Pos: 1, Normal: mesh.Vec3{0, 1, 0}, UV: mesh.Vec2{0.2, 0}},
			{Pos: 2, Normal: mesh.Vec3{0, 1, 0}, UV: mesh.Vec2{0.2, 0.2}},
			// Second triangle uses a totally different UV chart across edge (0,2).
			{Pos: 0, Normal: mesh.Vec3{0, 1, 0}, UV: mesh.Vec2{0.8, 0.8}},
			{Pos: 2, Normal: mesh.Vec3{0, 1, 0}, UV: mesh.Vec2{1.0, 1.0}},
			{Pos: 3, Normal: mesh.Vec3{0, 1, 0}, UV: mesh.Vec2{0.8, 1.0}},
		},
		Tris:  []mesh.Tri{{0, 1, 2}, {3, 4, 5}},
		Shell: []int32{0, 0},
	}
	subUV, err := build.Subdivide(uvMesh, build.SubdivideOptions{Levels: 1})
	if err != nil {
		t.Fatalf("subdivide UV seam failed: %v", err)
	}
	// Unmerged two triangles subdivide into 2*3 = 6 quads = 12 tris (merged quad would be 4 quads = 8 tris).
	if len(subUV.Tris) != 12 {
		t.Fatalf("UV seam triangles merged into quad: got %d tris, want 12", len(subUV.Tris))
	}
}

func TestP11ConeApexNormalAndShiftedTorusArc(t *testing.T) {
	// Sharp cone apex must have per-sector sloped outward normals, not (0,1,0).
	cone, err := build.Cone(build.ConeParams{
		Radius: 0.5, TopRadius: 0, Height: 1.0, Segments: 8, Caps: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	apexNormals := 0
	for _, c := range cone.Corners {
		p := cone.Positions[c.Pos]
		if p[1] > 0.49 {
			apexNormals++
			radial := det.Sqrt(float64(c.Normal[0]*c.Normal[0]) + float64(c.Normal[2]*c.Normal[2]))
			if radial < 0.5 {
				t.Fatalf("sharp cone apex corner has vertical/flat normal %v, want sloped outward normal", c.Normal)
			}
		}
	}
	if apexNormals != 8 {
		t.Fatalf("expected 8 apex sector corners, got %d", apexNormals)
	}

	// Shifted torus arc: 90deg..180deg around +Y starts at +X (sin=1,cos=0) and sweeps to -Z (sin=0,cos=-1).
	tor, err := build.Torus(build.TorusParams{
		MajorRadius:   1.0,
		MinorRadius:   0.1,
		MajorSegments: 16,
		MinorSegments: 8,
		ArcStart:      math.Pi / 2,
		Arc:           math.Pi / 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	lo, hi, _ := tor.Bounds()
	// Quadrant [90deg, 180deg]: X in [-0.1, 1.1], Z in [-1.1, 0.1].
	if lo[0] < -0.15 || hi[0] < 1.0 || hi[2] > 0.15 || lo[2] > -1.0 {
		t.Fatalf("shifted torus arc 90..180deg has wrong bounds lo=%v hi=%v", lo, hi)
	}
}
