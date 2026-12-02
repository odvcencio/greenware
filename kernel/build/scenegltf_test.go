package build

import (
	"math"
	"testing"

	"m31labs.dev/greenware/gltf"
	"m31labs.dev/greenware/kernel/mesh"
)

// TestExtractGLBSceneTwoSceneTransformsAndReflection verifies P0.3:
// active-scene selection (ignoring inactive scenes), repeated mesh instancing,
// rotated + nonuniformly scaled parent hierarchy, reflected scale winding
// reversal, and preservation of zero-Y source normals.
func TestExtractGLBSceneTwoSceneTransformsAndReflection(t *testing.T) {
	// Single right-handed triangle in XY plane (z=0) with source normal (1, 0, 0)
	// (legitimate zero Y component!).
	triMesh := gltf.Mesh{
		Name: "tri",
		Primitives: []gltf.Primitive{{
			Positions: []float32{
				1, 0, 0,
				2, 0, 0,
				1, 1, 0,
			},
			Normals: []float32{
				1, 0, 0,
				1, 0, 0,
				1, 0, 0,
			},
			Indices: []uint32{0, 1, 2},
		}},
	}
	rotZ90 := [4]float32{0, 0, float32(math.Sqrt2 / 2), float32(math.Sqrt2 / 2)}
	scaleNonUnif := [3]float32{2, 1, 1}
	scaleReflect := [3]float32{-1, 1, 1}
	transChild := [3]float32{1, 0, 0}
	transInactive := [3]float32{99, 99, 99}

	doc := &gltf.Document{
		Scene: gltf.Int(0),
		Scenes: []gltf.Scene{
			{Name: "active", Nodes: []int{0, 2}},
			{Name: "inactive", Nodes: []int{3}},
		},
		Nodes: []gltf.Node{
			// 0: rotated 90deg around Z, scaled (2,1,1) -> maps child pos (2,0,0) -> (0,4,0),
			//    maps normal (1,0,0) -> inverse-transpose -> (0,1,0)!
			{Name: "parent_rot_scale", Rotation: &rotZ90, Scale: &scaleNonUnif, Children: []int{1}},
			// 1: child translated +1 in X, referencing mesh 0
			{Name: "child_inst", Translation: &transChild, Mesh: gltf.Int(0)},
			// 2: reflected second instance of mesh 0 (scale X = -1)
			{Name: "reflected_inst", Scale: &scaleReflect, Mesh: gltf.Int(0)},
			// 3: node in inactive scene 1 (MUST NOT be extracted!)
			{Name: "inactive_node", Translation: &transInactive, Mesh: gltf.Int(0)},
		},
		Meshes: []gltf.Mesh{triMesh},
	}

	glb, err := gltf.Encode(doc)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	dec, err := gltf.Decode(glb)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	sc, err := ExtractGLBScene(dec, SceneExtractOptions{})
	if err != nil {
		t.Fatalf("ExtractGLBScene: %v", err)
	}
	if len(sc.Instances) != 2 {
		t.Fatalf("want 2 active instances (ignoring inactive scene), got %d", len(sc.Instances))
	}
	if len(sc.Mesh.Tris) != 2 {
		t.Fatalf("want 2 active triangles, got %d", len(sc.Mesh.Tris))
	}

	// Verify instance 0 (rotated + nonuniformly scaled parent + translated child):
	// raw vertex 0 is (1,0,0) + child (1,0,0) = (2,0,0) -> scale(2,1,1) = (4,0,0) -> rotZ(90) = (0,4,0).
	inst0 := sc.Instances[0]
	if inst0.Reflected {
		t.Fatalf("instance 0 should not be reflected")
	}
	p0 := sc.Mesh.Positions[inst0.VertStart]
	if math.Abs(p0[0]-0) > 1e-4 || math.Abs(p0[1]-4) > 1e-4 || math.Abs(p0[2]-0) > 1e-4 {
		t.Fatalf("instance 0 vertex 0 = %v, want (0, 4, 0)", p0)
	}
	n0 := sc.Mesh.Corners[sc.Mesh.Tris[0][0]].Normal
	if math.Abs(n0[0]-0) > 1e-4 || math.Abs(n0[1]-1) > 1e-4 || math.Abs(n0[2]-0) > 1e-4 {
		t.Fatalf("instance 0 normal 0 = %v, want (0, 1, 0)", n0)
	}

	// Verify instance 1 (reflected scale X = -1):
	// raw normal (1, 0, 0) -> reflected (-1, 0, 0) with Y strictly 0 (not corrupted to 1!),
	// and winding swapped so geometric face normal points +Z instead of -Z!
	inst1 := sc.Instances[1]
	if !inst1.Reflected {
		t.Fatalf("instance 1 should be marked Reflected")
	}
	n1 := sc.Mesh.Corners[sc.Mesh.Tris[1][0]].Normal
	if math.Abs(n1[0]-(-1)) > 1e-4 || math.Abs(n1[1]) > 1e-4 || math.Abs(n1[2]) > 1e-4 {
		t.Fatalf("instance 1 zero-Y normal = %v, want (-1, 0, 0)", n1)
	}
	t1 := sc.Mesh.Tris[1]
	va := sc.Mesh.Positions[sc.Mesh.Corners[t1[0]].Pos]
	vb := sc.Mesh.Positions[sc.Mesh.Corners[t1[1]].Pos]
	vc := sc.Mesh.Positions[sc.Mesh.Corners[t1[2]].Pos]
	gn := mesh.Cross(mesh.Sub(vb, va), mesh.Sub(vc, va))
	if gn[2] <= 0 {
		t.Fatalf("reflected triangle winding was not reversed: geometric normal = %v (want +Z)", gn)
	}

	// Inactive node at (99,99,99) must not pollute bounds!
	if sc.BoundsMax[0] > 10 || sc.BoundsMax[1] > 10 {
		t.Fatalf("inactive scene leaked into active bounds: max=%v", sc.BoundsMax)
	}
}
