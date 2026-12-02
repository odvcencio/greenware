package recall

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"m31labs.dev/corkscrewdb"
)

// ContextRequest asks GreenwareContextProvider for verified Greenware modeling
// context (mirroring CorkScrewDB's FactoryRepoContextProvider pattern).
type ContextRequest struct {
	Task              string
	FilePath          string
	ProjectID         string // optional project isolation scope for private workspace entries
	IncludeShared     bool   // when ProjectID is set, also allow explicit shared std/registry entries
	Kind              string // optional filter: "asset", "part", "template", "material", "painter", "schema", "std"
	Source            string // optional filter: "std", "registry", "workspace"
	RequireWatertight bool
	RequireAcceptPass bool
	RequireSocket     bool
	ExcludeIDs        []string // optional document IDs excluded before ranking/formatting
	ExcludeSHAs       []string // optional artifact/glb/fir SHA-256 digests excluded before formatting
	ExcludeAssets     []string // optional asset names excluded before formatting
	TopK              int
	MaxBytes          int
}

// GreenwareContextProvider retrieves engineering-verified Greenware snippets
// and schema reminders from a CorkScrewDB-backed Store using hard roaring-bitset
// metadata filters before hybrid Dense+Sparse+BM25F scoring.
type GreenwareContextProvider struct {
	store    *Store
	topK     int
	maxBytes int
}

// NewGreenwareContextProvider constructs a verified 3D design context provider.
func NewGreenwareContextProvider(store *Store, topK, maxBytes int) (*GreenwareContextProvider, error) {
	if store == nil {
		return nil, fmt.Errorf("recall: store is required")
	}
	if topK <= 0 {
		topK = 5
	}
	if maxBytes <= 0 {
		maxBytes = 3072
	}
	return &GreenwareContextProvider{
		store:    store,
		topK:     topK,
		maxBytes: maxBytes,
	}, nil
}

// RetrieveContext returns a compact <|gw_ctx|> block of verified design memory
// suitable for direct injection into an LLM/agent/Kiln Copilot prompt, together
// with ONLY the exact subset of hits actually included within MaxBytes.
func (p *GreenwareContextProvider) RetrieveContext(ctx context.Context, req ContextRequest) (string, []Hit, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return "", nil, err
		}
	}
	query := strings.TrimSpace(req.Task)
	if req.FilePath != "" {
		if query != "" {
			query += " "
		}
		query += req.FilePath
	}
	if query == "" {
		return "", nil, nil
	}

	k := req.TopK
	if k <= 0 || k > p.topK {
		k = p.topK
	}
	budget := req.MaxBytes
	if budget <= 0 {
		budget = p.maxBytes
	}

	var filters []corkscrewdb.FilterOption
	if req.ProjectID != "" && !req.IncludeShared {
		filters = append(filters, corkscrewdb.Filter("project_id", req.ProjectID))
	}
	if req.Kind != "" {
		filters = append(filters, corkscrewdb.Filter("kind", req.Kind))
	}
	if req.Source != "" {
		filters = append(filters, corkscrewdb.Filter("source", req.Source))
	}
	if req.RequireWatertight {
		filters = append(filters, corkscrewdb.Filter("watertight", "true"))
	}
	if req.RequireAcceptPass {
		filters = append(filters,
			corkscrewdb.Filter("accept_status", "pass"),
			corkscrewdb.Filter("evidence_version", EvidenceVersion),
		)
	}
	if req.RequireSocket {
		filters = append(filters, corkscrewdb.Filter("has_socket", "true"))
	}

	const openTag = "<|gw_ctx|>\n"
	const footer = "<|/gw_ctx|>\n"
	if budget < len(openTag)+len(footer) {
		return "", nil, nil
	}

	fetchK := k
	hasExclusions := len(req.ExcludeIDs) > 0 || len(req.ExcludeSHAs) > 0 || len(req.ExcludeAssets) > 0 || (req.ProjectID != "" && req.IncludeShared)
	if hasExclusions {
		fetchK = k + 12
	}
	rawHits, err := p.store.Search(query, fetchK, filters...)
	if err != nil {
		return "", nil, err
	}

	exclID := map[string]bool{}
	for _, id := range req.ExcludeIDs {
		if id != "" {
			exclID[id] = true
		}
	}
	exclSHA := map[string]bool{}
	for _, sha := range req.ExcludeSHAs {
		if sha != "" {
			exclSHA[sha] = true
		}
	}
	exclAsset := map[string]bool{}
	for _, a := range req.ExcludeAssets {
		if a != "" {
			exclAsset[strings.ToLower(a)] = true
		}
	}
	hits := make([]Hit, 0, k)
	for _, h := range rawHits {
		if req.ProjectID != "" {
			hp := h.Metadata["project_id"]
			src := h.Metadata["source"]
			isShared := src == "std" || src == "registry"
			if hp != req.ProjectID && !(req.IncludeShared && isShared) {
				continue
			}
		}
		if exclID[h.ID] {
			continue
		}
		if exclSHA[h.Metadata["glb_sha256"]] || exclSHA[h.Metadata["artifact_sha256"]] ||
			exclSHA[h.Metadata["sha256"]] || exclSHA[h.Metadata["fir_sha256"]] {
			continue
		}
		if exclAsset[strings.ToLower(h.Metadata["asset"])] || exclAsset[strings.ToLower(h.Metadata["symbol"])] {
			continue
		}
		hits = append(hits, h)
		if len(hits) >= k {
			break
		}
	}
	if len(hits) == 0 {
		return "", nil, nil
	}

	var b strings.Builder
	b.WriteString(openTag)
	included := make([]Hit, 0, len(hits))
	for _, h := range hits {
		header := fmt.Sprintf("# %s (kind=%s source=%s score=%.3f watertight=%s)\n",
			h.ID, h.Metadata["kind"], h.Metadata["source"], h.Score, h.Metadata["watertight"])
		body := strings.TrimSpace(h.Text)
		block := header + body + "\n\n"
		if b.Len()+len(block)+len(footer) > budget {
			const ellipsis = "\n...\n"
			rem := budget - b.Len() - len(footer) - len(header) - len(ellipsis)
			if rem > 32 {
				b.WriteString(header)
				b.WriteString(truncateUTF8(body, rem))
				b.WriteString(ellipsis)
				included = append(included, h)
			}
			break
		}
		b.WriteString(block)
		included = append(included, h)
	}
	if len(included) == 0 {
		return "", nil, nil
	}
	b.WriteString(footer)
	return b.String(), included, nil
}

// truncateUTF8 cuts s to at most maxBytes strictly on a valid UTF-8 rune boundary.
func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
