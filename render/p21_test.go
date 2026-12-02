package render

import (
	"math"
	"testing"

	"m31labs.dev/greenware/gltf"
)

func TestP21AlphaMaskBlendCreaseSSAAAndBuffers(t *testing.T) {
	// Scene with:
	// - Node 0: opaque blue quad at z = 0
	// - Node 1: transparent red quad in front at z = 0.2 (ALPHA_BLEND, alpha=0.5)
	// - Node 2: fully masked-out quad in front at z = 0.4 (ALPHA_MASK, alpha=0.1 < cutoff 0.5)
	m0, m1, m2 := 0, 1, 2
	doc := &gltf.Document{
		Scene: &m0,
		Scenes: []gltf.Scene{{Nodes: []int{0, 1, 2}}},
		Materials: []gltf.Material{
			{BaseColor: [4]float32{0.1, 0.2, 0.9, 1.0}, Roughness: 0.6, DoubleSided: true},
			{BaseColor: [4]float32{0.9, 0.1, 0.1, 0.5}, Roughness: 0.5, AlphaMode: gltf.AlphaBlend, DoubleSided: true},
			{BaseColor: [4]float32{0.1, 0.9, 0.1, 0.1}, Roughness: 0.5, AlphaMode: gltf.AlphaMask, AlphaCutoff: 0.5, DoubleSided: true},
		},
		Meshes: []gltf.Mesh{
			{Primitives: []gltf.Primitive{{
				Material:  &m0,
				Positions: []float32{-1, -1, 0, 1, -1, 0, 1, 1, 0, -1, 1, 0},
				Normals:   []float32{0, 0, 1, 0, 0, 1, 0, 0, 1, 0, 0, 1},
				Indices:   []uint32{0, 1, 2, 0, 2, 3},
			}}},
			{Primitives: []gltf.Primitive{{
				Material:  &m1,
				Positions: []float32{-0.5, -0.5, 0.2, 0.5, -0.5, 0.2, 0.5, 0.5, 0.2, -0.5, 0.5, 0.2},
				Normals:   []float32{0, 0, 1, 0, 0, 1, 0, 0, 1, 0, 0, 1},
				Indices:   []uint32{0, 1, 2, 0, 2, 3},
			}}},
			{Primitives: []gltf.Primitive{{
				Material:  &m2,
				Positions: []float32{-0.8, -0.8, 0.4, 0.8, -0.8, 0.4, 0.8, 0.8, 0.4, -0.8, 0.8, 0.4},
				Normals:   []float32{0, 0, 1, 0, 0, 1, 0, 0, 1, 0, 0, 1},
				Indices:   []uint32{0, 1, 2, 0, 2, 3},
			}}},
		},
		Nodes: []gltf.Node{
			{Name: "opaque_blue", Mesh: &m0},
			{Name: "blend_red", Mesh: &m1},
			{Name: "masked_invisible", Mesh: &m2},
		},
	}

	// 1. Alpha-masked quad with alpha < cutoff MUST NOT write depth, object ID, or silhouette!
	res, err := RenderDocument(doc, Options{Width: 64, Height: 64, View: ViewFront, Mode: ModeShaded})
	if err != nil {
		t.Fatal(err)
	}
	centerIdx := 32*64 + 32
	if len(res.ObjectIDs) != 64*64 || res.ObjectIDs[centerIdx] != 0 {
		t.Fatalf("expected opaque node 0 behind transparent+masked quads at center, got nodeID=%d", res.ObjectIDs[centerIdx])
	}
	if len(res.DepthBuffer) != 64*64 || math.IsInf(res.DepthBuffer[centerIdx], 1) {
		t.Fatalf("expected finite metric depth at center")
	}
	// Center pixel must show blended red+blue (both R and B non-trivial), NEVER green from masked_invisible!
	off := 4 * centerIdx
	r8, g8, b8 := res.Image.Pix[off], res.Image.Pix[off+1], res.Image.Pix[off+2]
	if r8 < 40 || b8 < 40 || g8 > r8 {
		t.Fatalf("expected linear red-over-blue blend at center, got RGB=(%d,%d,%d)", r8, g8, b8)
	}

	// 2. Verify ModeCrease, ModeObjectID, and deterministic 2x2 SSAA all render cleanly & repeatably.
	rCrease, err := RenderDocument(doc, Options{Width: 64, Height: 64, View: ViewThreeQuarter, Mode: ModeCrease, SSAA: true})
	if err != nil {
		t.Fatalf("ModeCrease SSAA failed: %v", err)
	}
	rCrease2, err := RenderDocument(doc, Options{Width: 64, Height: 64, View: ViewThreeQuarter, Mode: ModeCrease, SSAA: true})
	if err != nil || rCrease.SHA256 != rCrease2.SHA256 {
		t.Fatalf("ModeCrease SSAA not deterministic: %s vs %s", rCrease.SHA256, rCrease2.SHA256)
	}
	rID, err := RenderDocument(doc, Options{Width: 64, Height: 64, View: ViewFront, Mode: ModeObjectID})
	if err != nil || rID.CoveredPixels == 0 {
		t.Fatalf("ModeObjectID failed: err=%v covered=%d", err, rID.CoveredPixels)
	}
}
