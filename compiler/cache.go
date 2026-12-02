package compiler

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sync"
	"sync/atomic"

	"m31labs.dev/greenware/kernel/mesh"
	"m31labs.dev/greenware/resolve"
)

// CacheStats reports deterministic mesh-cache hit/miss/eviction counts.
type CacheStats struct {
	Hits      uint64 `json:"hits"`
	Misses    uint64 `json:"misses"`
	Evictions uint64 `json:"evictions"`
	Entries   int    `json:"entries"`
}

type cachedShapeMesh struct {
	m      *mesh.Mesh
	lodErr float64
}

// MeshCache is a thread-safe, bounded, content-addressed cache of immutable
// local-space shape meshes keyed by compiler version, resolved node semantics,
// LOD max_error, and dependency pin digests. Warm builds return cloned meshes
// bit-identical to cold builds across any worker count.
type MeshCache struct {
	mu      sync.RWMutex
	maxSize int
	entries map[string]cachedShapeMesh
	order   []string

	hits      atomic.Uint64
	misses    atomic.Uint64
	evictions atomic.Uint64
}

// NewMeshCache creates a bounded MeshCache (default 256 entries when maxEntries <= 0).
func NewMeshCache(maxEntries int) *MeshCache {
	if maxEntries <= 0 {
		maxEntries = 256
	}
	return &MeshCache{
		maxSize: maxEntries,
		entries: make(map[string]cachedShapeMesh, min(maxEntries, 64)),
	}
}

// Stats returns current cache hit/miss/eviction counters.
func (c *MeshCache) Stats() CacheStats {
	if c == nil {
		return CacheStats{}
	}
	c.mu.RLock()
	n := len(c.entries)
	c.mu.RUnlock()
	return CacheStats{
		Hits:      c.hits.Load(),
		Misses:    c.misses.Load(),
		Evictions: c.evictions.Load(),
		Entries:   n,
	}
}

func (c *MeshCache) get(key string) (*mesh.Mesh, float64, bool) {
	if c == nil || key == "" {
		return nil, 0, false
	}
	c.mu.RLock()
	ent, ok := c.entries[key]
	c.mu.RUnlock()
	if !ok {
		c.misses.Add(1)
		return nil, 0, false
	}
	c.hits.Add(1)
	return ent.m.Clone(), ent.lodErr, true
}

func (c *MeshCache) put(key string, m *mesh.Mesh, lodErr float64) {
	if c == nil || key == "" || m == nil {
		return
	}
	cloned := m.Clone()
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[key]; exists {
		c.entries[key] = cachedShapeMesh{m: cloned, lodErr: lodErr}
		return
	}
	for len(c.order) >= c.maxSize {
		evict := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, evict)
		c.evictions.Add(1)
	}
	c.entries[key] = cachedShapeMesh{m: cloned, lodErr: lodErr}
	c.order = append(c.order, key)
}

// nodeCacheable reports whether n and its entire descendant subtree are pure
// deterministic geometry with no unverified external file dependencies (such as
// `mesh` / import_glb, which must verify its pinned file bytes on every build),
// no `instance` references into the separate definitions table (whose definition
// may change or contain an imported mesh), and no lexically scoped loft `vertex` rules.
func nodeCacheable(n *resolve.Node) bool {
	if n == nil {
		return false
	}
	if n.Kind == "mesh" || n.Kind == "instance" {
		return false
	}
	if n.Kind == "loft" {
		if _, hasRule := n.Get("vertex"); hasRule {
			return false
		}
	}
	for _, ch := range n.Children {
		if !nodeCacheable(ch) {
			return false
		}
	}
	for _, cpy := range n.Copies {
		for _, ch := range cpy {
			if !nodeCacheable(ch) {
				return false
			}
		}
	}
	return true
}

// shapeCacheKey computes a deterministic SHA-256 cache key for a local-space
// shape from compiler version, LOD maxErr, effective ellipsoid length scale,
// and its canonical resolved geometry subtree (preserving descendant names and
// effective drop/keep LOD selection without hashing unrelated source lines so
// unaffected shapes survive slider edits).
func shapeCacheKey(n *resolve.Node, maxErr float64, lengthScale float64, drop, keep map[string]bool) (string, bool) {
	if !nodeCacheable(n) {
		return "", false
	}
	cn := canonicalNodeForCache(n, true, lengthScale, drop, keep)
	raw, err := json.Marshal(cn)
	if err != nil {
		return "", false
	}
	h := sha256.New()
	fmt.Fprintf(h, "greenware.meshcache/3\n%s\nmaxerr:%016x\n", Generator, math.Float64bits(maxErr))
	h.Write(raw)
	return hex.EncodeToString(h.Sum(nil)), true
}

type cacheNode struct {
	Kind           string          `json:"k"`
	Name           string          `json:"n,omitempty"`
	Dropped        bool            `json:"d,omitempty"`
	Kept           bool            `json:"kp,omitempty"`
	EllipsoidFloor uint64          `json:"ef,omitempty"`
	Fields         []resolve.Field `json:"f,omitempty"`
	Rows           []resolve.Row   `json:"r,omitempty"`
	Children       []*cacheNode    `json:"c,omitempty"`
	Copies         [][]*cacheNode  `json:"cp,omitempty"`
}

// canonicalNodeForCache captures every geometric field, row, descendant name,
// effective ellipsoid end-ring floor, and LOD drop/keep flag that can influence
// local-space geometry.
func canonicalNodeForCache(n *resolve.Node, isRoot bool, lengthScale float64, drop, keep map[string]bool) *cacheNode {
	if n == nil {
		return nil
	}
	cp := &cacheNode{
		Kind: n.Kind,
		Rows: n.Rows,
	}
	if n.Kind == "ellipsoid" {
		cp.EllipsoidFloor = math.Float64bits(float64(ellipsoidFloor * lengthScale))
	}
	if !isRoot {
		cp.Name = n.Name
		if n.Name != "" {
			cp.Dropped = drop[n.Name]
			cp.Kept = keep[n.Name]
		}
	}
	if len(n.Fields) > 0 {
		cp.Fields = make([]resolve.Field, 0, len(n.Fields))
		for _, f := range n.Fields {
			// Skip purely cosmetic/routing fields that do not affect local geometry.
			if f.Name == "material" || f.Name == "cell" || f.Name == "joint" {
				continue
			}
			cp.Fields = append(cp.Fields, f)
		}
	}
	if len(n.Children) > 0 {
		cp.Children = make([]*cacheNode, len(n.Children))
		for i, ch := range n.Children {
			cp.Children[i] = canonicalNodeForCache(ch, false, lengthScale, drop, keep)
		}
	}
	if len(n.Copies) > 0 {
		cp.Copies = make([][]*cacheNode, len(n.Copies))
		for i, cpy := range n.Copies {
			cp.Copies[i] = make([]*cacheNode, len(cpy))
			for j, ch := range cpy {
				cp.Copies[i][j] = canonicalNodeForCache(ch, false, lengthScale, drop, keep)
			}
		}
	}
	return cp
}
