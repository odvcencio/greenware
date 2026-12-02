package render

import (
	"math"
	"sort"

	"m31labs.dev/greenware/det"
	"m31labs.dev/greenware/internal/pbrcolor"
	kimage "m31labs.dev/greenware/kernel/image"
	"m31labs.dev/greenware/kernel/mesh"
)

type clipVert struct {
	clip  [4]float64 // clip-space (x, y, z, w)
	world mesh.Vec3
	nrm   mesh.Vec3
	uv    mesh.Vec2
	bary  [3]float64 // vertex barycentric tag for wireframe
}

type viewProj struct {
	view mat4
	proj mat4
	vp   mat4
	eye  mesh.Vec3
	near float64
	far  float64
}

func makeViewProj(cam Camera, width, height int, lo, hi mesh.Vec3) viewProj {
	f := unitOr(mesh.Sub(cam.Target, cam.Eye), mesh.Vec3{0, 0, -1})
	up := unitOr(cam.Up, mesh.Vec3{0, 1, 0})
	r := unitOr(mesh.Cross(f, up), mesh.Vec3{1, 0, 0})
	u := mesh.Cross(r, f)

	// Column-major lookAt matrix.
	view := mat4{
		r[0], u[0], -f[0], 0,
		r[1], u[1], -f[1], 0,
		r[2], u[2], -f[2], 0,
		-mesh.Dot(r, cam.Eye), -mesh.Dot(u, cam.Eye), mesh.Dot(f, cam.Eye), 1,
	}

	// Compute tight near/far from bounding box corners.
	near, far := math.Inf(1), 0.0
	for ix := 0; ix < 2; ix++ {
		for iy := 0; iy < 2; iy++ {
			for iz := 0; iz < 2; iz++ {
				cx, cy, cz := lo[0], lo[1], lo[2]
				if ix == 1 {
					cx = hi[0]
				}
				if iy == 1 {
					cy = hi[1]
				}
				if iz == 1 {
					cz = hi[2]
				}
				vp := mat4Point(view, mesh.Vec3{cx, cy, cz})
				d := -vp[2]
				if d < near {
					near = d
				}
				if d > far {
					far = d
				}
			}
		}
	}
	if math.IsInf(near, 1) || far <= 0 {
		near, far = 0.05, 100.0
	}
	span := far - near
	if span < 1e-3 {
		span = 1.0
	}
	near = max(near-float64(span*0.15), float64(far*1e-4))
	if near < 1e-4 {
		near = 1e-4
	}
	far = far + float64(span*0.25)
	if far <= near+1e-3 {
		far = near + 1.0
	}

	fovDeg := cam.FOVDeg
	if fovDeg <= 1 || fovDeg >= 175 {
		fovDeg = 38.0
	}
	fovRad := float64(fovDeg * math.Pi / 180.0)
	fy := det.Cos(float64(fovRad*0.5)) / det.Sin(float64(fovRad*0.5))
	aspect := float64(width) / float64(height)
	fx := fy / aspect
	invNF := 1.0 / (near - far)
	proj := mat4{
		fx, 0, 0, 0,
		0, fy, 0, 0,
		0, 0, float64((far + near) * invNF), -1,
		0, 0, float64(2 * far * near * invNF), 0,
	}
	return viewProj{view: view, proj: proj, vp: mat4Mul(proj, view), eye: cam.Eye, near: near, far: far}
}

func projectClip(vp mat4, p mesh.Vec3) [4]float64 {
	return [4]float64{
		float64(vp[0]*p[0]) + float64(vp[4]*p[1]) + float64(vp[8]*p[2]) + vp[12],
		float64(vp[1]*p[0]) + float64(vp[5]*p[1]) + float64(vp[9]*p[2]) + vp[13],
		float64(vp[2]*p[0]) + float64(vp[6]*p[1]) + float64(vp[10]*p[2]) + vp[14],
		float64(vp[3]*p[0]) + float64(vp[7]*p[1]) + float64(vp[11]*p[2]) + vp[15],
	}
}

func lerpClipVert(a, b clipVert, t float64) clipVert {
	lerp := func(x, y float64) float64 { return x + float64(t*(y-x)) }
	return clipVert{
		clip: [4]float64{lerp(a.clip[0], b.clip[0]), lerp(a.clip[1], b.clip[1]), lerp(a.clip[2], b.clip[2]), lerp(a.clip[3], b.clip[3])},
		world: mesh.Vec3{lerp(a.world[0], b.world[0]), lerp(a.world[1], b.world[1]), lerp(a.world[2], b.world[2])},
		nrm:   mesh.Vec3{lerp(a.nrm[0], b.nrm[0]), lerp(a.nrm[1], b.nrm[1]), lerp(a.nrm[2], b.nrm[2])},
		uv:    mesh.Vec2{lerp(a.uv[0], b.uv[0]), lerp(a.uv[1], b.uv[1])},
		bary:  [3]float64{lerp(a.bary[0], b.bary[0]), lerp(a.bary[1], b.bary[1]), lerp(a.bary[2], b.bary[2])},
	}
}

func clipNearPlane(poly []clipVert) []clipVert {
	if len(poly) == 0 {
		return nil
	}
	// Clip against near plane: z + w >= 0 and w >= 1e-6.
	dist := func(v clipVert) float64 { return v.clip[2] + v.clip[3] }
	out := make([]clipVert, 0, len(poly)+1)
	prev := poly[len(poly)-1]
	pd := dist(prev)
	for _, cur := range poly {
		cd := dist(cur)
		if (pd < 0) != (cd < 0) {
			t := pd / (pd - cd)
			out = append(out, lerpClipVert(prev, cur, t))
		}
		if cd >= 0 {
			out = append(out, cur)
		}
		prev, pd = cur, cd
	}
	return out
}

func renderSingleFull(sc *evaledScene, w, h int, mode Mode, cam Camera, showSockets bool, badge string, ssaa bool) (*kimage.RGBA8, []float64, []int32, int, int, []ProjectedSocket) {
	if ssaa && w*2 <= maxSide && h*2 <= maxSide && (mode == ModeShaded || mode == ModeCrease || mode == ModeWireframe) {
		rw, rh := w*2, h*2
		linHi, zHi, idHi, drawn, _ := rasterizeScenePass(sc, rw, rh, mode, cam)
		img := kimage.New(w, h)
		zOut := make([]float64, w*h)
		idOut := make([]int32, w*h)
		covered := 0
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				var sum [3]float64
				minZ := math.Inf(1)
				winID := int32(-1)
				for sy := 0; sy < 2; sy++ {
					for sx := 0; sx < 2; sx++ {
						ii := (y*2+sy)*rw + (x*2 + sx)
						sum[0] += linHi[ii][0]
						sum[1] += linHi[ii][1]
						sum[2] += linHi[ii][2]
						if zHi[ii] < minZ {
							minZ = zHi[ii]
							winID = idHi[ii]
						}
					}
				}
				idx := y*w + x
				zOut[idx] = minZ
				idOut[idx] = winID
				if !math.IsInf(minZ, 1) {
					covered++
				}
				r8 := tonemapToSRGB8(float64(sum[0] * 0.25))
				g8 := tonemapToSRGB8(float64(sum[1] * 0.25))
				b8 := tonemapToSRGB8(float64(sum[2] * 0.25))
				setPix(img, x, y, r8, g8, b8, 255)
			}
		}
		vp := makeViewProj(cam, w, h, sc.minB, sc.maxB)
		projSockets := overlaySocketsAndBadge(img, sc, w, h, vp, showSockets, badge)
		return img, zOut, idOut, drawn, covered, projSockets
	}

	linFB, zbuf, idbuf, drawn, imgDirect := rasterizeScenePass(sc, w, h, mode, cam)
	img := imgDirect
	if img == nil {
		img = kimage.New(w, h)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				idx := y*w + x
				setPix(img, x, y, tonemapToSRGB8(linFB[idx][0]), tonemapToSRGB8(linFB[idx][1]), tonemapToSRGB8(linFB[idx][2]), 255)
			}
		}
	}
	covered := 0
	for _, z := range zbuf {
		if !math.IsInf(z, 1) {
			covered++
		}
	}
	vp := makeViewProj(cam, w, h, sc.minB, sc.maxB)
	projSockets := overlaySocketsAndBadge(img, sc, w, h, vp, showSockets, badge)
	return img, zbuf, idbuf, drawn, covered, projSockets
}

func overlaySocketsAndBadge(img *kimage.RGBA8, sc *evaledScene, w, h int, vp viewProj, showSockets bool, badge string) []ProjectedSocket {
	var projSockets []ProjectedSocket
	if showSockets || len(sc.sockets) > 0 {
		for _, sk := range sc.sockets {
			c := projectClip(vp.vp, sk.pos)
			inView := false
			sx, sy := 0, 0
			if c[3] > 1e-6 {
				nx := c[0] / c[3]
				ny := c[1] / c[3]
				nz := c[2] / c[3]
				sx = int(math.RoundToEven(float64((nx + 1) * 0.5 * float64(w))))
				sy = int(math.RoundToEven(float64((1 - ny) * 0.5 * float64(h))))
				inView = nz >= -1 && nz <= 1 && sx >= 0 && sx < w && sy >= 0 && sy < h
			}
			projSockets = append(projSockets, ProjectedSocket{
				Name:   sk.name,
				Kind:   sk.kind,
				World:  [3]float64(sk.pos),
				Screen: [2]int{sx, sy},
				InView: inView,
			})
			if showSockets && inView {
				drawSocketMarker(img, sx, sy, sk.name)
			}
		}
	}
	if badge != "" {
		drawBadge(img, 6, 6, badge)
	}
	return projSockets
}

func rasterizeScenePass(sc *evaledScene, w, h int, mode Mode, cam Camera) (linFB [][3]float64, zbuf []float64, idbuf []int32, drawn int, imgDirect *kimage.RGBA8) {
	nPix := w * h
	zbuf = make([]float64, nPix)
	idbuf = make([]int32, nPix)
	for i := range zbuf {
		zbuf[i] = math.Inf(1)
		idbuf[i] = -1
	}

	useDirect := mode == ModeSilhouette || mode == ModeDepth || mode == ModeNormal || mode == ModeObjectID
	var nrmBuf []mesh.Vec3
	if useDirect {
		imgDirect = kimage.New(w, h)
		switch mode {
		case ModeSilhouette:
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					setPix(imgDirect, x, y, 0, 0, 0, 255)
				}
			}
		default:
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					setPix(imgDirect, x, y, 16, 18, 22, 255)
				}
			}
		}
	} else {
		linFB = make([][3]float64, nPix)
		if mode == ModeCrease {
			nrmBuf = make([]mesh.Vec3, nPix)
		}
		// Studio backdrop gradient in linear light.
		for y := 0; y < h; y++ {
			f := float64(y) / float64(max(1, h-1))
			r := uint8(34 - int(float64(f*12)))
			g := uint8(39 - int(float64(f*13)))
			b := uint8(48 - int(float64(f*15)))
			lr, lg, lb := pbrcolor.Linear(r), pbrcolor.Linear(g), pbrcolor.Linear(b)
			rowOff := y * w
			for x := 0; x < w; x++ {
				linFB[rowOff+x] = [3]float64{lr, lg, lb}
			}
		}
	}

	vp := makeViewProj(cam, w, h, sc.minB, sc.maxB)
	camFwd := unitOr(mesh.Sub(cam.Target, cam.Eye), mesh.Vec3{0, 0, -1})
	camRight := unitOr(mesh.Cross(camFwd, unitOr(cam.Up, mesh.Vec3{0, 1, 0})), mesh.Vec3{1, 0, 0})
	camUp := mesh.Cross(camRight, camFwd)
	keyDir := unitOr(mesh.Add(mesh.Add(mesh.Scale(camRight, 0.55), mesh.Scale(camUp, 0.72)), mesh.Scale(camFwd, -0.42)), mesh.Vec3{0.4, 0.8, 0.4})
	fillDir := unitOr(mesh.Add(mesh.Add(mesh.Scale(camRight, -0.75), mesh.Scale(camUp, 0.25)), mesh.Scale(camFwd, -0.60)), mesh.Vec3{-0.7, 0.3, 0.5})
	rimDir := unitOr(mesh.Add(mesh.Scale(camUp, 0.55), mesh.Scale(camFwd, 0.83)), mesh.Vec3{0, 0.6, -0.8})

	type blendItem struct {
		idx   int
		depth float64
	}
	var blends []blendItem
	var polyBuf [3]clipVert

	// Pass 1: Opaque and Alpha-Mask triangles first (writing depth & ID).
	for ti, tr := range sc.tris {
		mat := sc.materials[tr.mat]
		if mat.alphaBlend {
			cent := mesh.Vec3{
				(tr.p[0][0] + tr.p[1][0] + tr.p[2][0]) / 3.0,
				(tr.p[0][1] + tr.p[1][1] + tr.p[2][1]) / 3.0,
				(tr.p[0][2] + tr.p[1][2] + tr.p[2][2]) / 3.0,
			}
			blends = append(blends, blendItem{idx: ti, depth: -mat4Point(vp.view, cent)[2]})
			continue
		}
		polyBuf[0] = clipVert{clip: projectClip(vp.vp, tr.p[0]), world: tr.p[0], nrm: tr.n[0], uv: tr.uv[0], bary: [3]float64{1, 0, 0}}
		polyBuf[1] = clipVert{clip: projectClip(vp.vp, tr.p[1]), world: tr.p[1], nrm: tr.n[1], uv: tr.uv[1], bary: [3]float64{0, 1, 0}}
		polyBuf[2] = clipVert{clip: projectClip(vp.vp, tr.p[2]), world: tr.p[2], nrm: tr.n[2], uv: tr.uv[2], bary: [3]float64{0, 0, 1}}
		clipped := clipNearPlane(polyBuf[:])
		if len(clipped) < 3 {
			continue
		}
		drawn++
		for k := 1; k+1 < len(clipped); k++ {
			rasterizeTriLinear(imgDirect, linFB, zbuf, idbuf, nrmBuf, w, h, clipped[0], clipped[k], clipped[k+1], mat, tr.nodeID, mode, vp, keyDir, fillDir, rimDir, false)
		}
	}

	// Pass 2: Transparent (ALPHA_BLEND) triangles sorted deterministically back-to-front
	// by (centroidEyeZ desc, primitiveIndex asc) composited in LINEAR light!
	if len(blends) > 0 {
		sort.Slice(blends, func(i, j int) bool {
			if blends[i].depth != blends[j].depth {
				return blends[i].depth > blends[j].depth
			}
			return blends[i].idx < blends[j].idx
		})
		for _, bi := range blends {
			tr := sc.tris[bi.idx]
			mat := sc.materials[tr.mat]
			polyBuf[0] = clipVert{clip: projectClip(vp.vp, tr.p[0]), world: tr.p[0], nrm: tr.n[0], uv: tr.uv[0], bary: [3]float64{1, 0, 0}}
			polyBuf[1] = clipVert{clip: projectClip(vp.vp, tr.p[1]), world: tr.p[1], nrm: tr.n[1], uv: tr.uv[1], bary: [3]float64{0, 1, 0}}
			polyBuf[2] = clipVert{clip: projectClip(vp.vp, tr.p[2]), world: tr.p[2], nrm: tr.n[2], uv: tr.uv[2], bary: [3]float64{0, 0, 1}}
			clipped := clipNearPlane(polyBuf[:])
			if len(clipped) < 3 {
				continue
			}
			drawn++
			for k := 1; k+1 < len(clipped); k++ {
				rasterizeTriLinear(imgDirect, linFB, zbuf, idbuf, nrmBuf, w, h, clipped[0], clipped[k], clipped[k+1], mat, tr.nodeID, mode, vp, keyDir, fillDir, rimDir, true)
			}
		}
	}

	// Post-pass crease & silhouette edge overlay for ModeCrease (coplanar diagonals
	// vanish completely while real >=30deg creases, part boundaries, and silhouettes pop!).
	if mode == ModeCrease && linFB != nil && nrmBuf != nil {
		const creaseDot = 0.8660254037844386 // cos(30 deg)
		edges := make([]bool, nPix)
		for y := 1; y < h-1; y++ {
			for x := 1; x < w-1; x++ {
				idx := y*w + x
				zc := zbuf[idx]
				if math.IsInf(zc, 1) {
					continue
				}
				idc := idbuf[idx]
				nc := nrmBuf[idx]
				depthThresh := float64(0.04 * zc)
				for _, off := range [4]int{-1, 1, -w, w} {
					ni := idx + off
					zn := zbuf[ni]
					if math.IsInf(zn, 1) || idbuf[ni] != idc || math.Abs(zn-zc) > depthThresh {
						edges[idx] = true
						break
					}
					if mesh.Dot(nc, nrmBuf[ni]) < creaseDot {
						edges[idx] = true
						break
					}
				}
			}
		}
		for i, isEdge := range edges {
			if isEdge {
				linFB[i][0] = float64(linFB[i][0] * 0.12)
				linFB[i][1] = float64(linFB[i][1] * 0.12)
				linFB[i][2] = float64(linFB[i][2] * 0.12)
			}
		}
	}

	return linFB, zbuf, idbuf, drawn, imgDirect
}

func objectIDColor(id int32) (uint8, uint8, uint8) {
	h := uint32(id+1) * 2654435761
	r := uint8(64 + ((h >> 16) & 0xbf))
	g := uint8(64 + ((h >> 8) & 0xbf))
	b := uint8(64 + (h & 0xbf))
	return r, g, b
}

func rasterizeTriLinear(
	img *kimage.RGBA8,
	linFB [][3]float64,
	zbuf []float64,
	idbuf []int32,
	nrmBuf []mesh.Vec3,
	w, h int,
	a, b, c clipVert,
	mat materialState,
	nodeID int32,
	mode Mode,
	vp viewProj,
	keyDir, fillDir, rimDir mesh.Vec3,
	transparentPass bool,
) {
	if a.clip[3] <= 1e-6 || b.clip[3] <= 1e-6 || c.clip[3] <= 1e-6 {
		return
	}
	invWa, invWb, invWc := 1.0/a.clip[3], 1.0/b.clip[3], 1.0/c.clip[3]
	ax := float64((float64(a.clip[0]*invWa) + 1) * 0.5 * float64(w))
	ay := float64((1 - float64(a.clip[1]*invWa)) * 0.5 * float64(h))
	bx := float64((float64(b.clip[0]*invWb) + 1) * 0.5 * float64(w))
	by := float64((1 - float64(b.clip[1]*invWb)) * 0.5 * float64(h))
	cx := float64((float64(c.clip[0]*invWc) + 1) * 0.5 * float64(w))
	cy := float64((1 - float64(c.clip[1]*invWc)) * 0.5 * float64(h))

	// Signed screen area (Y goes downward, so CCW in NDC has area < 0).
	area := float64((bx-ax)*(cy-ay)) - float64((by-ay)*(cx-ax))
	if math.Abs(area) < 1e-9 {
		return
	}
	backFacing := area > 0
	if backFacing && !mat.doubleSided {
		return
	}
	if backFacing {
		b, c = c, b
		bx, cx = cx, bx
		by, cy = cy, by
		invWb, invWc = invWc, invWb
		area = -area
	}
	invArea := 1.0 / area // negative, matching edge sign

	minX := max(0, int(math.Floor(min(ax, min(bx, cx)))))
	maxX := min(w-1, int(math.Ceil(max(ax, max(bx, cx)))))
	minY := max(0, int(math.Floor(min(ay, min(by, cy)))))
	maxY := min(h-1, int(math.Ceil(max(ay, max(by, cy)))))
	if minX > maxX || minY > maxY {
		return
	}

	// Linear eye-depth values for perspective-correct depth interpolation.
	za := -mat4Point(vp.view, a.world)[2]
	zb := -mat4Point(vp.view, b.world)[2]
	zc := -mat4Point(vp.view, c.world)[2]
	depthSpan := vp.far - vp.near
	if depthSpan < 1e-6 {
		depthSpan = 1.0
	}

	// Top-left edge fill rule (screen Y increases downward, CCW area < 0):
	// an edge p0->p1 owns pixels lying exactly on it iff it goes downward (y1>y0)
	// or horizontally leftward (y1==y0 && x1<x0), preventing double-shading along
	// shared diagonals in transparent passes!
	tl0 := (cy > by) || (cy == by && cx < bx) // edge b->c
	tl1 := (ay > cy) || (ay == cy && ax < cx) // edge c->a
	tl2 := (by > ay) || (by == ay && bx < ax) // edge a->b

	for py := minY; py <= maxY; py++ {
		sy := float64(py) + 0.5
		for px := minX; px <= maxX; px++ {
			sx := float64(px) + 0.5
			e0 := float64((cx-bx)*(sy-by)) - float64((cy-by)*(sx-bx))
			e1 := float64((ax-cx)*(sy-cy)) - float64((ay-cy)*(sx-cx))
			e2 := float64((bx-ax)*(sy-ay)) - float64((by-ay)*(sx-ax))
			if e0 > 0 || (e0 == 0 && !tl0) || e1 > 0 || (e1 == 0 && !tl1) || e2 > 0 || (e2 == 0 && !tl2) {
				continue
			}
			l0 := float64(e0 * invArea)
			l1 := float64(e1 * invArea)
			l2 := float64(e2 * invArea)

			invW := float64(l0*invWa) + float64(l1*invWb) + float64(l2*invWc)
			if invW <= 1e-12 {
				continue
			}
			wCorr := 1.0 / invW
			w0 := float64(float64(l0*invWa) * wCorr)
			w1 := float64(float64(l1*invWb) * wCorr)
			w2 := float64(float64(l2*invWc) * wCorr)

			eyeZ := float64(w0*za) + float64(w1*zb) + float64(w2*zc)
			if eyeZ <= 0 {
				continue
			}
			idx := py*w + px
			if eyeZ >= zbuf[idx] {
				continue
			}

			// Evaluate base color & alpha BEFORE any depth/silhouette/ID write so
			// ALPHA_MASK cutoffs and zero-alpha BLEND fragments discard consistently
			// across ALL modes!
			albedo := mat.baseColor
			if mat.tex != nil && (mat.alphaMask || mat.alphaBlend || (mode != ModeSilhouette && mode != ModeDepth && mode != ModeNormal && mode != ModeObjectID)) {
				u := float64(w0*a.uv[0]) + float64(w1*b.uv[0]) + float64(w2*c.uv[0])
				v := float64(w0*a.uv[1]) + float64(w1*b.uv[1]) + float64(w2*c.uv[1])
				ts := mat.tex.sampleLinear(u, v)
				albedo[0] = float64(albedo[0] * ts[0])
				albedo[1] = float64(albedo[1] * ts[1])
				albedo[2] = float64(albedo[2] * ts[2])
				albedo[3] = float64(albedo[3] * ts[3])
			}
			if mat.alphaMask && albedo[3] < mat.alphaCutoff {
				continue
			}
			if transparentPass && albedo[3] <= 1e-6 {
				continue
			}

			if mode == ModeSilhouette {
				if !transparentPass {
					zbuf[idx] = eyeZ
					idbuf[idx] = nodeID
				}
				setPix(img, px, py, 255, 255, 255, 255)
				continue
			}

			if mode == ModeDepth {
				if !transparentPass {
					zbuf[idx] = eyeZ
					idbuf[idx] = nodeID
				}
				t := 1.0 - (eyeZ-vp.near)/depthSpan
				if t < 0 {
					t = 0
				} else if t > 1 {
					t = 1
				}
				v := uint8(math.RoundToEven(float64(t * 255)))
				setPix(img, px, py, v, v, v, 255)
				continue
			}

			if mode == ModeObjectID {
				if !transparentPass {
					zbuf[idx] = eyeZ
					idbuf[idx] = nodeID
				}
				r8, g8, b8 := objectIDColor(nodeID)
				setPix(img, px, py, r8, g8, b8, 255)
				continue
			}

			n := unitOr(mesh.Vec3{
				float64(w0*a.nrm[0]) + float64(w1*b.nrm[0]) + float64(w2*c.nrm[0]),
				float64(w0*a.nrm[1]) + float64(w1*b.nrm[1]) + float64(w2*c.nrm[1]),
				float64(w0*a.nrm[2]) + float64(w1*b.nrm[2]) + float64(w2*c.nrm[2]),
			}, mesh.Vec3{0, 1, 0})
			if backFacing {
				n = mesh.Scale(n, -1)
			}

			if mode == ModeNormal {
				if !transparentPass {
					zbuf[idx] = eyeZ
					idbuf[idx] = nodeID
				}
				r := uint8(math.RoundToEven(float64((float64(n[0]*0.5) + 0.5) * 255)))
				g := uint8(math.RoundToEven(float64((float64(n[1]*0.5) + 0.5) * 255)))
				bl := uint8(math.RoundToEven(float64((float64(n[2]*0.5) + 0.5) * 255)))
				setPix(img, px, py, r, g, bl, 255)
				continue
			}

			wp := mesh.Vec3{
				float64(w0*a.world[0]) + float64(w1*b.world[0]) + float64(w2*c.world[0]),
				float64(w0*a.world[1]) + float64(w1*b.world[1]) + float64(w2*c.world[1]),
				float64(w0*a.world[2]) + float64(w1*b.world[2]) + float64(w2*c.world[2]),
			}
			viewDir := unitOr(mesh.Sub(vp.eye, wp), mesh.Vec3{0, 0, 1})

			// Studio lighting in linear light.
			ndKey := max(0.0, mesh.Dot(n, keyDir))
			ndFill := max(0.0, mesh.Dot(n, fillDir))
			ndRim := max(0.0, mesh.Dot(n, rimDir))
			hemi := float64(n[1]*0.5) + 0.5
			amb := 0.16 + float64(hemi*0.18)

			diffScale := 1.0 - float64(mat.metallic*0.75)
			diffLight := amb + float64(ndKey*0.88) + float64(ndFill*0.32) + float64(ndRim*0.16)

			halfV := unitOr(mesh.Add(keyDir, viewDir), keyDir)
			ndh := max(0.0, mesh.Dot(n, halfV))
			rough := min(max(mat.roughness, 0.08), 1.0)
			specPow := 2.0 + float64(float64((1.0-rough)*(1.0-rough))*96.0)
			specTerm := detPow(ndh, specPow)
			specAmt := float64(specTerm * (0.04 + float64(mat.metallic*0.75)) * (1.1 - float64(rough*0.85)))

			var lin [3]float64
			for ch := 0; ch < 3; ch++ {
				specColor := (1.0 - mat.metallic) + float64(mat.metallic*albedo[ch])
				lin[ch] = float64(float64(albedo[ch]*diffScale)*diffLight) + float64(specColor*specAmt) + mat.emissive[ch]
			}

			if mode == ModeWireframe {
				b0 := float64(w0*a.bary[0]) + float64(w1*b.bary[0]) + float64(w2*c.bary[0])
				b1 := float64(w0*a.bary[1]) + float64(w1*b.bary[1]) + float64(w2*c.bary[1])
				b2 := float64(w0*a.bary[2]) + float64(w1*b.bary[2]) + float64(w2*c.bary[2])
				if min(b0, min(b1, b2)) < 0.045 {
					lin[0] = float64(lin[0] * 0.18)
					lin[1] = float64(lin[1] * 0.18)
					lin[2] = float64(lin[2] * 0.18)
				}
			}

			// Composite in un-tonemapped scene-linear radiance; Reinhard tone-mapping
			// is applied ONCE at final resolve (after alpha compositing and 2x2 SSAA).
			if transparentPass {
				al := min(max(albedo[3], 0.0), 1.0)
				invAl := 1.0 - al
				dst := linFB[idx]
				linFB[idx] = [3]float64{
					float64(lin[0]*al) + float64(dst[0]*invAl),
					float64(lin[1]*al) + float64(dst[1]*invAl),
					float64(lin[2]*al) + float64(dst[2]*invAl),
				}
				// Transparent pass does NOT overwrite opaque zbuf.
			} else {
				linFB[idx] = lin
				zbuf[idx] = eyeZ
				idbuf[idx] = nodeID
				if nrmBuf != nil {
					nrmBuf[idx] = n
				}
			}
		}
	}
}

// detPow computes x^p for x in [0, 1] and p >= 0 deterministically without
// math.Pow by integer squaring plus linear interpolation on the fractional part.
func detPow(x, p float64) float64 {
	if x <= 0 {
		return 0
	}
	if x >= 1 || p <= 0 {
		return 1
	}
	n := int(p)
	frac := p - float64(n)
	res := 1.0
	base := x
	k := n
	for k > 0 {
		if k&1 == 1 {
			res = float64(res * base)
		}
		base = float64(base * base)
		k >>= 1
	}
	if frac > 0 {
		// x^frac approximated cleanly by 1 + frac*(x-1) (exact at 0 and 1, monotonic).
		res = float64(res * (1.0 + float64(frac*(x-1.0))))
	}
	return res
}

// tonemapToSRGB8 applies Reinhard display tone-mapping once on resolved
// scene-linear radiance and converts deterministically to an sRGB byte.
func tonemapToSRGB8(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	return linearToSRGB8(v / (1.0 + float64(v*0.25)))
}

// linearToSRGB8 converts a linear [0, 1] value to sRGB byte deterministically
// using binary search over pbrcolor.Linear (exact inverse of sRGB LUT, zero math.Pow).
func linearToSRGB8(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 255
	}
	lo, hi := 0, 255
	for lo < hi {
		mid := (lo + hi) / 2
		if pbrcolor.Linear(uint8(mid)) < v {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo > 0 && v-pbrcolor.Linear(uint8(lo-1)) < pbrcolor.Linear(uint8(lo))-v {
		return uint8(lo - 1)
	}
	return uint8(lo)
}

func setPix(img *kimage.RGBA8, x, y int, r, g, b, a uint8) {
	if x < 0 || x >= img.W || y < 0 || y >= img.H {
		return
	}
	off := 4 * (y*img.W + x)
	img.Pix[off] = r
	img.Pix[off+1] = g
	img.Pix[off+2] = b
	img.Pix[off+3] = a
}
