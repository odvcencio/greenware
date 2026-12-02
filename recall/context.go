package recall

import (
	"context"
	"fmt"
	"strings"

	"m31labs.dev/corkscrewdb"
)

// ContextRequest asks GreenwareContextProvider for verified Greenware modeling
// context (mirroring CorkScrewDB's FactoryRepoContextProvider pattern).
type ContextRequest struct {
	Task              string
	FilePath          string
	Kind              string // optional filter: "asset", "part", "template", "material", "painter", "schema", "std"
	Source            string // optional filter: "std", "registry", "workspace"
	RequireWatertight bool
	RequireAcceptPass bool
	RequireSocket     bool
	TopK              int
	MaxBytes          int
}

// GreenwareContextProvider retrieves engineering-verified Greenware snippets
// and schema reminders from a CorkScrewDB-backed Store using hard roaring-bitset
// metadata filters before hybrid Dense+BM25F scoring.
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
// suitable for direct injection into an LLM/agent/Kiln Copilot prompt.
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
		filters = append(filters, corkscrewdb.Filter("accept_status", "pass"))
	}
	if req.RequireSocket {
		filters = append(filters, corkscrewdb.Filter("has_socket", "true"))
	}

	hits, err := p.store.Search(query, k, filters...)
	if err != nil {
		return "", nil, err
	}
	if len(hits) == 0 {
		return "", nil, nil
	}

	var b strings.Builder
	b.WriteString("<|gw_ctx|>\n")
	for _, h := range hits {
		header := fmt.Sprintf("# %s (kind=%s source=%s score=%.3f watertight=%s)\n",
			h.ID, h.Metadata["kind"], h.Metadata["source"], h.Score, h.Metadata["watertight"])
		body := strings.TrimSpace(h.Text)
		block := header + body + "\n\n"
		if b.Len()+len(block)+len("<|/gw_ctx|>\n") > budget {
			rem := budget - b.Len() - len("<|/gw_ctx|>\n") - len(header) - 8
			if rem > 64 {
				b.WriteString(header)
				b.WriteString(body[:min(rem, len(body))])
				b.WriteString("\n...\n")
			}
			break
		}
		b.WriteString(block)
	}
	b.WriteString("<|/gw_ctx|>\n")
	return b.String(), hits, nil
}
