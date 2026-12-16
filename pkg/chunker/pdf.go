package chunker

import (
	"bytes"
	"fmt"
	"strconv"

	"github.com/ledongthuc/pdf"
)

// pdfPages extracts text page by page and records the page number.
func pdfPages(body []byte, o Options) ([]Piece, error) {
	rd, err := pdf.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return nil, fmt.Errorf("open pdf: %w", err)
	}
	var out []Piece
	for i := 1; i <= rd.NumPage(); i++ {
		page := rd.Page(i)
		if page.V.IsNull() {
			continue
		}
		text, err := page.GetPlainText(nil)
		if err != nil {
			return nil, fmt.Errorf("pdf page %d: %w", i, err)
		}
		out = append(out, plain(text, o, map[string]string{"page": strconv.Itoa(i)})...)
	}
	return out, nil
}
