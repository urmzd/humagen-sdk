//go:build linux || darwin

package extractor

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/urmzd/humagen-sdk/rag/types"
)

// A document well inside PDFMaxInputBytes is read: the worker's memory limit
// leaves it the memory that takes.
func TestPDFReadsALargeDocument(t *testing.T) {
	small := testPDFText("Invoice 4417")
	padding := bytes.Repeat([]byte("% a comment, which a reader skips\n"), 8<<20/34)
	// The offsets at the end are those of the copy at the start.
	data := bytes.Join([][]byte{small, padding, small}, nil)
	doc, err := (&PDF{}).Extract(context.Background(), &types.RawDocument{Data: data, SourceURI: "large.pdf"})
	if err != nil {
		t.Fatalf("a PDF of %d MB: %v", len(data)>>20, err)
	}
	if len(doc.Sections) != 1 || doc.Sections[0].Variants[0].Text != "Invoice 4417" {
		t.Fatalf("sections = %+v, want the one page's text", doc.Sections)
	}
}

// The limit leaves a worker the use of its budget, and ends one that takes
// more. This test runs itself again as that worker, because a limit cannot be
// lifted.
func TestPDFWorkerMemoryIsBounded(t *testing.T) {
	const child = "HUMAGEN_TEST_PDF_MEMORY"
	if os.Getenv(child) == "1" {
		if err := constrainPDFWorker(); err != nil {
			t.Fatal(err)
		}
		var held [][]byte
		hold := func(size int) {
			for range size >> 20 {
				held = append(held, bytes.Repeat([]byte{1}, 1<<20))
			}
		}
		hold(pdfWorkerMemoryBytes / 8)
		fmt.Println("worker: held an eighth")
		hold(2 * pdfWorkerMemoryBytes)
		fmt.Println("worker: held twice the budget in", len(held), "parts")
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestPDFWorkerMemoryIsBounded$") //nolint:gosec // this test binary
	cmd.Env = append(os.Environ(), child+"=1")
	out, err := cmd.CombinedOutput()
	if !strings.Contains(string(out), "worker: held an eighth") {
		t.Fatalf("the worker ended before it had used its budget: %v\n%s", err, out)
	}
	if err == nil || strings.Contains(string(out), "worker: held twice") {
		t.Fatalf("the worker was not ended: %v\n%s", err, out)
	}
}
