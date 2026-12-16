// Package chunker turns raw document bytes into retrieval-sized pieces.
//
// Extraction is format-specific; windowing is shared. Every piece carries the
// metadata a citation needs (heading, page, row range).
package chunker

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Piece is one chunk of text plus where it came from.
type Piece struct {
	Text     string
	Metadata map[string]string
}

// Options controls window size and overlap, in characters.
type Options struct {
	Size    int
	Overlap int
}

// DefaultOptions matches the reference architecture's sample.
var DefaultOptions = Options{Size: 1200, Overlap: 150}

// ErrUnsupported is returned for content the service cannot extract text from.
var ErrUnsupported = errors.New("unsupported content type")

// Chunk extracts and windows body. It returns the pieces and the extractor name.
func Chunk(filename, contentType string, body []byte, o Options) ([]Piece, string, error) {
	if o.Size <= 0 {
		o = DefaultOptions
	}
	if o.Overlap < 0 || o.Overlap >= o.Size {
		o.Overlap = o.Size / 8
	}
	kind := kindOf(filename, contentType)
	var (
		out []Piece
		err error
	)
	switch kind {
	case "markdown":
		out = markdown(string(body), o)
	case "csv":
		out, err = csvRows(body, 50)
	case "json":
		out = jsonDoc(body, o)
	case "html":
		out = plain(stripHTML(string(body)), o, nil)
	case "pdf":
		out, err = pdfPages(body, o)
	case "text":
		out = plain(string(body), o, nil)
	default:
		return nil, kind, fmt.Errorf("%w: %s (%s)", ErrUnsupported, contentType, filepath.Ext(filename))
	}
	if err != nil {
		return nil, kind, err
	}
	kept := out[:0]
	for _, p := range out {
		if strings.TrimSpace(p.Text) == "" {
			continue
		}
		if p.Metadata == nil {
			p.Metadata = map[string]string{}
		}
		p.Metadata["extractor"] = kind
		kept = append(kept, p)
	}
	return kept, kind, nil
}

func kindOf(filename, contentType string) string {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".md", ".markdown", ".mdx":
		return "markdown"
	case ".csv", ".tsv":
		return "csv"
	case ".json":
		return "json"
	case ".html", ".htm":
		return "html"
	case ".pdf":
		return "pdf"
	case ".txt", ".log", ".rst", ".yaml", ".yml":
		return "text"
	}
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	switch {
	case ct == "text/markdown":
		return "markdown"
	case ct == "text/csv":
		return "csv"
	case ct == "application/json":
		return "json"
	case ct == "text/html":
		return "html"
	case ct == "application/pdf":
		return "pdf"
	case strings.HasPrefix(ct, "text/"):
		return "text"
	}
	return "unknown"
}

var headingRe = regexp.MustCompile(`(?m)^(#{1,6})\s+(.+?)\s*#*\s*$`)

// markdown splits on headings so a chunk never straddles two sections, then
// windows each section and records the heading for citations.
func markdown(text string, o Options) []Piece {
	locs := headingRe.FindAllStringSubmatchIndex(text, -1)
	if len(locs) == 0 {
		return plain(text, o, nil)
	}
	var out []Piece
	if pre := text[:locs[0][0]]; strings.TrimSpace(pre) != "" {
		out = append(out, plain(pre, o, nil)...)
	}
	for i, loc := range locs {
		end := len(text)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		heading := text[loc[4]:loc[5]]
		out = append(out, plain(text[loc[0]:end], o, map[string]string{"heading": heading})...)
	}
	return out
}

func plain(text string, o Options, meta map[string]string) []Piece {
	var out []Piece
	for _, w := range Window(text, o.Size, o.Overlap) {
		m := make(map[string]string, len(meta)+1)
		for k, v := range meta {
			m[k] = v
		}
		out = append(out, Piece{Text: w, Metadata: m})
	}
	return out
}

// Window splits text into pieces of at most size characters with the given
// overlap, preferring to cut at a paragraph, then a sentence, then a space.
func Window(text string, size, overlap int) []string {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if text == "" {
		return nil
	}
	r := []rune(text)
	if len(r) <= size {
		return []string{text}
	}
	var out []string
	start := 0
	for start < len(r) {
		end := start + size
		if end >= len(r) {
			out = append(out, strings.TrimSpace(string(r[start:])))
			break
		}
		end = cut(r, start, end)
		out = append(out, strings.TrimSpace(string(r[start:end])))
		next := end - overlap
		if next <= start {
			next = end
		}
		start = next
	}
	return out
}

// cut looks back from end, within the last quarter of the window, for a
// natural boundary.
func cut(r []rune, start, end int) int {
	floor := end - (end-start)/4
	for i := end; i > floor; i-- {
		if r[i-1] == '\n' && i-2 >= start && r[i-2] == '\n' {
			return i
		}
	}
	for i := end; i > floor; i-- {
		if (r[i-1] == '.' || r[i-1] == '!' || r[i-1] == '?' || r[i-1] == '\n') && i < len(r) && (r[i] == ' ' || r[i] == '\n') {
			return i
		}
	}
	for i := end; i > floor; i-- {
		if r[i-1] == ' ' {
			return i
		}
	}
	return end
}

func csvRows(body []byte, rowsPerChunk int) ([]Piece, error) {
	rd := csv.NewReader(bytes.NewReader(body))
	rd.FieldsPerRecord = -1
	rd.LazyQuotes = true
	rows, err := rd.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse csv: %w", err)
	}
	if len(rows) < 2 {
		return nil, nil
	}
	header := rows[0]
	var out []Piece
	for i := 1; i < len(rows); i += rowsPerChunk {
		j := min(i+rowsPerChunk, len(rows))
		var b strings.Builder
		for _, row := range rows[i:j] {
			for c, v := range row {
				name := "col" + strconv.Itoa(c+1)
				if c < len(header) && header[c] != "" {
					name = header[c]
				}
				if c > 0 {
					b.WriteString("; ")
				}
				b.WriteString(name + ": " + v)
			}
			b.WriteByte('\n')
		}
		out = append(out, Piece{Text: b.String(), Metadata: map[string]string{
			"rows": fmt.Sprintf("%d-%d", i, j-1), "columns": strings.Join(header, ","),
		}})
	}
	return out, nil
}

func jsonDoc(body []byte, o Options) []Piece {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return plain(string(body), o, nil)
	}
	pretty, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return plain(string(body), o, nil)
	}
	return plain(string(pretty), o, nil)
}

var (
	scriptRe = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	tagRe    = regexp.MustCompile(`(?s)<[^>]+>`)
	blankRe  = regexp.MustCompile(`\n{3,}`)
)

func stripHTML(s string) string {
	s = scriptRe.ReplaceAllString(s, " ")
	s = tagRe.ReplaceAllString(s, "\n")
	r := strings.NewReplacer("&nbsp;", " ", "&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'")
	return blankRe.ReplaceAllString(r.Replace(s), "\n\n")
}

// ValidUTF8 replaces invalid byte sequences so text is always storable.
func ValidUTF8(b []byte) []byte {
	if utf8.Valid(b) {
		return b
	}
	return bytes.ToValidUTF8(b, []byte("�"))
}

// Supported reports whether text can be extracted from a file of this name and type.
func Supported(filename, contentType string) bool { return kindOf(filename, contentType) != "unknown" }
