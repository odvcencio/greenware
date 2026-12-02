package render

import (
	"bytes"
	"image/color"
	"image/png"
	"testing"

	"m31labs.dev/greenware/author"
	"m31labs.dev/greenware/kernel/build"
	"m31labs.dev/greenware/kernel/mesh"
)

func sampleBoxGLB(t *testing.T, sx, sy, sz float64, c color.NRGBA) []byte {
	t.Helper()
	b, err := build.Box(build.BoxParams{Size: mesh.Vec3{sx, sy, sz}})
	if err != nil {
		t.Fatal(err)
	}
	glb, err := author.BuildWithSockets(author.Asset{
		Name: "box",
		Parts: []author.Part{{
			Name:        "body",
			Mesh:        b,
			Material:    "paint",
			Translation: mesh.Vec3{0, sy / 2, 0},
		}},
		Materials: []author.Material{{
			Name:      "paint",
			Base:      c,
			Metallic:  0.2,
			Roughness: 0.45,
		}},
	}, []author.Socket{{
		Name:        "top",
		Kind:        "anchor",
		Parent:      "body",
		Translation: mesh.Vec3{0, sy / 2, 0},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return glb
}

func TestRenderAllModesAndViewsDeterministic(t *testing.T) {
	glb := sampleBoxGLB(t, 1.0, 0.6, 0.8, color.NRGBA{R: 220, G: 130, B: 45, A: 255})
	modes := []Mode{ModeShaded, ModeNormal, ModeDepth, ModeWireframe, ModeSilhouette}
	views := []View{ViewThreeQuarter, ViewFront, ViewRight, ViewTop, ViewSheet}

	for _, m := range modes {
		for _, v := range views {
			opts := Options{Width: 160, Height: 120, View: v, Mode: m, ShowSockets: true}
			r1, err := RenderGLB(glb, opts)
			if err != nil {
				t.Fatalf("mode=%s view=%s: %v", m, v, err)
			}
			r2, err := RenderGLB(glb, opts)
			if err != nil {
				t.Fatalf("second run mode=%s view=%s: %v", m, v, err)
			}
			if r1.SHA256 != r2.SHA256 || !bytes.Equal(r1.PNG, r2.PNG) {
				t.Fatalf("mode=%s view=%s not deterministic: %s vs %s", m, v, r1.SHA256, r2.SHA256)
			}
			if r1.CoveredPixels == 0 {
				t.Fatalf("mode=%s view=%s rendered blank image", m, v)
			}
			cfg, err := png.DecodeConfig(bytes.NewReader(r1.PNG))
			if err != nil {
				t.Fatalf("mode=%s view=%s invalid PNG: %v", m, v, err)
			}
			if cfg.Width != 160 || cfg.Height != 120 {
				t.Fatalf("mode=%s view=%s got %dx%d", m, v, cfg.Width, cfg.Height)
			}
		}
	}
}

func TestDiffImagesDetectsGeometryChange(t *testing.T) {
	glbA := sampleBoxGLB(t, 1.0, 0.5, 0.5, color.NRGBA{R: 200, G: 180, B: 60, A: 255})
	glbB := sampleBoxGLB(t, 1.0, 1.2, 0.5, color.NRGBA{R: 200, G: 180, B: 60, A: 255})
	lo := mesh.Vec3{-0.6, 0, -0.4}
	hi := mesh.Vec3{0.6, 1.3, 0.4}
	opts := Options{Width: 160, Height: 160, View: ViewFront, Mode: ModeShaded, FrameMin: &lo, FrameMax: &hi}
	rA, err := RenderGLB(glbA, opts)
	if err != nil {
		t.Fatal(err)
	}
	rB, err := RenderGLB(glbB, opts)
	if err != nil {
		t.Fatal(err)
	}
	same, err := DiffImages(rA.Image, rA.Image, 2, true)
	if err != nil {
		t.Fatal(err)
	}
	if same.ChangedPixels != 0 {
		t.Fatalf("identical image diff had %d changed pixels", same.ChangedPixels)
	}
	diff, err := DiffImages(rA.Image, rB.Image, 2, true)
	if err != nil {
		t.Fatal(err)
	}
	if diff.ChangedPixels == 0 || diff.ChangedFraction <= 0.01 {
		t.Fatalf("expected visible diff, got %d pixels (%.4f)", diff.ChangedPixels, diff.ChangedFraction)
	}
	if diff.Width != 3*160+4 {
		t.Fatalf("side-by-side width = %d, want %d", diff.Width, 3*160+4)
	}
}
