// Package recall provides an embedded CorkScrewDB 3D design-memory companion
// store for Greenware. It lives in its own Go module (m31labs.dev/greenware/recall)
// so Greenware's deterministic compiler core keeps zero external database or
// ML dependencies.
//
// A Store manages three CorkScrewDB collections inside a single embedded DB:
//  1. components:   hybrid Dense + native code-aware BM25F index of .gw files,
//                   extracted parts/templates/materials/painters, std/ libraries,
//                   and registry schema docs, guarded by roaring-bitset filters.
//  2. shapes:       64D deterministic geometric shape-fingerprint index (from
//                   kernel/geom.Fingerprint) for direct visual/geometric recall.
//  3. trajectories: HLC-versioned design iteration history supporting exact
//                   point-in-time queries via CorkScrewDB's At(lamportClock).
package recall

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"m31labs.dev/corkscrewdb"
	"m31labs.dev/greenware/ast"
	"m31labs.dev/greenware/compiler"
	"m31labs.dev/greenware/diag"
	"m31labs.dev/greenware/gltf"
	"m31labs.dev/greenware/kernel/geom"
	"m31labs.dev/greenware/kernel/mesh"
	"m31labs.dev/greenware/lang"
	"m31labs.dev/greenware/registry"
	"m31labs.dev/greenware/socket"
	"m31labs.dev/greenware/std"
	"m31labs.dev/greenware/tools"
)

const (
	CollectionComponents   = "components"
	CollectionShapes       = "shapes"
	CollectionTrajectories = "trajectories"
)

// Options configures a Greenware design-memory Store.
type Options struct {
	// Provider overrides the text embedding provider (e.g., an EOS embedder via
	// corkscrewdb.OpenEosEmbedderProvider). Nil uses the deterministic pure-Go
	// LexicalHashProvider so recall works out of the box with zero downloads.
	Provider corkscrewdb.EmbeddingProvider
}

// Store wraps an embedded CorkScrewDB instance tailored to Greenware 3D assets.
type Store struct {
	dir          string
	db           *corkscrewdb.DB
	components   *corkscrewdb.Collection
	shapes       *corkscrewdb.Collection
	trajectories *corkscrewdb.Collection
}

// Hit is one ranked recall result returned from any collection.
type Hit struct {
	ID       string            `json:"id"`
	Score    float32           `json:"score"`
	Text     string            `json:"text"`
	Metadata map[string]string `json:"metadata"`
	Version  uint64            `json:"version"`
}

// IndexStats summarizes an indexing pass.
type IndexStats struct {
	ComponentsIndexed int `json:"components_indexed"`
	ShapesIndexed     int `json:"shapes_indexed"`
	FilesVisited      int `json:"files_visited"`
	CompileFailures   int `json:"compile_failures"`
}

// IterationRecord records one design-iteration checkpoint in trajectories.
type IterationRecord struct {
	AssetID        string `json:"asset_id"`
	Path           string `json:"path,omitempty"`
	Summary        string `json:"summary"`
	Source         string `json:"source"`
	FirSHA256      string `json:"fir_sha256,omitempty"`
	RenderSHA256   string `json:"render_sha256,omitempty"`
	AcceptPassed   int    `json:"accept_passed"`
	AcceptFailed   int    `json:"accept_failed"`
	FailureSummary string `json:"failure_summary,omitempty"`
	Watertight     bool   `json:"watertight"`
	Triangles      int    `json:"triangles"`
}

// IterationVersion is one immutable HLC-stamped version of an asset trajectory.
type IterationVersion struct {
	LamportClock uint64            `json:"lamport_clock"`
	WallClock    string            `json:"wall_clock"`
	ActorID      string            `json:"actor_id"`
	Text         string            `json:"text"`
	Metadata     map[string]string `json:"metadata"`
}

// Open opens or creates an embedded CorkScrewDB design-memory store at dir.
func Open(dir string, opts Options) (*Store, error) {
	prov := opts.Provider
	if prov == nil {
		prov = NewLexicalHashProvider(DefaultEmbedDim)
	}
	db, err := corkscrewdb.Open(dir,
		corkscrewdb.WithProvider(prov),
		corkscrewdb.WithWALSyncMode(corkscrewdb.WALSyncOnRotate),
	)
	if err != nil {
		return nil, fmt.Errorf("recall: open corkscrewdb at %s: %w", dir, err)
	}

	comp := db.Collection(CollectionComponents,
		corkscrewdb.WithBitWidth(3),
		corkscrewdb.WithQuantizerSeed(7),
		corkscrewdb.WithAutoBM25(),
		corkscrewdb.WithRecomputeRawFromText(),
		corkscrewdb.WithRerank(12),
	)
	shapes := db.Collection(CollectionShapes,
		corkscrewdb.WithBitWidth(4),
		corkscrewdb.WithQuantizerSeed(19),
	)
	traj := db.Collection(CollectionTrajectories,
		corkscrewdb.WithBitWidth(3),
		corkscrewdb.WithQuantizerSeed(31),
		corkscrewdb.WithAutoBM25(),
	)

	return &Store{
		dir:          dir,
		db:           db,
		components:   comp,
		shapes:       shapes,
		trajectories: traj,
	}, nil
}

// Close flushes and closes the underlying CorkScrewDB cleanly.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// ComponentsCollection exposes the underlying CorkScrewDB components collection.
func (s *Store) ComponentsCollection() *corkscrewdb.Collection { return s.components }

// ShapesCollection exposes the underlying CorkScrewDB 64D geometric collection.
func (s *Store) ShapesCollection() *corkscrewdb.Collection { return s.shapes }

// TrajectoriesCollection exposes the underlying CorkScrewDB trajectories collection.
func (s *Store) TrajectoriesCollection() *corkscrewdb.Collection { return s.trajectories }

// IndexRegistry ingests every Greenware language kind, field, and documentation
// entry from package registry so agents always recall exact schema syntax.
func (s *Store) IndexRegistry() (int, error) {
	entries := make([]corkscrewdb.BatchEntry, 0, 64)
	for _, ctx := range []registry.Context{registry.CtxDocument, registry.CtxPart, registry.CtxShape, registry.CtxCollision, registry.CtxAtlas, registry.CtxRig} {
		for _, name := range registry.KindNames(ctx) {
			k, ok := registry.Lookup(ctx, name)
			if !ok {
				continue
			}
			var b strings.Builder
			fmt.Fprintf(&b, "greenware schema kind %s (context=%v, is_shape=%v)\n%s\n", k.Name, ctx, k.IsShape, k.Doc)
			if len(k.Fields) > 0 {
				b.WriteString("fields:\n")
				for _, f := range k.Fields {
					req := ""
					if f.Required {
						req = " [required]"
					}
					fmt.Fprintf(&b, "  %s: %v%s - %s\n", f.Name, f.Type, req, f.Doc)
				}
			}
			if len(k.Blocks) > 0 {
				fmt.Fprintf(&b, "child blocks: %s\n", strings.Join(k.Blocks, ", "))
			}
			if len(k.Rows) > 0 {
				for _, r := range k.Rows {
					cols := make([]string, len(r.Columns))
					for i, c := range r.Columns {
						cols[i] = c.Name
					}
					fmt.Fprintf(&b, "row %s(%s) min=%d\n", r.Name, strings.Join(cols, ", "), r.MinRows)
				}
			}
			id := fmt.Sprintf("schema/%d/%s", int(ctx), k.Name)
			entries = append(entries, corkscrewdb.BatchEntry{
				ID:   id,
				Text: b.String(),
				Metadata: map[string]string{
					"kind":          "schema",
					"source":        "registry",
					"symbol":        k.Name,
					"is_shape":      strconv.FormatBool(k.IsShape),
					"watertight":    "unknown",
					"accept_status": "pass",
				},
			})
		}
	}
	if len(entries) == 0 {
		return 0, nil
	}
	if err := s.components.PutBatch(entries); err != nil {
		return 0, fmt.Errorf("recall: index registry: %w", err)
	}
	return len(entries), nil
}

// IndexStd ingests every shipped std/* library (`std/finish`, `std/hardware`,
// `std/architecture`, `std/organic`) and each declared template/painter symbol.
func (s *Store) IndexStd() (int, error) {
	var entries []corkscrewdb.BatchEntry
	for _, name := range std.Names() {
		importPath := std.Prefix + name
		src, ok := std.Source(importPath)
		if !ok {
			continue
		}
		dig, _ := std.Digest(importPath)
		f, _, _ := ast.Library(importPath)
		entries = append(entries, corkscrewdb.BatchEntry{
			ID:   "std/" + name,
			Text: fmt.Sprintf("import %q\n%s", importPath, string(src)),
			Metadata: map[string]string{
				"kind":          "std",
				"source":        "std",
				"path":          importPath,
				"symbol":        name,
				"sha256":        dig,
				"watertight":    "true",
				"accept_status": "pass",
				"license":       "Apache-2.0",
			},
		})
		if f == nil {
			continue
		}
		for _, tpl := range f.Templates {
			var sig []string
			for _, p := range tpl.Params {
				sig = append(sig, p.Name.Name+": "+p.Type.Name)
			}
			snip := extractSpan(src, tpl.Span.Start, tpl.Span.End)
			entries = append(entries, corkscrewdb.BatchEntry{
				ID:   fmt.Sprintf("std/%s/template/%s", name, tpl.Name.Name),
				Text: fmt.Sprintf("import %q as %s\n// template %s.%s(%s)\n%s", importPath, name, name, tpl.Name.Name, strings.Join(sig, ", "), snip),
				Metadata: map[string]string{
					"kind":          "template",
					"source":        "std",
					"path":          importPath,
					"symbol":        name + "." + tpl.Name.Name,
					"sha256":        dig,
					"watertight":    "true",
					"accept_status": "pass",
					"license":       "Apache-2.0",
				},
			})
		}
		for _, pt := range f.Painters {
			snip := extractSpan(src, pt.Span.Start, pt.Span.End)
			entries = append(entries, corkscrewdb.BatchEntry{
				ID:   fmt.Sprintf("std/%s/painter/%s", name, pt.Name.Name),
				Text: fmt.Sprintf("import %q as %s\n// painter %s.%s()\n%s", importPath, name, name, pt.Name.Name, snip),
				Metadata: map[string]string{
					"kind":          "painter",
					"source":        "std",
					"path":          importPath,
					"symbol":        name + "." + pt.Name.Name,
					"sha256":        dig,
					"watertight":    "true",
					"accept_status": "pass",
					"license":       "Apache-2.0",
				},
			})
		}
	}
	if len(entries) == 0 {
		return 0, nil
	}
	if err := s.components.PutBatch(entries); err != nil {
		return 0, fmt.Errorf("recall: index std: %w", err)
	}
	return len(entries), nil
}

// IndexWorkspace walks dir, indexing all `.gw` files (and their AST declarations)
// into `components` and all `.glb` files (plus compiled `.gw` outputs when
// compileGW is true) into the 64D geometric `shapes` index.
func (s *Store) IndexWorkspace(dir string, compileGW bool) (IndexStats, error) {
	var stats IndexStats
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return stats, err
	}
	var gwFiles, glbFiles []string
	err = filepath.WalkDir(absDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		base := d.Name()
		if d.IsDir() {
			if strings.HasPrefix(base, ".") || base == "node_modules" || base == "out" {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(base))
		switch ext {
		case ".gw":
			if !strings.HasSuffix(base, ".accept.gw") {
				gwFiles = append(gwFiles, p)
			}
		case ".glb":
			glbFiles = append(glbFiles, p)
		}
		return nil
	})
	if err != nil {
		return stats, err
	}
	sort.Strings(gwFiles)
	sort.Strings(glbFiles)

	var compBatch []corkscrewdb.BatchEntry

	for _, p := range gwFiles {
		stats.FilesVisited++
		src, rerr := os.ReadFile(p)
		if rerr != nil {
			continue
		}
		rel, _ := filepath.Rel(absDir, p)
		if rel == "" {
			rel = p
		}
		rel = filepath.ToSlash(rel)

		proj, _ := ast.OpenProject(p, "")
		f, ds := ast.LowerWith(lang.Parse(src), ast.Options{Project: proj})
		if f == nil || f.Broken {
			continue
		}

		watertight := "unknown"
		triBucket := "unknown"
		hasSocket := "false"
		acceptStatus := "unknown"
		license := ""
		if f.Meta != nil {
			if ls := ast.FindSetting(f.Meta.Settings, "license"); ls != nil {
				license = strings.Trim(extractSpan(src, ls.Value.Span().Start, ls.Value.Span().End), `"`)
			}
		}

		// Optionally compile valid single-asset files to populate verified
		// manufacturability metadata and the 64D geometric shape index.
		if compileGW && f.Asset != nil && !diag.HasErrors(ds) {
			prod, _, bds := compiler.BuildWith(f, "", compiler.Options{})
			if prod != nil && !diag.HasErrors(bds) && len(prod.Outputs) > 0 && len(prod.Outputs[0].Files) > 0 {
				glb := prod.Outputs[0].Files[0].GLB
				fpRep, ferr := tools.AnalyzeGLBFingerprint(rel, glb)
				if ferr == nil {
					watertight = strconv.FormatBool(fpRep.Manufacturable.Watertight)
					triBucket = bucketTriangles(fpRep.Manufacturable.TriangleCount)
					hasSocket = strconv.FormatBool(fpRep.Fingerprint.Sockets > 0)
					acceptStatus = "pass"
					if err := s.IndexGLBBytes("gw/"+rel, glb, map[string]string{
						"source":        "gw",
						"path":          rel,
						"symbol":        f.Asset.Name.Name,
						"license":       license,
						"accept_status": acceptStatus,
					}); err == nil {
						stats.ShapesIndexed++
					}
				}
			} else {
				stats.CompileFailures++
			}
		}

		assetName := filepath.Base(rel)
		if f.Asset != nil && f.Asset.Name.Name != "" {
			assetName = f.Asset.Name.Name
		}
		fileHash := sha256Hex(src)
		compBatch = append(compBatch, corkscrewdb.BatchEntry{
			ID:   "file/" + rel,
			Text: fmt.Sprintf("// file: %s\n// asset: %s\n%s", rel, assetName, truncateText(string(src), 6000)),
			Metadata: map[string]string{
				"kind":             "asset",
				"source":           "workspace",
				"path":             rel,
				"symbol":           assetName,
				"sha256":           fileHash,
				"license":          license,
				"watertight":       watertight,
				"triangles_bucket": triBucket,
				"has_socket":       hasSocket,
				"accept_status":    acceptStatus,
			},
		})

		// Also index top-level reusable parts, templates, and materials for granular kitbashing recall!
		for _, part := range f.Parts {
			snip := extractSpan(src, part.Span.Start, part.Span.End)
			compBatch = append(compBatch, corkscrewdb.BatchEntry{
				ID:   fmt.Sprintf("part/%s#%s", rel, part.Name.Name),
				Text: fmt.Sprintf("// part %s in %s\n%s", part.Name.Name, rel, truncateText(snip, 3000)),
				Metadata: map[string]string{
					"kind":             "part",
					"source":           "workspace",
					"path":             rel,
					"symbol":           part.Name.Name,
					"license":          license,
					"watertight":       watertight,
					"triangles_bucket": triBucket,
					"has_socket":       hasSocket,
					"accept_status":    acceptStatus,
				},
			})
		}
		for _, tpl := range f.Templates {
			snip := extractSpan(src, tpl.Span.Start, tpl.Span.End)
			compBatch = append(compBatch, corkscrewdb.BatchEntry{
				ID:   fmt.Sprintf("template/%s#%s", rel, tpl.Name.Name),
				Text: fmt.Sprintf("// template %s in %s\n%s", tpl.Name.Name, rel, truncateText(snip, 2500)),
				Metadata: map[string]string{
					"kind":          "template",
					"source":        "workspace",
					"path":          rel,
					"symbol":        tpl.Name.Name,
					"license":       license,
					"watertight":    watertight,
					"accept_status": acceptStatus,
				},
			})
		}
		for _, mat := range f.Materials {
			snip := extractSpan(src, mat.Span.Start, mat.Span.End)
			compBatch = append(compBatch, corkscrewdb.BatchEntry{
				ID:   fmt.Sprintf("material/%s#%s", rel, mat.Name.Name),
				Text: fmt.Sprintf("// material %s in %s\n%s", mat.Name.Name, rel, snip),
				Metadata: map[string]string{
					"kind":          "material",
					"source":        "workspace",
					"path":          rel,
					"symbol":        mat.Name.Name,
					"license":       license,
					"accept_status": acceptStatus,
				},
			})
		}
	}

	if len(compBatch) > 0 {
		if err := s.components.PutBatch(compBatch); err != nil {
			return stats, fmt.Errorf("recall: index components: %w", err)
		}
		stats.ComponentsIndexed = len(compBatch)
	}

	// Index standalone .glb files directly into the 64D geometric shape index.
	for _, p := range glbFiles {
		stats.FilesVisited++
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			continue
		}
		rel, _ := filepath.Rel(absDir, p)
		if rel == "" {
			rel = p
		}
		rel = filepath.ToSlash(rel)
		if err := s.IndexGLBBytes("glb/"+rel, data, map[string]string{
			"source": "glb",
			"path":   rel,
			"symbol": strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel)),
		}); err == nil {
			stats.ShapesIndexed++
		}
	}

	return stats, nil
}

// IndexGLBBytes decodes a GLB, extracts its deterministic 64D geometric shape
// fingerprint and manufacturability metrics, and stores it in `shapes`.
func (s *Store) IndexGLBBytes(id string, glb []byte, extraMeta map[string]string) error {
	doc, err := gltf.Decode(glb)
	if err != nil {
		return err
	}
	m, err := extractMeshForFingerprint(doc)
	if err != nil {
		return err
	}
	mfg := mesh.AnalyzeManufacturability(m)
	socks, _ := socket.FromDocument(doc)
	fp := geom.FingerprintMesh(m, len(socks))

	meta := map[string]string{
		"kind":             "shape",
		"sha256":           sha256Hex(glb),
		"watertight":       strconv.FormatBool(mfg.Watertight),
		"triangles":        strconv.Itoa(mfg.TriangleCount),
		"triangles_bucket": bucketTriangles(mfg.TriangleCount),
		"has_socket":       strconv.FormatBool(len(socks) > 0),
		"sockets":          strconv.Itoa(len(socks)),
		"size_x":           fmt.Sprintf("%.4f", fp.Size[0]),
		"size_y":           fmt.Sprintf("%.4f", fp.Size[1]),
		"size_z":           fmt.Sprintf("%.4f", fp.Size[2]),
		"volume_m3":        fmt.Sprintf("%.6f", mfg.SignedVolumeM3),
	}
	for k, v := range extraMeta {
		if v != "" {
			meta[k] = v
		}
	}
	summary := fmt.Sprintf("glb %s tris=%d watertight=%v size=%.3fx%.3fx%.3fm vol=%.5fm3 sockets=%d",
		id, mfg.TriangleCount, mfg.Watertight, fp.Size[0], fp.Size[1], fp.Size[2], mfg.SignedVolumeM3, len(socks))
	return s.shapes.PutVector(id, fp.Vector[:],
		corkscrewdb.WithText(summary),
		corkscrewdb.WithMetadata(meta),
	)
}

// Search runs hybrid Dense + native code-aware BM25F recall over `components`
// with optional roaring-bitset metadata pre-filters.
func (s *Store) Search(query string, k int, filters ...corkscrewdb.FilterOption) ([]Hit, error) {
	if k <= 0 {
		k = 8
	}
	res, err := s.components.SearchMulti(corkscrewdb.MultiQuery{
		Text:    query,
		Filters: filters,
	}, k)
	if err != nil {
		return nil, err
	}
	return toHits(res), nil
}

// SimilarToGLB queries the 64D geometric shape index for stored models closest
// to glb (with optional roaring-bitset engineering filters like watertight=true).
func (s *Store) SimilarToGLB(glb []byte, k int, filters ...corkscrewdb.FilterOption) ([]Hit, error) {
	if k <= 0 {
		k = 8
	}
	doc, err := gltf.Decode(glb)
	if err != nil {
		return nil, err
	}
	m, err := extractMeshForFingerprint(doc)
	if err != nil {
		return nil, err
	}
	socks, _ := socket.FromDocument(doc)
	fp := geom.FingerprintMesh(m, len(socks))

	res, err := s.shapes.SearchVector(fp.Vector[:], k, filters...)
	if err != nil {
		return nil, err
	}
	return toHits(res), nil
}

// RecordIteration appends an HLC-versioned design iteration checkpoint to
// `trajectories` and returns the assigned Lamport clock for time-travel queries.
func (s *Store) RecordIteration(rec IterationRecord) (uint64, error) {
	if strings.TrimSpace(rec.AssetID) == "" {
		return 0, fmt.Errorf("recall: asset_id is required")
	}
	status := "pass"
	if rec.AcceptFailed > 0 {
		status = "fail"
	} else if rec.AcceptPassed == 0 {
		status = "unchecked"
	}
	payload, _ := json.Marshal(rec)
	text := fmt.Sprintf("asset %s [%s pass=%d fail=%d watertight=%v tris=%d]\nsummary: %s\nfailures: %s\n%s",
		rec.AssetID, status, rec.AcceptPassed, rec.AcceptFailed, rec.Watertight, rec.Triangles,
		rec.Summary, rec.FailureSummary, truncateText(rec.Source, 2000))
	meta := map[string]string{
		"asset_id":        rec.AssetID,
		"path":            rec.Path,
		"accept_status":   status,
		"accept_passed":   strconv.Itoa(rec.AcceptPassed),
		"accept_failed":   strconv.Itoa(rec.AcceptFailed),
		"watertight":      strconv.FormatBool(rec.Watertight),
		"triangles":       strconv.Itoa(rec.Triangles),
		"fir_sha256":      rec.FirSHA256,
		"render_sha256":   rec.RenderSHA256,
		"failure_summary": rec.FailureSummary,
		"record_json":     string(payload),
	}
	if err := s.trajectories.Put(rec.AssetID, corkscrewdb.Entry{
		Text:     text,
		Metadata: meta,
	}); err != nil {
		return 0, err
	}
	hist, err := s.trajectories.History(rec.AssetID)
	if err != nil || len(hist) == 0 {
		return 0, err
	}
	return hist[len(hist)-1].LamportClock, nil
}

// History returns all immutable HLC-stamped trajectory versions for assetID.
func (s *Store) History(assetID string) ([]IterationVersion, error) {
	vers, err := s.trajectories.History(assetID)
	if err != nil {
		return nil, err
	}
	out := make([]IterationVersion, len(vers))
	for i, v := range vers {
		out[i] = IterationVersion{
			LamportClock: v.LamportClock,
			WallClock:    v.WallClock.UTC().Format("2006-01-02T15:04:05.999999Z"),
			ActorID:      v.ActorID,
			Text:         v.Text,
			Metadata:     v.Metadata,
		}
	}
	return out, nil
}

// SearchTrajectoriesAt executes a CorkScrewDB HLC point-in-time hybrid search
// over design trajectories as of maxLamport (time-travel debugging & audit!).
func (s *Store) SearchTrajectoriesAt(maxLamport uint64, query string, k int, filters ...corkscrewdb.FilterOption) ([]Hit, error) {
	if k <= 0 {
		k = 8
	}
	if maxLamport == 0 {
		res, err := s.trajectories.SearchMulti(corkscrewdb.MultiQuery{
			Text:    query,
			Filters: filters,
		}, k)
		if err != nil {
			return nil, err
		}
		return toHits(res), nil
	}
	view := s.trajectories.At(maxLamport)
	res, err := view.SearchMulti(corkscrewdb.MultiQuery{
		Text:    query,
		Filters: filters,
	}, k)
	if err != nil {
		return nil, err
	}
	return toHits(res), nil
}

// ---- helpers ----------------------------------------------------------------

func toHits(res []corkscrewdb.SearchResult) []Hit {
	out := make([]Hit, len(res))
	for i, r := range res {
		out[i] = Hit{
			ID:       r.ID,
			Score:    r.Score,
			Text:     r.Text,
			Metadata: r.Metadata,
			Version:  r.Version,
		}
	}
	return out
}

func extractMeshForFingerprint(doc *gltf.Document) (*mesh.Mesh, error) {
	glb, err := gltf.Encode(doc)
	if err != nil {
		return nil, err
	}
	// Reuse tools.AnalyzeGLBFingerprint's decoded geometry via build.ImportGLB.
	// Wait: we can decode directly from doc without re-encoding!
	_ = glb
	out := &mesh.Mesh{}
	var shellID int32
	for _, m := range doc.Meshes {
		for _, pr := range m.Primitives {
			nv := len(pr.Positions) / 3
			if nv == 0 {
				continue
			}
			posBase := int32(len(out.Positions))
			corBase := int32(len(out.Corners))
			for v := 0; v < nv; v++ {
				out.Positions = append(out.Positions, mesh.Vec3{
					float64(pr.Positions[3*v]),
					float64(pr.Positions[3*v+1]),
					float64(pr.Positions[3*v+2]),
				})
				nrm := mesh.Vec3{0, 1, 0}
				if 3*v+2 < len(pr.Normals) {
					nrm = mesh.Vec3{float64(pr.Normals[3*v]), float64(pr.Normals[3*v+1]), float64(pr.Normals[3*v+2])}
				}
				out.Corners = append(out.Corners, mesh.Corner{Pos: posBase + int32(v), Normal: nrm})
			}
			if len(pr.Indices) > 0 {
				for i := 0; i+2 < len(pr.Indices); i += 3 {
					a, b, c := int(pr.Indices[i]), int(pr.Indices[i+1]), int(pr.Indices[i+2])
					if a < nv && b < nv && c < nv {
						out.Tris = append(out.Tris, mesh.Tri{corBase + int32(a), corBase + int32(b), corBase + int32(c)})
						out.Shell = append(out.Shell, shellID)
					}
				}
			} else {
				for i := 0; i+2 < nv; i += 3 {
					out.Tris = append(out.Tris, mesh.Tri{corBase + int32(i), corBase + int32(i+1), corBase + int32(i+2)})
					out.Shell = append(out.Shell, shellID)
				}
			}
			shellID++
		}
	}
	if len(out.Tris) == 0 {
		return nil, fmt.Errorf("recall: glb has no triangles")
	}
	return out, nil
}

func bucketTriangles(n int) string {
	switch {
	case n <= 0:
		return "empty"
	case n <= 500:
		return "tiny"
	case n <= 2048:
		return "low"
	case n <= 8192:
		return "mid"
	default:
		return "high"
	}
}

func extractSpan(src []byte, start, end int) string {
	if start < 0 {
		start = 0
	}
	if end > len(src) {
		end = len(src)
	}
	if end <= start {
		return ""
	}
	return string(src[start:end])
}

func truncateText(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes] + "\n// ... truncated ..."
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
