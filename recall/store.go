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
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"m31labs.dev/corkscrewdb"
	"m31labs.dev/greenware/accept"
	"m31labs.dev/greenware/ast"
	"m31labs.dev/greenware/compiler"
	"m31labs.dev/greenware/diag"
	"m31labs.dev/greenware/gltf"
	"m31labs.dev/greenware/kernel/build"
	"m31labs.dev/greenware/kernel/geom"
	"m31labs.dev/greenware/kernel/mesh"
	"m31labs.dev/greenware/lang"
	"m31labs.dev/greenware/registry"
	"m31labs.dev/greenware/socket"
	"m31labs.dev/greenware/std"
	"m31labs.dev/greenware/tools"
)

const (
	CollectionComponents     = "components"
	CollectionShapes         = "shapes"
	CollectionAssemblyShapes = "assembly_shapes"
	CollectionTrajectories   = "trajectories"
	CollectionRelations      = "relations"
	CollectionRepairs        = "repairs"

	// EvidenceVersion marks records verified under the honest multi-output
	// acceptance contract (P0.4/P1.4) so legacy pre-v2 fabricated passes never
	// match RequireAcceptPass queries.
	EvidenceVersion = "2"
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
	dir            string
	db             *corkscrewdb.DB
	components     *corkscrewdb.Collection
	shapes         *corkscrewdb.Collection
	assemblyShapes *corkscrewdb.Collection
	trajectories   *corkscrewdb.Collection
	relations      *corkscrewdb.Collection
	repairs        *corkscrewdb.Collection
	trajMu         sync.Mutex
	indexMu        sync.Mutex
}

// AssemblyMatch is one winning-child assembly hit from SearchAssembliesByPartGLB.
type AssemblyMatch struct {
	AssemblyID    string            `json:"assembly_id"`
	Score         float32           `json:"score"`
	Text          string            `json:"text"`
	Metadata      map[string]string `json:"metadata"`
	WinningPartID string            `json:"winning_part_id"`
	PartScore     float32           `json:"part_score"`
	PartMetadata  map[string]string `json:"part_metadata"`
}

// Relation represents a versioned directed engineering graph edge stored in
// `relations` (e.g. instance_of, uses_template, mates_with, fixed_by, contains_part).
type Relation struct {
	Subject   string            `json:"subject"`
	Predicate string            `json:"predicate"`
	Object    string            `json:"object"`
	Metadata  map[string]string `json:"metadata,omitempty"`
}

// FailureRepairRecord indexes a verified failure-to-repair precedent linking an
// assertion/witness failure to its verified `.gw` fix so Copilot, Studio, and
// the parametric repair solver can retrieve project-scoped working repairs
// idempotently from CorkScrewDB.
type FailureRepairRecord struct {
	ID                 string  `json:"id"`
	ProjectID          string  `json:"project_id,omitempty"`
	AssetID            string  `json:"asset_id"`
	AssetPath          string  `json:"asset_path,omitempty"`
	AssertionID        string  `json:"assertion_id,omitempty"`
	Assertion          string  `json:"assertion"`
	FailureCode        string  `json:"failure_code,omitempty"`
	WitnessSummary     string  `json:"witness_summary"`
	OffendingParts     string  `json:"offending_parts,omitempty"`
	ParamName          string  `json:"param_name,omitempty"`
	OldValue           float64 `json:"old_value,omitempty"`
	NewValue           float64 `json:"new_value,omitempty"`
	Unit               string  `json:"unit,omitempty"`
	BeforeMeasured     float64 `json:"before_measured,omitempty"`
	AfterMeasured      float64 `json:"after_measured,omitempty"`
	Threshold          float64 `json:"threshold,omitempty"`
	BaseSourceSHA      string  `json:"base_source_sha,omitempty"`
	AcceptSHA          string  `json:"accept_sha,omitempty"`
	DependencyDigest   string  `json:"dependency_digest,omitempty"`
	CandidateSourceSHA string  `json:"candidate_source_sha,omitempty"`
	ProductMatrixJSON  string  `json:"product_matrix_json,omitempty"`
	RepairSummary      string  `json:"repair_summary"`
	RepairPatch        string  `json:"repair_patch"`
	VerifiedPass       bool    `json:"verified_pass"`
}

// RepairSearchOptions configures project-scoped, self-excluding repair recall.
type RepairSearchOptions struct {
	Query           string
	ProjectID       string
	Assertion       string
	AssertionID     string
	ParamName       string
	VerifiedOnly    bool
	ExcludeAssetIDs []string
	ExcludeSHAs     []string
	Limit           int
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
	ProjectID      string `json:"project_id,omitempty"`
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

// ProjectID computes a stable, symlink-resolved 16-hex project identity for root
// so multiple projects sharing one CorkScrewDB never collide or overwrite each other.
func ProjectID(root string) string {
	abs, err := filepath.Abs(root)
	if err != nil {
		abs = root
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return sha256Hex([]byte(filepath.Clean(abs)))[:16]
}

// TrajectoryKey returns the project-namespaced trajectory key for (projectID, assetID).
func TrajectoryKey(projectID, assetID string) string {
	if strings.TrimSpace(projectID) != "" {
		return projectID + "/" + assetID
	}
	return assetID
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
		corkscrewdb.WithSparse(),
		corkscrewdb.WithRecomputeRawFromText(),
		corkscrewdb.WithRerank(12),
	)
	shapes := db.Collection(CollectionShapes,
		corkscrewdb.WithBitWidth(4),
		corkscrewdb.WithQuantizerSeed(19),
		corkscrewdb.WithRerank(16),
	)
	// Dedicated local flat quantized_only multi-vector collection for assembly -> part recall.
	assemblyShapes := db.Collection(CollectionAssemblyShapes,
		corkscrewdb.WithBitWidth(4),
		corkscrewdb.WithQuantizerSeed(23),
	)
	traj := db.Collection(CollectionTrajectories,
		corkscrewdb.WithBitWidth(3),
		corkscrewdb.WithQuantizerSeed(31),
		corkscrewdb.WithAutoBM25(),
	)
	rels := db.Collection(CollectionRelations,
		corkscrewdb.WithBitWidth(3),
		corkscrewdb.WithQuantizerSeed(41),
		corkscrewdb.WithAutoBM25(),
	)
	repairs := db.Collection(CollectionRepairs,
		corkscrewdb.WithBitWidth(3),
		corkscrewdb.WithQuantizerSeed(53),
		corkscrewdb.WithAutoBM25(),
		corkscrewdb.WithSparse(),
	)

	return &Store{
		dir:            dir,
		db:             db,
		components:     comp,
		shapes:         shapes,
		assemblyShapes: assemblyShapes,
		trajectories:   traj,
		relations:      rels,
		repairs:        repairs,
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
			txt := b.String()
			entries = append(entries, corkscrewdb.BatchEntry{
				ID:     id,
				Text:   txt,
				Sparse: SparseEncode(txt),
				Metadata: map[string]string{
					"kind":             "schema",
					"source":           "registry",
					"symbol":           k.Name,
					"is_shape":         strconv.FormatBool(k.IsShape),
					"watertight":       "unknown",
					"accept_status":    "pass",
					"evidence_version": EvidenceVersion,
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
				"kind":               "std",
				"source":             "std",
				"path":               importPath,
				"symbol":             name,
				"sha256":             dig,
				"watertight":         "unchecked",
				"accept_status":      "unchecked",
				"verification_scope": "library",
				"license":            "Apache-2.0",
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
					"kind":               "template",
					"source":             "std",
					"path":               importPath,
					"symbol":             name + "." + tpl.Name.Name,
					"sha256":             dig,
					"watertight":         "unchecked",
					"accept_status":      "unchecked",
					"verification_scope": "template",
					"license":            "Apache-2.0",
				},
			})
		}
		for _, pt := range f.Painters {
			snip := extractSpan(src, pt.Span.Start, pt.Span.End)
			entries = append(entries, corkscrewdb.BatchEntry{
				ID:   fmt.Sprintf("std/%s/painter/%s", name, pt.Name.Name),
				Text: fmt.Sprintf("import %q as %s\n// painter %s.%s()\n%s", importPath, name, name, pt.Name.Name, snip),
				Metadata: map[string]string{
					"kind":               "painter",
					"source":             "std",
					"path":               importPath,
					"symbol":             name + "." + pt.Name.Name,
					"sha256":             dig,
					"watertight":         "unchecked",
					"accept_status":      "unchecked",
					"verification_scope": "painter",
					"license":            "Apache-2.0",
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
	if resolved, rerr := filepath.EvalSymlinks(absDir); rerr == nil {
		absDir = resolved
	}
	projID := ProjectID(absDir)
	var gwFiles, glbFiles []string
	walkHadErrors := false
	err = filepath.WalkDir(absDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			walkHadErrors = true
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

	s.indexMu.Lock()
	defer s.indexMu.Unlock()

	// Load prior completed-scan manifest for this canonical workspace root so
	// unchanged files skip redundant recompilation and deleted files are
	// tombstoned ONLY after a clean completed scan with zero walk/write errors.
	manifestPath := filepath.Join(s.dir, "workspace_manifest_"+projID+".json")
	type workspaceManifest struct {
		ProjectID  string              `json:"project_id"`
		Root       string              `json:"root"`
		FileHashes map[string]string   `json:"file_hashes"` // rel -> full dependency closure hash
		FileCompID map[string][]string `json:"file_comp_ids"`
		FileShape  map[string]string   `json:"file_shape_id"`
		FileRefs   map[string][]string `json:"file_refs,omitempty"` // rel -> accept reference files (outline masks)
	}
	prevMan := workspaceManifest{
		ProjectID:  projID,
		Root:       absDir,
		FileHashes: map[string]string{},
		FileCompID: map[string][]string{},
		FileShape:  map[string]string{},
		FileRefs:   map[string][]string{},
	}
	if rawMan, merr := os.ReadFile(manifestPath); merr == nil {
		_ = json.Unmarshal(rawMan, &prevMan)
	}
	if prevMan.FileRefs == nil {
		prevMan.FileRefs = map[string][]string{}
	}
	nextMan := workspaceManifest{
		ProjectID:  projID,
		Root:       absDir,
		FileHashes: map[string]string{},
		FileCompID: map[string][]string{},
		FileShape:  map[string]string{},
		FileRefs:   map[string][]string{},
	}
	scanClean := !walkHadErrors

	for _, p := range gwFiles {
		stats.FilesVisited++
		src, rerr := os.ReadFile(p)
		if rerr != nil {
			scanClean = false
			continue
		}
		rel, _ := filepath.Rel(absDir, p)
		if rel == "" {
			rel = p
		}
		rel = filepath.ToSlash(rel)

		proj, _ := ast.OpenProject(p, "")
		f, ds := ast.LowerWith(lang.Parse(src), ast.Options{Project: proj})

		// Compute full transitive dependency-closure hash: source + compiler
		// version + sibling .accept.gw + transitive local imports + external
		// meshes + previously recorded acceptance external reference images.
		accPath := strings.TrimSuffix(p, ".gw") + ".accept.gw"
		accBytes, accErr := os.ReadFile(accPath)
		var accForHash []byte
		if accErr == nil {
			accForHash = accBytes
		}
		preHash := computeWorkspaceDepHash(projID, compileGW, p, src, accPath, accForHash, prevMan.FileRefs[rel], nil)
		if prevHash, ok := prevMan.FileHashes[rel]; ok && prevHash == preHash && len(prevMan.FileCompID[rel]) > 0 {
			nextMan.FileHashes[rel] = preHash
			nextMan.FileCompID[rel] = prevMan.FileCompID[rel]
			if sid := prevMan.FileShape[rel]; sid != "" {
				nextMan.FileShape[rel] = sid
			}
			if refs := prevMan.FileRefs[rel]; len(refs) > 0 {
				nextMan.FileRefs[rel] = refs
			}
			continue
		}
		depHash := preHash
		var evalRefPaths []string

		if f == nil || f.Broken {
			continue
		}

		watertight := "unchecked"
		validSolid := "unchecked"
		triBucket := "unknown"
		hasSocket := "false"
		acceptStatus := "unchecked"
		acceptContractSHA := ""
		artifactSHA := ""
		firSHA := ""
		license := ""
		if f.Meta != nil {
			if ls := ast.FindSetting(f.Meta.Settings, "license"); ls != nil {
				license = strings.Trim(extractSpan(src, ls.Value.Span().Start, ls.Value.Span().End), `"`)
			}
		}

		// Optionally compile valid single-asset files to populate verified
		// manufacturability metadata, REAL multi-output .accept.gw verdicts,
		// 64D whole-asset + multi-vector per-part shape indices, and relations.
		if compileGW && f.Asset != nil && !diag.HasErrors(ds) {
			prod, _, bds := compiler.BuildWith(f, "", compiler.Options{})
			if prod != nil && !diag.HasErrors(bds) && len(prod.Outputs) > 0 && len(prod.Outputs[0].Files) > 0 {
				fl := prod.Outputs[0].Files[0]
				glb := fl.GLB
				artifactSHA = fl.SHA256
				firSHA = prod.Outputs[0].FirSHA256
				fpRep, ferr := tools.AnalyzeGLBFingerprint(rel, glb)
				if ferr == nil {
					watertight = strconv.FormatBool(fpRep.Manufacturable.Watertight)
					validSolid = strconv.FormatBool(fpRep.Manufacturable.ValidSolid)
					triBucket = bucketTriangles(fpRep.Manufacturable.TriangleCount)
					hasSocket = strconv.FormatBool(fpRep.Fingerprint.Sockets > 0)

					// Evaluate ALL compiled outputs & LODs against the EXACT hashed
					// sibling .accept.gw bytes using tools.BuildAcceptInputs so GLB
					// decode failures become explicit failed products (never dropped!).
					if accErr == nil {
						acceptContractSHA = sha256Hex(accBytes)
						accInputs, defOut, _ := tools.BuildAcceptInputs(prod)
						rep, code, eerr := accept.EvaluateGLBSetWithText(accPath, accBytes, accInputs, defOut)
						if eerr != nil || rep == nil {
							acceptStatus = "refused"
						} else {
							for _, ri := range rep.ReferenceInputs {
								evalRefPaths = append(evalRefPaths, ri.Path)
							}
							depHash = computeWorkspaceDepHash(projID, compileGW, p, src, accPath, accBytes, evalRefPaths, rep)
							// Classify refused/missing/unavailable BEFORE ExitFail because
							// Report.ExitCode groups fail, refused, and missing under ExitFail.
							switch {
							case rep.Totals.Refused > 0 || rep.Totals.Missing > 0 || rep.Totals.Unavailable > 0 || code == accept.ExitUnavailable:
								acceptStatus = "refused"
							case rep.Totals.Fail > 0 || code == accept.ExitFail:
								acceptStatus = "fail"
							case code == accept.ExitPass && rep.Totals.Pass > 0:
								acceptStatus = "pass"
							default:
								acceptStatus = "unchecked"
							}
						}
					}

					shapeID := "gw/" + projID + "/" + rel
					if err := s.IndexGLBBytes(shapeID, glb, map[string]string{
						"project_id":             projID,
						"source":                 "gw",
						"path":                   rel,
						"symbol":                 f.Asset.Name.Name,
						"asset":                  f.Asset.Name.Name,
						"license":                license,
						"valid_solid":            validSolid,
						"accept_status":          acceptStatus,
						"accept_contract_sha256": acceptContractSHA,
						"artifact_sha256":        artifactSHA,
						"glb_sha256":             artifactSHA,
						"fir_sha256":             firSHA,
						"verification_scope":     "asset",
						"evidence_version":       EvidenceVersion,
					}); err == nil {
						stats.ShapesIndexed++
						nextMan.FileShape[rel] = shapeID
					} else {
						scanClean = false
					}
					// Index multi-vector per-part descriptors in assembly_shapes!
					if err := s.IndexAssemblyParts(shapeID, glb, map[string]string{
						"project_id":       projID,
						"source":           "gw",
						"path":             rel,
						"symbol":           f.Asset.Name.Name,
						"asset":            f.Asset.Name.Name,
						"watertight":       watertight,
						"accept_status":    acceptStatus,
						"evidence_version": EvidenceVersion,
					}); err != nil {
						scanClean = false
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
		fileID := "file/" + projID + "/" + rel
		fileText := fmt.Sprintf("// file: %s\n// asset: %s\n%s", rel, assetName, truncateText(string(src), 6000))
		compIDs := []string{fileID}
		compBatch = append(compBatch, corkscrewdb.BatchEntry{
			ID:     fileID,
			Text:   fileText,
			Sparse: SparseEncode(fileText),
			Metadata: map[string]string{
				"project_id":             projID,
				"kind":                   "asset",
				"source":                 "workspace",
				"path":                   rel,
				"symbol":                 assetName,
				"asset":                  assetName,
				"sha256":                 fileHash,
				"glb_sha256":             artifactSHA,
				"fir_sha256":             firSHA,
				"artifact_sha256":        artifactSHA,
				"accept_contract_sha256": acceptContractSHA,
				"license":                license,
				"watertight":             watertight,
				"valid_solid":            validSolid,
				"triangles_bucket":       triBucket,
				"has_socket":             hasSocket,
				"accept_status":          acceptStatus,
				"verification_scope":     "asset",
				"evidence_version":       EvidenceVersion,
			},
		})
		for _, im := range f.Imports {
			_ = s.PutRelation(Relation{
				Subject:   fileID,
				Predicate: "uses_template",
				Object:    im.Path,
				Metadata:  map[string]string{"project_id": projID, "alias": im.Qualifier, "path": rel},
			})
		}

		// Also index top-level reusable parts, templates, and materials for granular kitbashing recall.
		// IMPORTANT: An assembly-level acceptance pass NEVER becomes a part-level pass;
		// part/template records keep accept_status="unchecked" while recording assembly_accept_status.
		for _, part := range f.Parts {
			snip := extractSpan(src, part.Span.Start, part.Span.End)
			pid := fmt.Sprintf("part/%s/%s#%s", projID, rel, part.Name.Name)
			ptxt := fmt.Sprintf("// part %s in %s\n%s", part.Name.Name, rel, truncateText(snip, 3000))
			compIDs = append(compIDs, pid)
			compBatch = append(compBatch, corkscrewdb.BatchEntry{
				ID:     pid,
				Text:   ptxt,
				Sparse: SparseEncode(ptxt),
				Metadata: map[string]string{
					"project_id":             projID,
					"kind":                   "part",
					"source":                 "workspace",
					"path":                   rel,
					"symbol":                 part.Name.Name,
					"asset":                  assetName,
					"license":                license,
					"watertight":             "unchecked",
					"assembly_watertight":    watertight,
					"triangles_bucket":       triBucket,
					"has_socket":             hasSocket,
					"accept_status":          "unchecked",
					"assembly_accept_status": acceptStatus,
					"verification_scope":     "part",
					"evidence_version":       EvidenceVersion,
				},
			})
			_ = s.PutRelation(Relation{Subject: fileID, Predicate: "contains_part", Object: pid, Metadata: map[string]string{"project_id": projID}})
		}
		for _, tpl := range f.Templates {
			snip := extractSpan(src, tpl.Span.Start, tpl.Span.End)
			tid := fmt.Sprintf("template/%s/%s#%s", projID, rel, tpl.Name.Name)
			ttxt := fmt.Sprintf("// template %s in %s\n%s", tpl.Name.Name, rel, truncateText(snip, 2500))
			compIDs = append(compIDs, tid)
			compBatch = append(compBatch, corkscrewdb.BatchEntry{
				ID:     tid,
				Text:   ttxt,
				Sparse: SparseEncode(ttxt),
				Metadata: map[string]string{
					"project_id":             projID,
					"kind":                   "template",
					"source":                 "workspace",
					"path":                   rel,
					"symbol":                 tpl.Name.Name,
					"asset":                  assetName,
					"license":                license,
					"watertight":             "unchecked",
					"assembly_watertight":    watertight,
					"accept_status":          "unchecked",
					"assembly_accept_status": acceptStatus,
					"verification_scope":     "template",
					"evidence_version":       EvidenceVersion,
				},
			})
		}
		for _, mat := range f.Materials {
			snip := extractSpan(src, mat.Span.Start, mat.Span.End)
			mid := fmt.Sprintf("material/%s/%s#%s", projID, rel, mat.Name.Name)
			mtxt := fmt.Sprintf("// material %s in %s\n%s", mat.Name.Name, rel, snip)
			compIDs = append(compIDs, mid)
			compBatch = append(compBatch, corkscrewdb.BatchEntry{
				ID:     mid,
				Text:   mtxt,
				Sparse: SparseEncode(mtxt),
				Metadata: map[string]string{
					"project_id":             projID,
					"kind":                   "material",
					"source":                 "workspace",
					"path":                   rel,
					"symbol":                 mat.Name.Name,
					"asset":                  assetName,
					"license":                license,
					"accept_status":          "unchecked",
					"assembly_accept_status": acceptStatus,
					"verification_scope":     "material",
					"evidence_version":       EvidenceVersion,
				},
			})
		}
		nextMan.FileHashes[rel] = depHash
		nextMan.FileCompID[rel] = compIDs
		if len(evalRefPaths) > 0 {
			sort.Strings(evalRefPaths)
			nextMan.FileRefs[rel] = evalRefPaths
		}
	}

	if len(compBatch) > 0 {
		if err := s.components.PutBatch(compBatch); err != nil {
			return stats, fmt.Errorf("recall: index components: %w", err)
		}
		stats.ComponentsIndexed = len(compBatch)
	}

	// Index standalone .glb files BEFORE manifest publication so vanished GLBs
	// are tracked and tombstoned cleanly on the next scan!
	for _, p := range glbFiles {
		stats.FilesVisited++
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			scanClean = false
			continue
		}
		rel, _ := filepath.Rel(absDir, p)
		if rel == "" {
			rel = p
		}
		rel = filepath.ToSlash(rel)
		glbKey := "glb:" + rel
		glbHash := sha256Hex(data)
		shapeID := "glb/" + projID + "/" + rel
		if prevMan.FileHashes[glbKey] == glbHash && prevMan.FileShape[glbKey] == shapeID {
			nextMan.FileHashes[glbKey] = glbHash
			nextMan.FileShape[glbKey] = shapeID
			continue
		}
		sym := strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel))
		if err := s.IndexGLBBytes(shapeID, data, map[string]string{
			"project_id": projID,
			"source":     "glb",
			"path":       rel,
			"symbol":     sym,
			"asset":      sym,
		}); err == nil {
			stats.ShapesIndexed++
			nextMan.FileHashes[glbKey] = glbHash
			nextMan.FileShape[glbKey] = shapeID
		} else {
			scanClean = false
		}
	}

	// Only after a CLEAN completed scan with zero walk/write failures, tombstone
	// vanished components & shapes (both .gw and standalone .glb) and publish the
	// new manifest atomically via unique temp + Sync + Rename!
	var pubErr error
	if scanClean {
		for oldRel, oldIDs := range prevMan.FileCompID {
			curSet := map[string]bool{}
			for _, id := range nextMan.FileCompID[oldRel] {
				curSet[id] = true
			}
			for _, oldID := range oldIDs {
				if !curSet[oldID] {
					if derr := s.components.Delete(oldID); derr != nil {
						scanClean = false
						if pubErr == nil {
							pubErr = fmt.Errorf("recall: delete stale component %s: %w", oldID, derr)
						}
					}
				}
			}
		}
		for oldRel, oldShape := range prevMan.FileShape {
			if oldShape != "" && nextMan.FileShape[oldRel] != oldShape {
				if derr := s.shapes.Delete(oldShape); derr != nil {
					scanClean = false
					if pubErr == nil {
						pubErr = fmt.Errorf("recall: delete stale shape %s: %w", oldShape, derr)
					}
				}
				if derr := s.assemblyShapes.Delete(oldShape); derr != nil && !strings.Contains(strings.ToLower(derr.Error()), "not found") {
					scanClean = false
					if pubErr == nil {
						pubErr = fmt.Errorf("recall: delete stale assembly shape %s: %w", oldShape, derr)
					}
				}
			}
		}
		if scanClean {
			raw, merr := json.MarshalIndent(nextMan, "", "  ")
			if merr != nil {
				return stats, fmt.Errorf("recall: marshal workspace manifest: %w", merr)
			}
			tmpFile, terr := os.CreateTemp(filepath.Dir(manifestPath), ".workspace_manifest_*.tmp")
			if terr != nil {
				return stats, fmt.Errorf("recall: create temp workspace manifest: %w", terr)
			}
			tmpPath := tmpFile.Name()
			if _, werr := tmpFile.Write(raw); werr != nil {
				_ = tmpFile.Close()
				_ = os.Remove(tmpPath)
				return stats, fmt.Errorf("recall: write workspace manifest: %w", werr)
			}
			if serr := tmpFile.Sync(); serr != nil {
				_ = tmpFile.Close()
				_ = os.Remove(tmpPath)
				return stats, fmt.Errorf("recall: sync workspace manifest: %w", serr)
			}
			if cerr := tmpFile.Close(); cerr != nil {
				_ = os.Remove(tmpPath)
				return stats, fmt.Errorf("recall: close workspace manifest: %w", cerr)
			}
			if rerr := os.Rename(tmpPath, manifestPath); rerr != nil {
				_ = os.Remove(tmpPath)
				return stats, fmt.Errorf("recall: publish workspace manifest: %w", rerr)
			}
		}
	}

	return stats, pubErr
}

// IndexGLBBytes decodes a GLB, extracts its deterministic 64D geometric shape
// fingerprint and manufacturability metrics, and stores it in `shapes`.
// Volume metadata is indexed ONLY when mfg.ValidVolume holds.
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

	glbDigest := sha256Hex(glb)
	meta := map[string]string{
		"kind":              "shape",
		"descriptor_schema": geom.FingerprintSchemaV2,
		"sha256":            glbDigest,
		"glb_sha256":        glbDigest,
		"watertight":        strconv.FormatBool(mfg.Watertight),
		"valid_solid":       strconv.FormatBool(mfg.ValidSolid),
		"valid_volume":      strconv.FormatBool(mfg.ValidVolume),
		"triangles":         strconv.Itoa(mfg.TriangleCount),
		"triangles_sort":    EncodeSortableMetric(float64(mfg.TriangleCount)),
		"triangles_bucket":  bucketTriangles(mfg.TriangleCount),
		"has_socket":        strconv.FormatBool(len(socks) > 0),
		"sockets":           strconv.Itoa(len(socks)),
		"size_x":            fmt.Sprintf("%.4f", fp.Size[0]),
		"size_y":            fmt.Sprintf("%.4f", fp.Size[1]),
		"size_z":            fmt.Sprintf("%.4f", fp.Size[2]),
		"size_x_sort":       EncodeSortableMetric(fp.Size[0]),
		"size_y_sort":       EncodeSortableMetric(fp.Size[1]),
		"size_z_sort":       EncodeSortableMetric(fp.Size[2]),
		"diagonal_sort":     EncodeSortableMetric(fp.Diagonal),
	}
	volSummary := "vol=undefined"
	if mfg.ValidVolume {
		meta["volume_m3"] = fmt.Sprintf("%.6f", mfg.SignedVolumeM3)
		meta["volume_sort"] = EncodeSortableMetric(mfg.SignedVolumeM3)
		volSummary = fmt.Sprintf("vol=%.5fm3", mfg.SignedVolumeM3)
	}
	for k, v := range extraMeta {
		if v != "" {
			meta[k] = v
		}
	}
	summary := fmt.Sprintf("glb %s tris=%d watertight=%v valid_vol=%v size=%.3fx%.3fx%.3fm %s sockets=%d",
		id, mfg.TriangleCount, mfg.Watertight, mfg.ValidVolume, fp.Size[0], fp.Size[1], fp.Size[2], volSummary, len(socks))
	return s.shapes.PutVector(id, fp.Vector[:],
		corkscrewdb.WithText(summary),
		corkscrewdb.WithMetadata(meta),
	)
}

// EncodeSortableMetric encodes ANY finite IEEE-754 float64 into a fixed-width
// 16-character lowercase hex string whose exact lexicographic ordering equals
// exact numeric ordering (zero clamping, zero rounding drift, zero width overflow).
func EncodeSortableMetric(val float64) string {
	if math.IsNaN(val) {
		val = 0
	} else if math.IsInf(val, 1) {
		val = math.MaxFloat64
	} else if math.IsInf(val, -1) {
		val = -math.MaxFloat64
	}
	if val == 0 {
		val = 0 // normalize -0.0 to +0.0
	}
	bits := math.Float64bits(val)
	if bits&(1<<63) != 0 {
		bits = ^bits
	} else {
		bits ^= 1 << 63
	}
	return fmt.Sprintf("%016x", bits)
}

// MetricRangeFilter builds a CorkScrewDB FilterRange over a sortable numeric
// engineering metadata key (e.g. "diagonal_sort", "size_y_sort", "volume_sort").
func MetricRangeFilter(sortKey string, minVal, maxVal float64) corkscrewdb.FilterOption {
	return corkscrewdb.FilterRange(sortKey, EncodeSortableMetric(minVal), EncodeSortableMetric(maxVal))
}

// IndexAssemblyParts extracts every structural node occurrence from a compiled
// GLB (aggregating multi-material primitives per node) and stores its 64D v2
// geometric descriptor as a child vector under assemblyID in `assembly_shapes`.
func (s *Store) IndexAssemblyParts(assemblyID string, glb []byte, meta map[string]string) error {
	fpRep, err := tools.AnalyzeGLBFingerprint(assemblyID, glb)
	if err != nil {
		return err
	}
	var children []corkscrewdb.MultiVectorChild
	for idx, pt := range fpRep.Parts {
		if pt.Fingerprint.Triangles == 0 {
			continue
		}
		cid := "occ/" + pt.OccurrenceID
		if pt.OccurrenceID == "" {
			cid = fmt.Sprintf("occ/%d", idx)
		}
		vec := make([]float32, len(pt.Fingerprint.Vector))
		copy(vec, pt.Fingerprint.Vector[:])
		children = append(children, corkscrewdb.MultiVectorChild{
			ID:     cid,
			Vector: vec,
			Text:   fmt.Sprintf("part %s (%s) tris=%d watertight=%v", pt.Name, cid, pt.Fingerprint.Triangles, pt.Fingerprint.Watertight),
			Metadata: map[string]string{
				"occurrence_id":     pt.OccurrenceID,
				"part_name":         pt.Name,
				"descriptor_schema": geom.FingerprintSchemaV2,
				"triangles":         strconv.Itoa(pt.Fingerprint.Triangles),
				"watertight":        strconv.FormatBool(pt.Fingerprint.Watertight),
				"diagonal_sort":     EncodeSortableMetric(pt.Fingerprint.Diagonal),
			},
		})
	}
	if len(children) == 0 {
		vec := make([]float32, len(fpRep.Fingerprint.Vector))
		copy(vec, fpRep.Fingerprint.Vector[:])
		children = []corkscrewdb.MultiVectorChild{{
			ID:     "root",
			Vector: vec,
			Text:   fmt.Sprintf("root tris=%d", fpRep.Fingerprint.Triangles),
			Metadata: map[string]string{
				"descriptor_schema": geom.FingerprintSchemaV2,
			},
		}}
	}
	parentMeta := make(map[string]string, len(meta)+1)
	for k, v := range meta {
		parentMeta[k] = v
	}
	parentMeta["descriptor_schema"] = geom.FingerprintSchemaV2
	return s.assemblyShapes.PutMultiVector(assemblyID, corkscrewdb.MultiVectorEntry{
		Text:     fmt.Sprintf("assembly %s parts=%d tris=%d", assemblyID, len(children), fpRep.Fingerprint.Triangles),
		Metadata: parentMeta,
		Children: children,
	})
}

// SearchAssembliesByPartGLB retrieves assemblies in `assembly_shapes` containing
// a part geometrically matching partGLB using CorkScrewDB SearchParentsVector.
// Enforces descriptor_schema == greenware.fingerprint/2 and optional metadata
// filters (such as project_id) to guarantee schema and project isolation.
func (s *Store) SearchAssembliesByPartGLB(partGLB []byte, k int, filters ...corkscrewdb.FilterOption) ([]AssemblyMatch, error) {
	if k <= 0 {
		k = 8
	}
	doc, err := gltf.Decode(partGLB)
	if err != nil {
		return nil, err
	}
	m, err := extractMeshForFingerprint(doc)
	if err != nil {
		return nil, err
	}
	socks, _ := socket.FromDocument(doc)
	fp := geom.FingerprintMesh(m, len(socks))
	allFilters := make([]corkscrewdb.FilterOption, 0, len(filters)+1)
	allFilters = append(allFilters, corkscrewdb.Filter("descriptor_schema", geom.FingerprintSchemaV2))
	allFilters = append(allFilters, filters...)
	res, err := s.assemblyShapes.SearchParentsVector(fp.Vector[:], k, corkscrewdb.WithParentFilters(allFilters...))
	if err != nil {
		return nil, err
	}
	out := make([]AssemblyMatch, 0, len(res))
	for _, r := range res {
		if r.Metadata["descriptor_schema"] != geom.FingerprintSchemaV2 {
			continue
		}
		out = append(out, AssemblyMatch{
			AssemblyID:    r.ID,
			Score:         r.Score,
			Text:          r.Text,
			Metadata:      r.Metadata,
			WinningPartID: r.ChildID,
			PartScore:     r.ChildScore,
			PartMetadata:  r.ChildMetadata,
		})
	}
	return out, nil
}

// PutRelation records an explicit directed engineering relation in `relations`.
func (s *Store) PutRelation(rel Relation) error {
	if rel.Subject == "" || rel.Predicate == "" || rel.Object == "" {
		return fmt.Errorf("recall: relation requires subject, predicate, and object")
	}
	id := fmt.Sprintf("rel/%s/%s/%s", rel.Subject, rel.Predicate, rel.Object)
	meta := map[string]string{
		"subject":   rel.Subject,
		"predicate": rel.Predicate,
		"object":    rel.Object,
	}
	for k, v := range rel.Metadata {
		meta[k] = v
	}
	return s.relations.Put(id, corkscrewdb.Entry{
		Text:     fmt.Sprintf("%s %s %s", rel.Subject, rel.Predicate, rel.Object),
		Metadata: meta,
	})
}

// QueryRelations retrieves engineering relations filtered by any combination of
// subject, predicate, and object.
func (s *Store) QueryRelations(subject, predicate, object string, k int) ([]Relation, error) {
	if k <= 0 {
		k = 16
	}
	var filters []corkscrewdb.FilterOption
	var parts []string
	if subject != "" {
		filters = append(filters, corkscrewdb.Filter("subject", subject))
		parts = append(parts, subject)
	}
	if predicate != "" {
		filters = append(filters, corkscrewdb.Filter("predicate", predicate))
		parts = append(parts, predicate)
	}
	if object != "" {
		filters = append(filters, corkscrewdb.Filter("object", object))
		parts = append(parts, object)
	}
	q := strings.Join(parts, " ")
	if q == "" {
		q = "relation"
	}
	res, err := s.relations.SearchMulti(corkscrewdb.MultiQuery{Text: q, Filters: filters}, k)
	if err != nil {
		return nil, err
	}
	out := make([]Relation, 0, len(res))
	for _, r := range res {
		out = append(out, Relation{
			Subject:   r.Metadata["subject"],
			Predicate: r.Metadata["predicate"],
			Object:    r.Metadata["object"],
			Metadata:  r.Metadata,
		})
	}
	return out, nil
}

// RecordFailureRepair indexes a failure-to-repair precedent in `repairs` using
// a project-scoped, content-derived idempotent ID so retrying a checked apply
// never creates duplicate precedents, and links it to the asset via `fixed_by`.
func (s *Store) RecordFailureRepair(rec FailureRepairRecord) error {
	if strings.TrimSpace(rec.Assertion) == "" || strings.TrimSpace(rec.RepairSummary) == "" {
		return fmt.Errorf("recall: failure repair requires assertion and repair_summary")
	}
	id := rec.ID
	if id == "" {
		scope := rec.ProjectID
		if scope == "" {
			scope = "global"
		}
		assetKey := rec.AssetPath
		if assetKey == "" {
			assetKey = rec.AssetID
		}
		assertKey := rec.AssertionID
		if assertKey == "" {
			assertKey = rec.Assertion
		}
		var keyMaterial string
		if rec.BaseSourceSHA != "" && rec.CandidateSourceSHA != "" {
			keyMaterial = scope + "|" + assetKey + "|" + assertKey + "|" + rec.BaseSourceSHA + "|" + rec.CandidateSourceSHA + "|" + rec.AcceptSHA
		} else {
			keyMaterial = scope + "|" + assetKey + "|" + assertKey + "|" + rec.RepairSummary
		}
		id = "repair/" + scope + "/" + sha256Hex([]byte(keyMaterial))[:16]
	}
	rec.ID = id
	txt := fmt.Sprintf("assertion: %s\nassertion_id: %s\nfailure_code: %s\nparam: %s\nwitness: %s\nparts: %s\nrepair: %s\npatch:\n%s",
		rec.Assertion, rec.AssertionID, rec.FailureCode, rec.ParamName, rec.WitnessSummary, rec.OffendingParts, rec.RepairSummary, rec.RepairPatch)
	payload, _ := json.Marshal(rec)
	meta := map[string]string{
		"project_id":           rec.ProjectID,
		"asset_id":             rec.AssetID,
		"asset_path":           rec.AssetPath,
		"assertion":            rec.Assertion,
		"assertion_id":         rec.AssertionID,
		"param_name":           rec.ParamName,
		"failure_code":         rec.FailureCode,
		"base_source_sha":      rec.BaseSourceSHA,
		"accept_sha":           rec.AcceptSHA,
		"dependency_digest":    rec.DependencyDigest,
		"candidate_source_sha": rec.CandidateSourceSHA,
		"verified_pass":        strconv.FormatBool(rec.VerifiedPass),
		"evidence_version":     EvidenceVersion,
		"record_json":          string(payload),
	}
	err := s.repairs.Put(id, corkscrewdb.Entry{
		Text:     txt,
		Sparse:   SparseEncode(txt),
		Metadata: meta,
	})
	if err != nil {
		return err
	}
	if rec.AssetID != "" {
		subj := rec.AssetID
		if rec.ProjectID != "" {
			subj = rec.ProjectID + "/" + rec.AssetID
		}
		_ = s.PutRelation(Relation{
			Subject:   subj,
			Predicate: "fixed_by",
			Object:    id,
			Metadata: map[string]string{
				"project_id": rec.ProjectID,
				"assertion":  rec.Assertion,
			},
		})
	}
	return nil
}

// SearchRepairs queries CorkScrewDB for verified failure-to-repair precedents
// matching a geometric witness or assertion failure.
func (s *Store) SearchRepairs(query string, assertion string, verifiedOnly bool, k int) ([]FailureRepairRecord, error) {
	return s.SearchRepairsScoped(RepairSearchOptions{
		Query:        query,
		Assertion:    assertion,
		VerifiedOnly: verifiedOnly,
		Limit:        k,
	})
}

// SearchRepairsScoped queries CorkScrewDB for failure-to-repair precedents with
// strict project isolation, optional assertion/parameter filtering, and self-exclusion.
func (s *Store) SearchRepairsScoped(opts RepairSearchOptions) ([]FailureRepairRecord, error) {
	k := opts.Limit
	if k <= 0 {
		k = 5
	}
	var filters []corkscrewdb.FilterOption
	if opts.ProjectID != "" {
		filters = append(filters, corkscrewdb.Filter("project_id", opts.ProjectID))
	}
	if opts.Assertion != "" {
		filters = append(filters, corkscrewdb.Filter("assertion", opts.Assertion))
	}
	if opts.AssertionID != "" {
		filters = append(filters, corkscrewdb.Filter("assertion_id", opts.AssertionID))
	}
	if opts.ParamName != "" {
		filters = append(filters, corkscrewdb.Filter("param_name", opts.ParamName))
	}
	if opts.VerifiedOnly {
		filters = append(filters, corkscrewdb.Filter("verified_pass", "true"))
	}
	fetchK := k
	if len(opts.ExcludeAssetIDs) > 0 || len(opts.ExcludeSHAs) > 0 {
		fetchK = k + 8
	}
	q := strings.TrimSpace(opts.Query)
	if q == "" {
		q = strings.TrimSpace(opts.Assertion + " " + opts.ParamName)
	}
	if q == "" {
		q = "repair"
	}
	res, err := s.repairs.SearchMulti(corkscrewdb.MultiQuery{
		Text:    q,
		Sparse:  SparseEncode(q),
		Filters: filters,
	}, fetchK)
	if err != nil {
		return nil, err
	}
	exclAsset := map[string]bool{}
	for _, a := range opts.ExcludeAssetIDs {
		if a != "" {
			exclAsset[strings.ToLower(a)] = true
		}
	}
	exclSHA := map[string]bool{}
	for _, sh := range opts.ExcludeSHAs {
		if sh != "" {
			exclSHA[strings.ToLower(sh)] = true
		}
	}
	out := make([]FailureRepairRecord, 0, k)
	for _, r := range res {
		var rec FailureRepairRecord
		if raw := r.Metadata["record_json"]; raw != "" && json.Unmarshal([]byte(raw), &rec) == nil {
			if opts.ProjectID != "" && rec.ProjectID != opts.ProjectID {
				continue
			}
			if exclAsset[strings.ToLower(rec.AssetID)] {
				continue
			}
			if exclSHA[strings.ToLower(rec.BaseSourceSHA)] || exclSHA[strings.ToLower(rec.CandidateSourceSHA)] {
				continue
			}
			out = append(out, rec)
			if len(out) >= k {
				break
			}
		}
	}
	return out, nil
}

// SuggestRepairPriors returns verified historical parameter values from Recall
// within the same project matching (assertion, query, paramName) so the witness-
// guided parametric repair solver can prioritize proven candidates.
func (s *Store) SuggestRepairPriors(projectID, assertion, query, paramName string, k int) ([]float64, []FailureRepairRecord, error) {
	if s == nil || projectID == "" {
		return nil, nil, nil
	}
	recs, err := s.SearchRepairsScoped(RepairSearchOptions{
		Query:        query,
		ProjectID:    projectID,
		Assertion:    assertion,
		ParamName:    paramName,
		VerifiedOnly: true,
		Limit:        k,
	})
	if err != nil || len(recs) == 0 {
		return nil, recs, err
	}
	seen := map[int64]bool{}
	var vals []float64
	for _, r := range recs {
		if r.ParamName != "" && (paramName == "" || r.ParamName == paramName) {
			q := int64(math.RoundToEven(float64(r.NewValue * 1e9)))
			if !seen[q] {
				seen[q] = true
				vals = append(vals, r.NewValue)
			}
		}
	}
	return vals, recs, nil
}

// Search runs 3-channel hybrid Dense + Sparse + native code-aware BM25F recall
// over `components` with optional roaring-bitset metadata pre-filters.
func (s *Store) Search(query string, k int, filters ...corkscrewdb.FilterOption) ([]Hit, error) {
	if k <= 0 {
		k = 8
	}
	res, err := s.components.SearchMulti(corkscrewdb.MultiQuery{
		Text:    query,
		Sparse:  SparseEncode(query),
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

	allFilters := make([]corkscrewdb.FilterOption, 0, len(filters)+1)
	allFilters = append(allFilters, corkscrewdb.Filter("descriptor_schema", geom.FingerprintSchemaV2))
	allFilters = append(allFilters, filters...)
	res, err := s.shapes.SearchVector(fp.Vector[:], k, allFilters...)
	if err != nil {
		return nil, err
	}
	return toHits(res), nil
}

// RecordIteration appends an HLC-versioned design iteration checkpoint to
// `trajectories` (namespaced by ProjectID when provided) and returns the
// assigned Lamport clock for time-travel queries.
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
	trajID := TrajectoryKey(rec.ProjectID, rec.AssetID)
	payload, _ := json.Marshal(rec)
	text := fmt.Sprintf("asset %s [%s pass=%d fail=%d watertight=%v tris=%d]\nsummary: %s\nfailures: %s\n%s",
		rec.AssetID, status, rec.AcceptPassed, rec.AcceptFailed, rec.Watertight, rec.Triangles,
		rec.Summary, rec.FailureSummary, truncateText(rec.Source, 2000))
	meta := map[string]string{
		"project_id":      rec.ProjectID,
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
	s.trajMu.Lock()
	defer s.trajMu.Unlock()
	if err := s.trajectories.Put(trajID, corkscrewdb.Entry{
		Text:     text,
		Metadata: meta,
	}); err != nil {
		return 0, err
	}
	hist, err := s.trajectories.History(trajID)
	if err != nil || len(hist) == 0 {
		return 0, err
	}
	return hist[len(hist)-1].LamportClock, nil
}

// History returns all immutable HLC-stamped trajectory versions for assetID.
func (s *Store) History(assetID string) ([]IterationVersion, error) {
	return s.HistoryForProject("", assetID)
}

// HistoryForProject returns all immutable HLC-stamped trajectory versions
// strictly scoped to (projectID, assetID).
func (s *Store) HistoryForProject(projectID, assetID string) ([]IterationVersion, error) {
	vers, err := s.trajectories.History(TrajectoryKey(projectID, assetID))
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
	sc, err := build.ExtractGLBScene(doc, build.SceneExtractOptions{})
	if err != nil {
		return nil, fmt.Errorf("recall: extract active scene: %w", err)
	}
	if sc == nil || sc.Mesh == nil || len(sc.Mesh.Tris) == 0 {
		return nil, fmt.Errorf("recall: glb active scene has no triangles")
	}
	return sc.Mesh, nil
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
	return truncateUTF8(s, maxBytes) + "\n// ... truncated ..."
}

// computeWorkspaceDepHash computes a full transitive closure digest covering
// EvidenceVersion, compiler.Generator, projID, source, transitive imports,
// external mesh assets, sibling `.accept.gw`, acceptance data packages, and
// external acceptance reference files (outline masks + .view.json cameras).
func computeWorkspaceDepHash(projID string, compileGW bool, filePath string, src []byte, accPath string, accBytes []byte, knownRefPaths []string, rep *accept.Report) string {
	closure := tools.HashSourceClosure(filePath, src, "", accPath, accBytes, rep)
	h := sha256.New()
	fmt.Fprintf(h, "v=%s\ngen=%s\nproj=%s\ncompile=%v\nclosure=%s\n",
		EvidenceVersion, compiler.Generator, projID, compileGW, closure)
	if len(knownRefPaths) > 0 && accPath != "" {
		sorted := append([]string(nil), knownRefPaths...)
		sort.Strings(sorted)
		accDir := filepath.Dir(accPath)
		for _, rp := range sorted {
			maskPath := filepath.Join(accDir, rp)
			if b, err := os.ReadFile(maskPath); err == nil {
				fmt.Fprintf(h, "refmask:%s=%s\n", rp, sha256Hex(b))
			} else {
				fmt.Fprintf(h, "refmask:%s=ERR:%s\n", rp, err.Error())
			}
			viewPath := maskPath + ".view.json"
			if b, err := os.ReadFile(viewPath); err == nil {
				fmt.Fprintf(h, "refview:%s=%s\n", rp, sha256Hex(b))
			} else {
				fmt.Fprintf(h, "refview:%s=ERR:%s\n", rp, err.Error())
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
