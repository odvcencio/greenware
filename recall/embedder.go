package recall

import (
	"hash/fnv"
	"sort"
	"strings"
	"unicode"

	"m31labs.dev/corkscrewdb"
	"m31labs.dev/greenware/det"
)

// DefaultEmbedDim is the dimension of the built-in deterministic feature-hashing
// embedder used when no external neural embedding provider (such as EOS) is
// supplied. It is strictly deterministic, pure Go, and runs with zero network
// or GPU dependencies.
const DefaultEmbedDim = 128

// SparseVocabDim is the deterministic hashed sparse channel vocabulary size
// used alongside dense and BM25F retrieval in CorkScrewDB SearchMulti.
const SparseVocabDim = 65536

// LexicalHashProvider is a deterministic, zero-dependency embedding provider
// combining engineering-aware tokens (preserving signed SI dimensions like
// `-0.5m`, units, operators, socket roles, and diagnostic codes like GW-ACCEPT),
// bigrams, and character trigrams into a unit-length float32 vector via signed
// feature hashing. It implements corkscrewdb.EmbeddingProvider.
type LexicalHashProvider struct {
	dim int
}

// NewLexicalHashProvider returns a deterministic offline embedder of dimension dim.
func NewLexicalHashProvider(dim int) *LexicalHashProvider {
	if dim <= 0 {
		dim = DefaultEmbedDim
	}
	return &LexicalHashProvider{dim: dim}
}

func (p *LexicalHashProvider) Dim() int            { return p.dim }
func (p *LexicalHashProvider) Close() error        { return nil }
func (p *LexicalHashProvider) ProviderID() string  { return "greenware-lexical-hash-v2" }
func (p *LexicalHashProvider) Deterministic() bool { return true }

func (p *LexicalHashProvider) Encode(text string) ([]float32, error) {
	return p.embed(text), nil
}

func (p *LexicalHashProvider) EncodeBatch(texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = p.embed(t)
	}
	return out, nil
}

// SparseEncode builds a deterministic, sorted, L2-normalized CorkScrewDB
// SparseVector preserving signed SI dimensions, units, operators, socket roles,
// and failure codes for exact engineering multi-channel recall.
func SparseEncode(text string) *corkscrewdb.SparseVector {
	tokens := splitEngineeringTokens(text)
	if len(tokens) == 0 {
		return nil
	}
	acc := make(map[uint32]float64, len(tokens)*2)
	add := func(feat string, weight float64) {
		h := fnv.New32a()
		_, _ = h.Write([]byte(feat))
		idx := h.Sum32() % SparseVocabDim
		acc[idx] += weight
	}
	for i, tok := range tokens {
		w := 1.0
		if isEngineeringSpecial(tok) {
			w = 2.5 // boost signed dimensions, diagnostic codes, and operators
		}
		add("u:"+tok, w)
		if i+1 < len(tokens) {
			add("b:"+tok+"_"+tokens[i+1], 0.75)
		}
	}
	indices := make([]uint32, 0, len(acc))
	for idx := range acc {
		indices = append(indices, idx)
	}
	sort.Slice(indices, func(i, j int) bool { return indices[i] < indices[j] })

	var normSq float64
	for _, idx := range indices {
		v := acc[idx]
		normSq += float64(v * v)
	}
	if normSq <= 1e-18 {
		return nil
	}
	inv := 1.0 / det.Sqrt(normSq)
	vals := make([]float32, len(indices))
	for i, idx := range indices {
		vals[i] = det.Round32(float64(acc[idx] * inv))
	}
	return &corkscrewdb.SparseVector{
		Indices: indices,
		Values:  vals,
	}
}

func (p *LexicalHashProvider) embed(text string) []float32 {
	vec := make([]float64, p.dim)
	tokens := splitEngineeringTokens(text)
	if len(tokens) == 0 {
		out := make([]float32, p.dim)
		out[0] = 1
		return out
	}

	addFeature := func(feat string, weight float64) {
		h := fnv.New64a()
		_, _ = h.Write([]byte(feat))
		sum := h.Sum64()
		idx := int(sum % uint64(p.dim))
		sign := 1.0
		if (sum>>63)&1 == 1 {
			sign = -1.0
		}
		vec[idx] += float64(sign * weight)
	}

	for i, tok := range tokens {
		w := 2.0
		if isEngineeringSpecial(tok) {
			w = 3.2
		}
		addFeature("u:"+tok, w)
		if i+1 < len(tokens) {
			addFeature("b:"+tok+"_"+tokens[i+1], 1.25)
		}
		if len(tok) >= 3 && !isEngineeringSpecial(tok) {
			padded := "^" + tok + "$"
			for k := 0; k+3 <= len(padded); k++ {
				addFeature("g:"+padded[k:k+3], 0.45)
			}
		}
	}

	var normSq float64
	for _, v := range vec {
		normSq += float64(v * v)
	}
	out := make([]float32, p.dim)
	if normSq <= 1e-18 {
		out[0] = 1
		return out
	}
	inv := 1.0 / det.Sqrt(normSq)
	for i, v := range vec {
		out[i] = det.Round32(float64(v * inv))
	}
	return out
}

func isEngineeringSpecial(tok string) bool {
	if len(tok) == 0 {
		return false
	}
	if tok[0] == '-' || tok[0] == '+' || strings.HasPrefix(tok, "gw-") ||
		strings.HasPrefix(tok, "socket.") || strings.ContainsAny(tok, "<>=") {
		return true
	}
	return tok[0] >= '0' && tok[0] <= '9'
}

// splitEngineeringTokens splits Greenware source and CAD queries into semantic
// tokens while preserving signed SI dimensions (`-0.5m`, `+25mm`, `45deg`),
// comparison operators (`<=`, `>=`, `==`, `!=`), diagnostic codes (`gw-accept`),
// and qualified socket roles (`socket.mount`).
func splitEngineeringTokens(s string) []string {
	var out []string
	runes := []rune(s)
	n := len(runes)
	i := 0
	for i < n {
		r := runes[i]
		// 1. Two-char comparison operators.
		if i+1 < n && (r == '<' || r == '>' || r == '=' || r == '!') && runes[i+1] == '=' {
			out = append(out, string(runes[i:i+2]))
			i += 2
			continue
		}
		// 2. Signed or unsigned numeric literals with optional decimal and SI unit suffix (e.g. -0.5m, +25mm, 45deg).
		isSignedNum := (r == '-' || r == '+') && i+1 < n && (unicode.IsDigit(runes[i+1]) || (runes[i+1] == '.' && i+2 < n && unicode.IsDigit(runes[i+2])))
		if isSignedNum || unicode.IsDigit(r) {
			j := i
			if runes[j] == '-' || runes[j] == '+' {
				j++
			}
			for j < n && (unicode.IsDigit(runes[j]) || runes[j] == '.') {
				j++
			}
			// Optional unit letters (m, mm, cm, deg, rad, m2, m3).
			for j < n && (unicode.IsLetter(runes[j]) || unicode.IsDigit(runes[j])) {
				j++
			}
			out = append(out, strings.ToLower(string(runes[i:j])))
			i = j
			continue
		}
		// 3. Diagnostic codes like GW-ACCEPT / GW-FIELD-RANGE and qualified socket.foo.
		if unicode.IsLetter(r) {
			j := i
			for j < n && (unicode.IsLetter(runes[j]) || unicode.IsDigit(runes[j]) || runes[j] == '-' || runes[j] == '.') {
				// Stop camelCase split inside plain words only if not GW- or socket.
				if runes[j] == '-' && !(j >= i+2 && strings.EqualFold(string(runes[i:i+2]), "gw")) {
					break
				}
				if runes[j] == '.' && !strings.EqualFold(string(runes[i:j]), "socket") {
					break
				}
				j++
			}
			word := string(runes[i:j])
			lw := strings.ToLower(word)
			if strings.HasPrefix(lw, "gw-") || strings.HasPrefix(lw, "socket.") {
				out = append(out, lw)
				i = j
				continue
			}
			// Standard camelCase identifier split for normal words.
			k := i
			var cur strings.Builder
			for k < n && (unicode.IsLetter(runes[k]) || unicode.IsDigit(runes[k])) {
				if k > i && unicode.IsUpper(runes[k]) && unicode.IsLower(runes[k-1]) {
					if cur.Len() > 0 {
						out = append(out, strings.ToLower(cur.String()))
						cur.Reset()
					}
				}
				cur.WriteRune(runes[k])
				k++
			}
			if cur.Len() > 0 {
				out = append(out, strings.ToLower(cur.String()))
			}
			i = k
			continue
		}
		i++
	}
	return out
}
