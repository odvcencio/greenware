package build

import (
	"encoding/json"
	"fmt"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/gltf"
	"m31labs.dev/greenware/kernel/mesh"
)

// SceneExtractOptions controls how a glTF 2.0 document's active scene graph
// is flattened into deterministic world-space geometry.
type SceneExtractOptions struct {
	// SceneIndex selects a specific scene in doc.Scenes. When nil, doc.Scene is
	// used (defaulting to scene 0 when doc.Scenes is nonempty).
	SceneIndex *int
	// IncludeHidden includes nodes marked visible:false or hidden:true in
	// extras when true. By default hidden branches are skipped.
	IncludeHidden bool
}

// SceneInstance records one active rendered mesh primitive occurrence in
// canonical scene traversal order.
type SceneInstance struct {
	NodeIndex        int
	NodeName         string
	NodePath         string // structural scene-graph occurrence path (e.g. "0/3/7")
	MeshIndex        int
	PrimIndex        int
	MaterialIndex    int // -1 when unassigned
	ShellID          int32
	World            mesh.Affine
	Reflected        bool
	HasSourceNormals bool
	TriStart         int // start triangle index in ExtractedScene.Mesh.Tris
	TriCount         int
	VertStart        int // start position index in ExtractedScene.Mesh.Positions
	VertCount        int
}

// ExtractedScene is the canonical pure-Go world-space geometry extracted from
// one active glTF scene, shared by import, fingerprinting, diffing, and Recall.
type ExtractedScene struct {
	SceneIndex int
	Mesh       *mesh.Mesh
	Instances  []SceneInstance
	Draws      int
	Vertices   int
	HasBounds  bool
	BoundsMin  mesh.Vec3
	BoundsMax  mesh.Vec3
}

// ExtractGLBScene flattens the active scene of doc into deterministic float64
// world-space geometry, respecting active-scene membership, hidden flags,
// repeated mesh instances, full TRS hierarchy composition, inverse-transpose
// source normals (synthesizing face normals only when source normals are
// absent), and reflected-scale triangle winding reversal.
func ExtractGLBScene(doc *gltf.Document, opts SceneExtractOptions) (*ExtractedScene, error) {
	if doc == nil {
		return nil, fmt.Errorf("build: nil gltf document")
	}
	res := &ExtractedScene{
		SceneIndex: -1,
		Mesh:       &mesh.Mesh{},
	}

	nNodes := len(doc.Nodes)
	var shellID int32

	updateBounds := func(p mesh.Vec3) {
		if !res.HasBounds {
			res.BoundsMin = p
			res.BoundsMax = p
			res.HasBounds = true
			return
		}
		for a := 0; a < 3; a++ {
			if p[a] < res.BoundsMin[a] {
				res.BoundsMin[a] = p[a]
			}
			if p[a] > res.BoundsMax[a] {
				res.BoundsMax[a] = p[a]
			}
		}
	}

	appendPrim := func(nodeIdx int, nodeName, nodePath string, meshIdx, primIdx int, pr gltf.Primitive, w mesh.Affine) {
		nv := len(pr.Positions) / 3
		if nv == 0 {
			return
		}
		nm, ok := w.M.InverseTranspose()
		if !ok {
			nm = w.M
		}
		flip := w.M.Det() < 0
		hasSourceNormals := len(pr.Normals) >= 3*nv

		posBase := int32(len(res.Mesh.Positions))
		corBase := int32(len(res.Mesh.Corners))
		triStart := len(res.Mesh.Tris)

		for v := 0; v < nv; v++ {
			rawP := mesh.Vec3{
				float64(pr.Positions[3*v]),
				float64(pr.Positions[3*v+1]),
				float64(pr.Positions[3*v+2]),
			}
			wp := mesh.Add(w.M.MulVec(rawP), w.T)
			res.Mesh.Positions = append(res.Mesh.Positions, wp)

			var nrm mesh.Vec3
			if hasSourceNormals {
				rn := mesh.Vec3{
					float64(pr.Normals[3*v]),
					float64(pr.Normals[3*v+1]),
					float64(pr.Normals[3*v+2]),
				}
				tn := nm.MulVec(rn)
				l := det.Sqrt(float64(tn[0]*tn[0]) + float64(tn[1]*tn[1]) + float64(tn[2]*tn[2]))
				if l > 1e-14 {
					nrm = mesh.Vec3{tn[0] / l, tn[1] / l, tn[2] / l}
				} else {
					nrm = mesh.Vec3{0, 1, 0}
				}
			}
			uv := mesh.Vec2{}
			if 2*v+1 < len(pr.UV0) {
				uv = mesh.Vec2{float64(pr.UV0[2*v]), float64(pr.UV0[2*v+1])}
			}
			res.Mesh.Corners = append(res.Mesh.Corners, mesh.Corner{
				Pos:    posBase + int32(v),
				Normal: nrm,
				UV:     uv,
			})
		}

		// Accumulate geometric face normals only when source normals were omitted.
		var accNormals []mesh.Vec3
		if !hasSourceNormals {
			accNormals = make([]mesh.Vec3, nv)
		}
		addTri := func(a, b, c int) {
			if a < 0 || a >= nv || b < 0 || b >= nv || c < 0 || c >= nv {
				return
			}
			if flip {
				b, c = c, b
			}
			res.Mesh.Tris = append(res.Mesh.Tris, mesh.Tri{
				corBase + int32(a),
				corBase + int32(b),
				corBase + int32(c),
			})
			res.Mesh.Shell = append(res.Mesh.Shell, shellID)
			pa := res.Mesh.Positions[posBase+int32(a)]
			pb := res.Mesh.Positions[posBase+int32(b)]
			pc := res.Mesh.Positions[posBase+int32(c)]
			updateBounds(pa)
			updateBounds(pb)
			updateBounds(pc)
			if !hasSourceNormals {
				fn := mesh.Cross(mesh.Sub(pb, pa), mesh.Sub(pc, pa))
				accNormals[a] = mesh.Add(accNormals[a], fn)
				accNormals[b] = mesh.Add(accNormals[b], fn)
				accNormals[c] = mesh.Add(accNormals[c], fn)
			}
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

		if !hasSourceNormals {
			for v := 0; v < nv; v++ {
				n := accNormals[v]
				l := det.Sqrt(float64(n[0]*n[0]) + float64(n[1]*n[1]) + float64(n[2]*n[2]))
				if l > 1e-14 {
					res.Mesh.Corners[corBase+int32(v)].Normal = mesh.Vec3{n[0] / l, n[1] / l, n[2] / l}
				} else {
					res.Mesh.Corners[corBase+int32(v)].Normal = mesh.Vec3{0, 1, 0}
				}
			}
		}

		triCount := len(res.Mesh.Tris) - triStart
		if triCount == 0 {
			// Roll back unused vertices/corners so counts reflect emitted geometry.
			res.Mesh.Positions = res.Mesh.Positions[:posBase]
			res.Mesh.Corners = res.Mesh.Corners[:corBase]
			return
		}
		matIdx := -1
		if pr.Material != nil {
			matIdx = *pr.Material
		}
		res.Draws++
		res.Vertices += nv
		res.Instances = append(res.Instances, SceneInstance{
			NodeIndex:        nodeIdx,
			NodeName:         nodeName,
			NodePath:         nodePath,
			MeshIndex:        meshIdx,
			PrimIndex:        primIdx,
			MaterialIndex:    matIdx,
			ShellID:          shellID,
			World:            w,
			Reflected:        flip,
			HasSourceNormals: hasSourceNormals,
			TriStart:         triStart,
			TriCount:         triCount,
			VertStart:        int(posBase),
			VertCount:        nv,
		})
		shellID++
	}

	if nNodes == 0 {
		for mi, m := range doc.Meshes {
			for pi, pr := range m.Primitives {
				appendPrim(-1, m.Name, fmt.Sprintf("mesh/%d", mi), mi, pi, pr, mesh.IdentityAffine)
			}
		}
		return res, nil
	}

	// Select active scene root nodes deterministically.
	var roots []int
	switch {
	case len(doc.Scenes) > 0:
		sceneIdx := 0
		if opts.SceneIndex != nil {
			sceneIdx = *opts.SceneIndex
		} else if doc.Scene != nil {
			sceneIdx = *doc.Scene
		}
		if sceneIdx < 0 || sceneIdx >= len(doc.Scenes) {
			return nil, fmt.Errorf("build: scene index %d out of range [0,%d)", sceneIdx, len(doc.Scenes))
		}
		res.SceneIndex = sceneIdx
		roots = doc.Scenes[sceneIdx].Nodes
	default:
		hasParent := make([]bool, nNodes)
		for i, nd := range doc.Nodes {
			for _, ch := range nd.Children {
				if ch >= 0 && ch < nNodes && ch != i {
					hasParent[ch] = true
				}
			}
		}
		for i := 0; i < nNodes; i++ {
			if !hasParent[i] {
				roots = append(roots, i)
			}
		}
	}

	// Traverse active scene graph recursively, guarding against cycles on the
	// current ancestor path while allowing DAG node instancing cleanly.
	inStack := make([]bool, nNodes)
	var walk func(nodeIdx int, parentPath string, parentWorld mesh.Affine)
	walk = func(nodeIdx int, parentPath string, parentWorld mesh.Affine) {
		if nodeIdx < 0 || nodeIdx >= nNodes || inStack[nodeIdx] {
			return
		}
		nd := &doc.Nodes[nodeIdx]
		if !opts.IncludeHidden && isGLTFNodeHidden(nd) {
			return
		}
		inStack[nodeIdx] = true
		curPath := fmt.Sprintf("%d", nodeIdx)
		if parentPath != "" {
			curPath = parentPath + "/" + curPath
		}
		local := gltfNodeAffine(nd)
		world := local.Then(parentWorld)
		if nd.Mesh != nil && *nd.Mesh >= 0 && *nd.Mesh < len(doc.Meshes) {
			mi := *nd.Mesh
			for pi, pr := range doc.Meshes[mi].Primitives {
				appendPrim(nodeIdx, nd.Name, curPath, mi, pi, pr, world)
			}
		}
		for _, ch := range nd.Children {
			walk(ch, curPath, world)
		}
		inStack[nodeIdx] = false
	}

	for _, r := range roots {
		walk(r, "", mesh.IdentityAffine)
	}
	return res, nil
}

func isGLTFNodeHidden(nd *gltf.Node) bool {
	if nd == nil {
		return false
	}
	// Honor KHR_node_visibility {"visible": false}, matching compiler & headless renderer.
	if raw, ok := nd.Extensions["KHR_node_visibility"]; ok && len(raw) > 0 {
		var v struct {
			Visible *bool `json:"visible"`
		}
		if err := json.Unmarshal(raw, &v); err == nil && v.Visible != nil && !*v.Visible {
			return true
		}
	}
	if len(nd.Extras) == 0 {
		return false
	}
	var m map[string]any
	if err := json.Unmarshal(nd.Extras, &m); err != nil {
		return false
	}
	if v, ok := m["visible"].(bool); ok && !v {
		return true
	}
	if h, ok := m["hidden"].(bool); ok && h {
		return true
	}
	return false
}
