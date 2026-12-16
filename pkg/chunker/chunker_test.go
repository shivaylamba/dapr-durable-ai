package chunker

import (
	"errors"
	"strings"
	"testing"
)

func TestWindowRespectsSizeAndOverlap(t *testing.T) {
	text := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 200)
	got := Window(text, 300, 40)
	if len(got) < 20 {
		t.Fatalf("expected many windows, got %d", len(got))
	}
	for i, w := range got {
		if n := len([]rune(w)); n > 300 {
			t.Fatalf("window %d has %d chars, over the limit", i, n)
		}
	}
	// Overlap: the start of window 1 must appear near the end of window 0.
	if !strings.Contains(got[0], got[1][:20]) {
		t.Fatalf("windows do not overlap: %q / %q", got[0][len(got[0])-60:], got[1][:40])
	}
}

func TestWindowIsDeterministic(t *testing.T) {
	// Chunk ordinals are idempotency keys, so the same bytes must always
	// produce the same chunks.
	text := strings.Repeat("alpha beta gamma.\n\nDelta epsilon zeta eta theta. ", 150)
	a, b := Window(text, 500, 60), Window(text, 500, 60)
	if len(a) != len(b) {
		t.Fatalf("lengths differ: %d vs %d", len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("window %d differs", i)
		}
	}
}

func TestMarkdownKeepsHeadings(t *testing.T) {
	md := "intro text\n\n# Workflows\nDurable things.\n\n## Timers\nSleep for a year.\n"
	pieces, kind, err := Chunk("guide.md", "", []byte(md), DefaultOptions)
	if err != nil {
		t.Fatal(err)
	}
	if kind != "markdown" || len(pieces) != 3 {
		t.Fatalf("kind=%s pieces=%d", kind, len(pieces))
	}
	if pieces[1].Metadata["heading"] != "Workflows" || pieces[2].Metadata["heading"] != "Timers" {
		t.Fatalf("headings lost: %+v", pieces)
	}
}

func TestCSVChunksRows(t *testing.T) {
	var b strings.Builder
	b.WriteString("id,name\n")
	for i := 0; i < 120; i++ {
		b.WriteString("1,x\n")
	}
	pieces, _, err := Chunk("data.csv", "", []byte(b.String()), DefaultOptions)
	if err != nil {
		t.Fatal(err)
	}
	if len(pieces) != 3 {
		t.Fatalf("want 3 chunks of 50 rows, got %d", len(pieces))
	}
	if !strings.Contains(pieces[0].Text, "id: 1; name: x") {
		t.Fatalf("unexpected row rendering: %q", pieces[0].Text[:40])
	}
}

func TestUnsupported(t *testing.T) {
	_, _, err := Chunk("photo.png", "image/png", []byte{1, 2, 3}, DefaultOptions)
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("want ErrUnsupported, got %v", err)
	}
}
