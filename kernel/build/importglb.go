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

	// Build node parent pointers deterministically.
	nNodes := len(doc.Nodes)
	parent := make([]int, nNodes)
	for i := range parent {
		parent[i] = -1
	}
	for i, nd := range doc.Nodes {
		for _, ch := range nd.Children {
			if ch >= 0 && ch < nNodes && parent[ch] < 0 && ch != i {
				parent[ch] = i
			}
		}
	}
	world := make([]mesh.Affine, nNodes)
	done := make([]bool, nNodes)
	var getW func(i, d int) mesh.Affine
	getW = func(i, d int) mesh.Affine {
		if done[i] {
			return world[i]
		}
		loc := gltfNodeAffine(&doc.Nodes[i])
		w := loc
		if p := parent[i]; p >= 0 && d < nNodes {
			w = loc.Then(getW(p, d+1))
		}
		world[i] = w
		done[i] = true
		return w
	}
	for i := 0; i < nNodes; i++ {
		getW(i, 0)
	}

	out := &mesh.Mesh{}
	var shellID int32

	appendPrim := func(pr gltf.Primitive, w mesh.Affine) {
		nv := len(pr.Positions) / 3
		if nv == 0 {
			return
		}
		nm, ok := w.M.InverseTranspose()
		if !ok {
			nm = w.M
		}
		flip := w.M.Det() < 0
		posBase := int32(len(out.Positions))
		corBase := int32(len(out.Corners))

		for v := 0; v < nv; v++ {
			rawP := mesh.Vec3{float64(pr.Positions[3*v]), float64(pr.Positions[3*v+1]), float64(pr.Positions[3*v+2])}
			wp := mesh.Add(w.M.MulVec(rawP), w.T)
			out.Positions = append(out.Positions, wp)

			nrm := mesh.Vec3{0, 1, 0}
			if 3*v+2 < len(pr.Normals) {
				rn := mesh.Vec3{float64(pr.Normals[3*v]), float64(pr.Normals[3*v+1]), float64(pr.Normals[3*v+2])}
				tn := nm.MulVec(rn)
				l := det.Sqrt(float64(tn[0]*tn[0]) + float64(tn[1]*tn[1]) + float64(tn[2]*tn[2]))
				if l > 1e-14 {
					nrm = mesh.Vec3{tn[0] / l, tn[1] / l, tn[2] / l}
				}
			}
			uv := mesh.Vec2{}
			if 2*v+1 < len(pr.UV0) {
				uv = mesh.Vec2{float64(pr.UV0[2*v]), float64(pr.UV0[2*v+1])}
			}
			out.Corners = append(out.Corners, mesh.Corner{Pos: posBase + int32(v), Normal: nrm, UV: uv})
		}

		addTri := func(a, b, c int) {
			if a < 0 || a >= nv || b < 0 || b >= nv || c < 0 || c >= nv {
				return
			}
			if flip {
				b, c = c, b
			}
			out.Tris = append(out.Tris, mesh.Tri{corBase + int32(a), corBase + int32(b), corBase + int32(c)})
			out.Shell = append(out.Shell, shellID)
		}
		if len(pr.Indices) > 0 {
			for k := 0; k+2 < len(pr.Indices); k += 3 {
				addTri(int(pr.Indices[k]), int(pr.Indices[k+1]), int(pr.Indices[k+2]))
			}
		} else {
			for k := 0; k+2 < nv; k += 3 {
				addTri(k, k+1, k+2)
			}
		}
		shellID++
	}

	if nNodes > 0 {
		for i, nd := range doc.Nodes {
			if nd.Mesh == nil || *nd.Mesh < 0 || *nd.Mesh >= len(doc.Meshes) {
				continue
			}
			for _, pr := range doc.Meshes[*nd.Mesh].Primitives {
				appendPrim(pr, world[i])
			}
		}
	} else {
		for _, m := range doc.Meshes {
			for _, pr := range m.Primitives {
				appendPrim(pr, mesh.IdentityAffine)
			}
		}
	}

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
