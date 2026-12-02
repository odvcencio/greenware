package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	stdimg "image"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"strings"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/gltf"
	"m31labs.dev/greenware/internal/pbrcolor"
	"m31labs.dev/greenware/internal/socketmeta"
	"m31labs.dev/greenware/kernel/mesh"
)

type mat4 [16]float64 // column-major, matching glTF convention

var mat4Identity = mat4{
	1, 0, 0, 0,
	0, 1, 0, 0,
	0, 0, 1, 0,
	0, 0, 0, 1,
}

func mat4Mul(a, b mat4) mat4 {
	var o mat4
	for c := 0; c < 4; c++ {
		for r := 0; r < 4; r++ {
			o[c*4+r] = float64(a[0*4+r]*b[c*4+0]) +
				float64(a[1*4+r]*b[c*4+1]) +
				float64(a[2*4+r]*b[c*4+2]) +
				float64(a[3*4+r]*b[c*4+3])
		}
	}
	return o
}

func mat4Point(m mat4, p mesh.Vec3) mesh.Vec3 {
	return mesh.Vec3{
		float64(m[0]*p[0]) + float64(m[4]*p[1]) + float64(m[8]*p[2]) + m[12],
		float64(m[1]*p[0]) + float64(m[5]*p[1]) + float64(m[9]*p[2]) + m[13],
		float64(m[2]*p[0]) + float64(m[6]*p[1]) + float64(m[10]*p[2]) + m[14],
	}
}

func mat4Vec(m mat4, v mesh.Vec3) mesh.Vec3 {
	return mesh.Vec3{
		float64(m[0]*v[0]) + float64(m[4]*v[1]) + float64(m[8]*v[2]),
		float64(m[1]*v[0]) + float64(m[5]*v[1]) + float64(m[9]*v[2]),
		float64(m[2]*v[0]) + float64(m[6]*v[1]) + float64(m[10]*v[2]),
	}
}

func mat4Det3(m mat4) float64 {
	return float64(m[0]*(float64(m[5]*m[10])-float64(m[9]*m[6]))) -
		float64(m[4]*(float64(m[1]*m[10])-float64(m[9]*m[2]))) +
		float64(m[8]*(float64(m[1]*m[6])-float64(m[5]*m[2])))
}

func mat4NormalMatrix(m mat4) [9]float64 {
	// Inverse transpose of the upper-left 3x3 (column-major -> stored row-major [9]).
	a00, a01, a02 := m[0], m[4], m[8]
	a10, a11, a12 := m[1], m[5], m[9]
	a20, a21, a22 := m[2], m[6], m[10]
	c00 := float64(a11*a22) - float64(a12*a21)
	c01 := float64(a12*a20) - float64(a10*a22)
	c02 := float64(a10*a21) - float64(a11*a20)
	c10 := float64(a02*a21) - float64(a01*a22)
	c11 := float64(a00*a22) - float64(a02*a20)
	c12 := float64(a01*a20) - float64(a00*a21)
	c20 := float64(a01*a12) - float64(a02*a11)
	c21 := float64(a02*a10) - float64(a00*a12)
	c22 := float64(a00*a11) - float64(a01*a10)
	d := float64(a00*c00) + float64(a01*c01) + float64(a02*c02)
	if math.Abs(d) < 1e-18 {
		return [9]float64{1, 0, 0, 0, 1, 0, 0, 0, 1}
	}
	inv := 1.0 / d
	return [9]float64{
		float64(c00 * inv), float64(c01 * inv), float64(c02 * inv),
		float64(c10 * inv), float64(c11 * inv), float64(c12 * inv),
		float64(c20 * inv), float64(c21 * inv), float64(c22 * inv),
	}
}

func applyMat3(m [9]float64, v mesh.Vec3) mesh.Vec3 {
	return mesh.Vec3{
		float64(m[0]*v[0]) + float64(m[1]*v[1]) + float64(m[2]*v[2]),
		float64(m[3]*v[0]) + float64(m[4]*v[1]) + float64(m[5]*v[2]),
		float64(m[6]*v[0]) + float64(m[7]*v[1]) + float64(m[8]*v[2]),
	}
}

func trsMatrix(t [3]float64, q [4]float64, s [3]float64) mat4 {
	x, y, z, w := q[0], q[1], q[2], q[3]
	l := det.Sqrt(float64(x*x) + float64(y*y) + float64(z*z) + float64(w*w))
	if l > 0 {
		x, y, z, w = x/l, y/l, z/l, w/l
	} else {
		x, y, z, w = 0, 0, 0, 1
	}
	xx, yy, zz := float64(x*x), float64(y*y), float64(z*z)
	xy, xz, yz := float64(x*y), float64(x*z), float64(y*z)
	wx, wy, wz := float64(w*x), float64(w*y), float64(w*z)
	r00 := 1 - float64(2*(yy+zz))
	r01 := float64(2 * (xy - wz))
	r02 := float64(2 * (xz + wy))
	r10 := float64(2 * (xy + wz))
	r11 := 1 - float64(2*(xx+zz))
	r12 := float64(2 * (yz - wx))
	r20 := float64(2 * (xz - wy))
	r21 := float64(2 * (yz + wx))
	r22 := 1 - float64(2*(xx+yy))
	return mat4{
		float64(r00 * s[0]), float64(r10 * s[0]), float64(r20 * s[0]), 0,
		float64(r01 * s[1]), float64(r11 * s[1]), float64(r21 * s[1]), 0,
		float64(r02 * s[2]), float64(r12 * s[2]), float64(r22 * s[2]), 0,
		t[0], t[1], t[2], 1,
	}
}

type decodedTex struct {
	w, h int
	pix  []uint8 // linear-decoded? No, stored as raw sRGB RGBA8 for fast sampling
}

func (t *decodedTex) sampleLinear(u, v float64) [4]float64 {
	if t == nil || t.w == 0 || t.h == 0 {
		return [4]float64{1, 1, 1, 1}
	}
	// Repeat wrap into [0, 1).
	u = u - math.Floor(u)
	v = v - math.Floor(v)
	x := int(float64(u * float64(t.w)))
	y := int(float64(v * float64(t.h)))
	if x < 0 {
		x = 0
	} else if x >= t.w {
		x = t.w - 1
	}
	if y < 0 {
		y = 0
	} else if y >= t.h {
		y = t.h - 1
	}
	off := 4 * (y*t.w + x)
	return [4]float64{
		pbrcolor.Linear(t.pix[off]),
		pbrcolor.Linear(t.pix[off+1]),
		pbrcolor.Linear(t.pix[off+2]),
		float64(t.pix[off+3]) / 255.0,
	}
}

type materialState struct {
	baseColor   [4]float64 // linear RGB + alpha
	metallic    float64
	roughness   float64
	emissive    [3]float64
	doubleSided bool
	alphaBlend  bool
	alphaMask   bool
	alphaCutoff float64
	tex         *decodedTex
}

type renderTri struct {
	p      [3]mesh.Vec3
	n      [3]mesh.Vec3
	uv     [3]mesh.Vec2
	mat    int
	nodeID int32
}

type socketPoint struct {
	name string
	kind string
	pos  mesh.Vec3
}

type evaledScene struct {
	tris      []renderTri
	materials []materialState
	sockets   []socketPoint
	minB      mesh.Vec3
	maxB      mesh.Vec3
	hasBounds bool
}

func evalScene(doc *gltf.Document, clipName string, clipTime float64) (*evaledScene, error) {
	nNodes := len(doc.Nodes)
	parent := make([]int, nNodes)
	for i := range parent {
		parent[i] = -1
	}
	for i, nd := range doc.Nodes {
		for _, c := range nd.Children {
			if c >= 0 && c < nNodes && parent[c] < 0 && c != i {
				parent[c] = i
			}
		}
	}

	// Per-node TRS + morph weights initialized from document.
	nodeT := make([][3]float64, nNodes)
	nodeR := make([][4]float64, nNodes)
	nodeS := make([][3]float64, nNodes)
	nodeW := make([][]float64, nNodes)
	for i, nd := range doc.Nodes {
		if nd.Translation != nil {
			nodeT[i] = [3]float64{float64(nd.Translation[0]), float64(nd.Translation[1]), float64(nd.Translation[2])}
		}
		if nd.Rotation != nil {
			nodeR[i] = [4]float64{float64(nd.Rotation[0]), float64(nd.Rotation[1]), float64(nd.Rotation[2]), float64(nd.Rotation[3])}
		} else {
			nodeR[i] = [4]float64{0, 0, 0, 1}
		}
		if nd.Scale != nil {
			nodeS[i] = [3]float64{float64(nd.Scale[0]), float64(nd.Scale[1]), float64(nd.Scale[2])}
		} else {
			nodeS[i] = [3]float64{1, 1, 1}
		}
		if nd.Mesh != nil && *nd.Mesh >= 0 && *nd.Mesh < len(doc.Meshes) {
			mw := doc.Meshes[*nd.Mesh].Weights
			if len(mw) > 0 {
				w := make([]float64, len(mw))
				for k, v := range mw {
					w[k] = float64(v)
				}
				nodeW[i] = w
			}
		}
	}

	// Apply requested animation clip at clipTime.
	if clipName != "" {
		var anim *gltf.Animation
		for i := range doc.Animations {
			if doc.Animations[i].Name == clipName {
				anim = &doc.Animations[i]
				break
			}
		}
		if anim == nil {
			return nil, fmt.Errorf("render: animation clip %q not found", clipName)
		}
		for _, ch := range anim.Channels {
			if ch.Node < 0 || ch.Node >= nNodes || ch.Sampler < 0 || ch.Sampler >= len(anim.Samplers) {
				continue
			}
			vals := sampleChannel(ch.Path, anim.Samplers[ch.Sampler], clipTime)
			switch ch.Path {
			case gltf.PathTranslation:
				if len(vals) >= 3 {
					nodeT[ch.Node] = [3]float64{vals[0], vals[1], vals[2]}
				}
			case gltf.PathRotation:
				if len(vals) >= 4 {
					nodeR[ch.Node] = [4]float64{vals[0], vals[1], vals[2], vals[3]}
				}
			case gltf.PathScale:
				if len(vals) >= 3 {
					nodeS[ch.Node] = [3]float64{vals[0], vals[1], vals[2]}
				}
			case gltf.PathWeights:
				nodeW[ch.Node] = vals
			}
		}
	}

	// Compute world matrices for all nodes.
	world := make([]mat4, nNodes)
	done := make([]bool, nNodes)
	var computeWorld func(i, depth int) mat4
	computeWorld = func(i, depth int) mat4 {
		if done[i] {
			return world[i]
		}
		local := trsMatrix(nodeT[i], nodeR[i], nodeS[i])
		w := local
		if p := parent[i]; p >= 0 && depth < nNodes {
			w = mat4Mul(computeWorld(p, depth+1), local)
		}
		world[i] = w
		done[i] = true
		return w
	}
	for i := 0; i < nNodes; i++ {
		computeWorld(i, 0)
	}

	// Determine active & visible nodes from default scene.
	var roots []int
	switch {
	case len(doc.Scenes) == 0:
		for i := 0; i < nNodes; i++ {
			if parent[i] < 0 {
				roots = append(roots, i)
			}
		}
	case doc.Scene != nil && *doc.Scene >= 0 && *doc.Scene < len(doc.Scenes):
		roots = doc.Scenes[*doc.Scene].Nodes
	default:
		roots = doc.Scenes[0].Nodes
	}
	visible := make([]bool, nNodes)
	active := make([]bool, nNodes)
	seen := make([]bool, nNodes)
	var walkVis func(i int, pvis bool)
	walkVis = func(i int, pvis bool) {
		if i < 0 || i >= nNodes || seen[i] {
			return
		}
		seen[i] = true
		vis := pvis && !nodeHidden(&doc.Nodes[i])
		active[i] = true
		visible[i] = vis
		for _, c := range doc.Nodes[i].Children {
			walkVis(c, vis)
		}
	}
	for _, r := range roots {
		walkVis(r, true)
	}

	// Identify which embedded images are actually referenced by materials so we
	// never waste work decoding unreferenced blobs, and preflight dimensions via
	// DecodeConfig before allocating pixel buffers (preventing decompression bombs).
	referencedImg := make([]bool, len(doc.Images))
	for _, m := range doc.Materials {
		if m.BaseColorTexture != nil && *m.BaseColorTexture >= 0 && *m.BaseColorTexture < len(doc.Textures) {
			t := doc.Textures[*m.BaseColorTexture]
			if t.Source != nil && *t.Source >= 0 && *t.Source < len(doc.Images) {
				referencedImg[*t.Source] = true
			}
		}
	}
	const (
		maxTexSide        = 8192
		maxTexPixels      = int64(16 * 1024 * 1024)
		maxTotalTexPixels = int64(64 * 1024 * 1024)
	)
	var totalDecodedPixels int64
	texCache := make([]*decodedTex, len(doc.Images))
	for i, im := range doc.Images {
		if !referencedImg[i] || len(im.Data) == 0 {
			continue
		}
		cfg, _, cfgErr := stdimg.DecodeConfig(bytes.NewReader(im.Data))
		if cfgErr != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxTexSide || cfg.Height > maxTexSide {
			continue
		}
		pxCount := int64(cfg.Width) * int64(cfg.Height)
		if pxCount > maxTexPixels || totalDecodedPixels+pxCount > maxTotalTexPixels {
			continue
		}
		dec, _, err := stdimg.Decode(bytes.NewReader(im.Data))
		if err != nil {
			continue
		}
		b := dec.Bounds()
		tw, th := b.Dx(), b.Dy()
		if tw <= 0 || th <= 0 || tw > maxTexSide || th > maxTexSide || int64(tw)*int64(th) > maxTexPixels {
			continue
		}
		totalDecodedPixels += int64(tw) * int64(th)
		pix := make([]uint8, 4*tw*th)
		for y := 0; y < th; y++ {
			for x := 0; x < tw; x++ {
				r, g, bl, a := dec.At(b.Min.X+x, b.Min.Y+y).RGBA()
				// Unpremultiply straight alpha when semi-transparent so linear-light
				// compositing never darkens alpha-blended edges.
				if a > 0 && a < 0xffff {
					r = min(0xffff, (r*0xffff)/a)
					g = min(0xffff, (g*0xffff)/a)
					bl = min(0xffff, (bl*0xffff)/a)
				}
				off := 4 * (y*tw + x)
				pix[off] = uint8(r >> 8)
				pix[off+1] = uint8(g >> 8)
				pix[off+2] = uint8(bl >> 8)
				pix[off+3] = uint8(a >> 8)
			}
		}
		texCache[i] = &decodedTex{w: tw, h: th, pix: pix}
	}

	// Material index 0 is default glTF PBR material.
	mats := make([]materialState, 0, len(doc.Materials)+1)
	mats = append(mats, materialState{
		baseColor: [4]float64{0.72, 0.74, 0.78, 1},
		metallic:  0,
		roughness: 0.75,
	})
	for _, m := range doc.Materials {
		cutoff := float64(m.AlphaCutoff)
		if m.AlphaMode == gltf.AlphaMask && cutoff < 0 {
			cutoff = 0.5
		}
		ms := materialState{
			baseColor:   [4]float64{float64(m.BaseColor[0]), float64(m.BaseColor[1]), float64(m.BaseColor[2]), float64(m.BaseColor[3])},
			metallic:    float64(m.Metallic),
			roughness:   float64(m.Roughness),
			emissive:    [3]float64{float64(m.EmissiveFactor[0]), float64(m.EmissiveFactor[1]), float64(m.EmissiveFactor[2])},
			doubleSided: m.DoubleSided,
			alphaBlend:  m.AlphaMode == gltf.AlphaBlend,
			alphaMask:   m.AlphaMode == gltf.AlphaMask,
			alphaCutoff: cutoff,
		}
		if m.BaseColorTexture != nil && *m.BaseColorTexture >= 0 && *m.BaseColorTexture < len(doc.Textures) {
			t := doc.Textures[*m.BaseColorTexture]
			if t.Source != nil && *t.Source >= 0 && *t.Source < len(texCache) {
				ms.tex = texCache[*t.Source]
			}
		}
		mats = append(mats, ms)
	}

	sc := &evaledScene{materials: mats}

	// Collect sockets (meshless nodes named socket.<name> in active scene).
	for i := 0; i < nNodes; i++ {
		if !active[i] {
			continue
		}
		nd := &doc.Nodes[i]
		if nd.Mesh == nil {
			if name, ok := strings.CutPrefix(nd.Name, socketmeta.Prefix); ok && name != "" {
				kind := ""
				if sm, ok, err := socketmeta.Decode(nd.Extras); err == nil && ok {
					kind = sm.Kind
				}
				pos := mesh.Vec3{world[i][12], world[i][13], world[i][14]}
				sc.sockets = append(sc.sockets, socketPoint{name: name, kind: kind, pos: pos})
			}
		}
	}

	// Collect triangles from all visible mesh nodes (supporting morphs + skinning).
	for i := 0; i < nNodes; i++ {
		if !visible[i] {
			continue
		}
		nd := &doc.Nodes[i]
		if nd.Mesh == nil || *nd.Mesh < 0 || *nd.Mesh >= len(doc.Meshes) {
			continue
		}
		m := &doc.Meshes[*nd.Mesh]
		var jointMats []mat4
		var skin *gltf.Skin
		if nd.Skin != nil && *nd.Skin >= 0 && *nd.Skin < len(doc.Skins) {
			skin = &doc.Skins[*nd.Skin]
			jointMats = make([]mat4, len(skin.Joints))
			for ji, jn := range skin.Joints {
				var ibm mat4
				if ji < len(skin.InverseBindMatrices) {
					for k := 0; k < 16; k++ {
						ibm[k] = float64(skin.InverseBindMatrices[ji][k])
					}
				} else {
					ibm = mat4Identity
				}
				if jn >= 0 && jn < nNodes {
					jointMats[ji] = mat4Mul(world[jn], ibm)
				} else {
					jointMats[ji] = ibm
				}
			}
		}
		wmat := world[i]
		nmat := mat4NormalMatrix(wmat)
		flipped := mat4Det3(wmat) < 0 && skin == nil
		weights := nodeW[i]

		for _, prim := range m.Primitives {
			matIdx := 0
			if prim.Material != nil && *prim.Material >= 0 && *prim.Material < len(doc.Materials) {
				matIdx = *prim.Material + 1
			}
			if mats[matIdx].alphaBlend && mats[matIdx].baseColor[3] <= 0.01 {
				continue
			}
			nv := len(prim.Positions) / 3
			if nv == 0 {
				continue
			}
			pos := make([]mesh.Vec3, nv)
			nrm := make([]mesh.Vec3, nv)
			uvs := make([]mesh.Vec2, nv)
			hasN := len(prim.Normals) == 3*nv
			hasUV := len(prim.UV0) == 2*nv
			for v := 0; v < nv; v++ {
				pos[v] = mesh.Vec3{float64(prim.Positions[3*v]), float64(prim.Positions[3*v+1]), float64(prim.Positions[3*v+2])}
				if hasN {
					nrm[v] = mesh.Vec3{float64(prim.Normals[3*v]), float64(prim.Normals[3*v+1]), float64(prim.Normals[3*v+2])}
				}
				if hasUV {
					uvs[v] = mesh.Vec2{float64(prim.UV0[2*v]), float64(prim.UV0[2*v+1])}
				}
			}
			// Apply morph targets.
			for ti, tgt := range prim.Targets {
				var tw float64
				if ti < len(weights) {
					tw = weights[ti]
				}
				if tw == 0 {
					continue
				}
				if len(tgt.Positions) == 3*nv {
					for v := 0; v < nv; v++ {
						pos[v][0] += float64(tw * float64(tgt.Positions[3*v]))
						pos[v][1] += float64(tw * float64(tgt.Positions[3*v+1]))
						pos[v][2] += float64(tw * float64(tgt.Positions[3*v+2]))
					}
				}
				if hasN && len(tgt.Normals) == 3*nv {
					for v := 0; v < nv; v++ {
						nrm[v][0] += float64(tw * float64(tgt.Normals[3*v]))
						nrm[v][1] += float64(tw * float64(tgt.Normals[3*v+1]))
						nrm[v][2] += float64(tw * float64(tgt.Normals[3*v+2]))
					}
				}
			}

			// Transform positions/normals by skin or rigid node world matrix.
			hasSkin := skin != nil && len(prim.Joints0) == 4*nv && len(prim.Weights0) == 4*nv
			for v := 0; v < nv; v++ {
				if hasSkin {
					var sm mat4
					for k := 0; k < 4; k++ {
						jw := float64(prim.Weights0[4*v+k])
						if jw == 0 {
							continue
						}
						ji := int(prim.Joints0[4*v+k])
						if ji >= 0 && ji < len(jointMats) {
							jm := jointMats[ji]
							for e := 0; e < 16; e++ {
								sm[e] += float64(jw * jm[e])
							}
						}
					}
					pos[v] = mat4Point(sm, pos[v])
					if hasN {
						nrm[v] = unitOr(mat4Vec(sm, nrm[v]), mesh.Vec3{0, 1, 0})
					}
				} else {
					pos[v] = mat4Point(wmat, pos[v])
					if hasN {
						nrm[v] = unitOr(applyMat3(nmat, nrm[v]), mesh.Vec3{0, 1, 0})
					}
				}
				sc.expandBounds(pos[v])
			}

			// Emit triangles.
			emitTri := func(ia, ib, ic int) {
				if ia < 0 || ia >= nv || ib < 0 || ib >= nv || ic < 0 || ic >= nv {
					return
				}
				if flipped {
					ib, ic = ic, ib
				}
				pa, pb, pc := pos[ia], pos[ib], pos[ic]
				var na, nb, nc mesh.Vec3
				if hasN {
					na, nb, nc = nrm[ia], nrm[ib], nrm[ic]
				} else {
					fn := unitOr(mesh.Cross(mesh.Sub(pb, pa), mesh.Sub(pc, pa)), mesh.Vec3{0, 1, 0})
					na, nb, nc = fn, fn, fn
				}
				sc.tris = append(sc.tris, renderTri{
					p:      [3]mesh.Vec3{pa, pb, pc},
					n:      [3]mesh.Vec3{na, nb, nc},
					uv:     [3]mesh.Vec2{uvs[ia], uvs[ib], uvs[ic]},
					mat:    matIdx,
					nodeID: int32(i),
				})
			}

			if len(prim.Indices) > 0 {
				for k := 0; k+2 < len(prim.Indices); k += 3 {
					emitTri(int(prim.Indices[k]), int(prim.Indices[k+1]), int(prim.Indices[k+2]))
				}
			} else {
				for k := 0; k+2 < nv; k += 3 {
					emitTri(k, k+1, k+2)
				}
			}
		}
	}

	if !sc.hasBounds {
		sc.minB = mesh.Vec3{-0.5, -0.5, -0.5}
		sc.maxB = mesh.Vec3{0.5, 0.5, 0.5}
	}
	return sc, nil
}

func (s *evaledScene) expandBounds(p mesh.Vec3) {
	if !s.hasBounds {
		s.minB, s.maxB, s.hasBounds = p, p, true
		return
	}
	for k := 0; k < 3; k++ {
		if p[k] < s.minB[k] {
			s.minB[k] = p[k]
		}
		if p[k] > s.maxB[k] {
			s.maxB[k] = p[k]
		}
	}
}

func nodeHidden(n *gltf.Node) bool {
	if raw, ok := n.Extensions["KHR_node_visibility"]; ok {
		var v struct {
			Visible *bool `json:"visible"`
		}
		if json.Unmarshal(raw, &v) == nil && v.Visible != nil && !*v.Visible {
			return true
		}
	}
	if len(n.Extras) > 0 {
		var ex struct {
			Visible *bool `json:"visible"`
			Hidden  *bool `json:"hidden"`
		}
		if json.Unmarshal(n.Extras, &ex) == nil {
			if ex.Visible != nil && !*ex.Visible {
				return true
			}
			if ex.Hidden != nil && *ex.Hidden {
				return true
			}
		}
	}
	return false
}

func unitOr(v, fallback mesh.Vec3) mesh.Vec3 {
	l := det.Sqrt(float64(v[0]*v[0]) + float64(v[1]*v[1]) + float64(v[2]*v[2]))
	if l <= 1e-12 || math.IsNaN(l) || math.IsInf(l, 0) {
		return fallback
	}
	return mesh.Vec3{v[0] / l, v[1] / l, v[2] / l}
}

func sampleChannel(path string, sm gltf.AnimSampler, t float64) []float64 {
	nt := len(sm.Input)
	if nt == 0 || len(sm.Output) == 0 {
		return nil
	}
	width := len(sm.Output) / nt
	if sm.Interpolation == gltf.InterpCubicSpline {
		width = len(sm.Output) / (3 * nt)
	}
	if width <= 0 {
		return nil
	}
	getVal := func(idx int) []float64 {
		out := make([]float64, width)
		base := idx * width
		if sm.Interpolation == gltf.InterpCubicSpline {
			base = (3*idx + 1) * width
		}
		for k := 0; k < width && base+k < len(sm.Output); k++ {
			out[k] = float64(sm.Output[base+k])
		}
		return out
	}
	if t <= float64(sm.Input[0]) || nt == 1 {
		return getVal(0)
	}
	if t >= float64(sm.Input[nt-1]) {
		return getVal(nt - 1)
	}
	hi := 1
	for hi < nt-1 && float64(sm.Input[hi]) < t {
		hi++
	}
	lo := hi - 1
	if sm.Interpolation == gltf.InterpStep {
		return getVal(lo)
	}
	t0, t1 := float64(sm.Input[lo]), float64(sm.Input[hi])
	dt := t1 - t0
	u := 0.0
	if dt > 0 {
		u = (t - t0) / dt
	}
	v0, v1 := getVal(lo), getVal(hi)
	if path == gltf.PathRotation && width == 4 {
		return slerp4(v0, v1, u)
	}
	if sm.Interpolation == gltf.InterpCubicSpline {
		// Standard Hermite spline over [lo, hi].
		u2 := float64(u * u)
		u3 := float64(u2 * u)
		h00 := float64(2*u3) - float64(3*u2) + 1
		h10 := u3 - float64(2*u2) + u
		h01 := float64(-2*u3) + float64(3*u2)
		h11 := u3 - u2
		out := make([]float64, width)
		outTanBase := (3*lo + 2) * width
		inTanBase := (3 * hi) * width
		for k := 0; k < width; k++ {
			b0 := float64(sm.Output[outTanBase+k])
			a1 := float64(sm.Output[inTanBase+k])
			out[k] = float64(h00*v0[k]) + float64(h10*float64(dt*b0)) + float64(h01*v1[k]) + float64(h11*float64(dt*a1))
		}
		return out
	}
	out := make([]float64, width)
	for k := 0; k < width; k++ {
		out[k] = v0[k] + float64(u*(v1[k]-v0[k]))
	}
	return out
}

func slerp4(a, b []float64, u float64) []float64 {
	dot := float64(a[0]*b[0]) + float64(a[1]*b[1]) + float64(a[2]*b[2]) + float64(a[3]*b[3])
	bx, by, bz, bw := b[0], b[1], b[2], b[3]
	if dot < 0 {
		dot = -dot
		bx, by, bz, bw = -bx, -by, -bz, -bw
	}
	var rx, ry, rz, rw float64
	if dot > 0.9995 {
		rx = a[0] + float64(u*(bx-a[0]))
		ry = a[1] + float64(u*(by-a[1]))
		rz = a[2] + float64(u*(bz-a[2]))
		rw = a[3] + float64(u*(bw-a[3]))
	} else {
		if dot > 1 {
			dot = 1
		}
		theta := det.Acos(dot)
		sinT := det.Sin(theta)
		w0 := det.Sin(float64((1-u)*theta)) / sinT
		w1 := det.Sin(float64(u*theta)) / sinT
		rx = float64(w0*a[0]) + float64(w1*bx)
		ry = float64(w0*a[1]) + float64(w1*by)
		rz = float64(w0*a[2]) + float64(w1*bz)
		rw = float64(w0*a[3]) + float64(w1*bw)
	}
	l := det.Sqrt(float64(rx*rx) + float64(ry*ry) + float64(rz*rz) + float64(rw*rw))
	if l <= 1e-12 {
		return []float64{0, 0, 0, 1}
	}
	return []float64{rx / l, ry / l, rz / l, rw / l}
}
