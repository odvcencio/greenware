package build

import (
	"errors"
	"fmt"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/gltf"
	"m31labs.dev/greenware/kernel/mesh"
)

// ImportGLBOptions configures how an external pinned GLB is imported into a
// Greenware deterministic float64 *mesh.Mesh.
type ImportGLBOptions struct {
	Centre          mesh.Vec3
	Scale           float64 // uniform scale factor (0 means 1)
	NormalizeHeight float64 // if > 0, uniformly scales imported mesh so its Y extent equals NormalizeHeight
	CenterOrigin    bool    // if true, recenters bounding box bottom-center at (0,0,0) before Centre
}

// ImportGLB decodes a glTF binary (GLB) and flattens its visible scene mesh
// primitives (applying full node TRS/matrix hierarchy deterministically) into a
// single float64 *mesh.Mesh compatible with Greenware transforms, sockets,
// materials, booleans, subdivision, and acceptance tests.
func ImportGLB(data []byte, opts ImportGLBOptions) (*mesh.Mesh, error) {
	doc, err := gltf.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("build: import glb: %w", err)
	}
	if len(doc.Meshes) == 0 {
		return nil, errors.New("build: imported glb contains no meshes")
	}

	extracted, err := ExtractGLBScene(doc, SceneExtractOptions{})
	if err != nil {
		return nil, fmt.Errorf("build: import glb: %w", err)
	}
	out := extracted.Mesh
	if len(out.Tris) == 0 {
		return nil, errors.New("build: imported glb contained no triangles")
	}

	// Optional normalization & recentering.
	scale := opts.Scale
	if scale == 0 {
		scale = 1
	}
	if opts.NormalizeHeight > 0 {
		if lo, hi, ok := out.Bounds(); ok {
			h := hi[1] - lo[1]
			if h > 1e-9 {
				scale = float64(scale * (opts.NormalizeHeight / h))
			}
		}
	}
	if opts.CenterOrigin {
		if lo, hi, ok := out.Bounds(); ok {
			cx := (lo[0] + hi[0]) / 2.0
			cz := (lo[2] + hi[2]) / 2.0
			out = out.Translate(mesh.Vec3{-cx, -lo[1], -cz})
		}
	}
	if scale != 1 {
		out = out.Scaled(mesh.Vec3{scale, scale, scale})
	}
	if opts.Centre != (mesh.Vec3{}) {
		out = out.Translate(opts.Centre)
	}
	return out, nil
}

func gltfNodeAffine(nd *gltf.Node) mesh.Affine {
	t := mesh.Vec3{}
	if nd.Translation != nil {
		t = mesh.Vec3{float64(nd.Translation[0]), float64(nd.Translation[1]), float64(nd.Translation[2])}
	}
	s := mesh.Vec3{1, 1, 1}
	if nd.Scale != nil {
		s = mesh.Vec3{float64(nd.Scale[0]), float64(nd.Scale[1]), float64(nd.Scale[2])}
	}
	r := mesh.Identity3
	if nd.Rotation != nil {
		q := *nd.Rotation
		x, y, z, w := float64(q[0]), float64(q[1]), float64(q[2]), float64(q[3])
		ql := det.Sqrt(float64(x*x) + float64(y*y) + float64(z*z) + float64(w*w))
		if ql > 1e-14 {
			x, y, z, w = x/ql, y/ql, z/ql, w/ql
		}
		xx, yy, zz := float64(x*x), float64(y*y), float64(z*z)
		xy, xz, yz := float64(x*y), float64(x*z), float64(y*z)
		wx, wy, wz := float64(w*x), float64(w*y), float64(w*z)
		r = mesh.Mat3{
			{1 - float64(2*(yy+zz)), float64(2 * (xy - wz)), float64(2 * (xz + wy))},
			{float64(2 * (xy + wz)), 1 - float64(2*(xx+zz)), float64(2 * (yz - wx))},
			{float64(2 * (xz - wy)), float64(2 * (yz + wx)), 1 - float64(2*(xx+yy))},
		}
	}
	return mesh.Affine{
		M: r.Mul(mesh.Mat3{{s[0], 0, 0}, {0, s[1], 0}, {0, 0, s[2]}}),
		T: t,
	}
}
