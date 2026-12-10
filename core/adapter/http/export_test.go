package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danmo-ai/danmo-novel/core/service/books"
	"github.com/danmo-ai/danmo-novel/core/store/sqlite"
)

func exportTestServer(t *testing.T, root, bookID string) *httptest.Server {
	t.Helper()
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	snap, err := books.LoadBook(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBook(context.Background(), bookID, root, snap.Summary.Title, snap.Revision, false); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewRouter(&App{Store: store}))
	t.Cleanup(server.Close)
	return server
}

func TestExportDocxRouteServesBookAsWord(t *testing.T) {
	root, _, err := books.CreateDemoBook(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := exportTestServer(t, root, books.DemoBookID)

	res, err := http.Get(server.URL + "/api/books/" + books.DemoBookID + "/export/docx")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("export: %d %s", res.StatusCode, raw)
	}
	if ct := res.Header.Get("Content-Type"); !strings.Contains(ct, "wordprocessingml.document") {
		t.Fatalf("unexpected content type %q", ct)
	}
	if cd := res.Header.Get("Content-Disposition"); !strings.Contains(cd, "filename*=UTF-8''") {
		t.Fatalf("missing UTF-8 filename in %q", cd)
	}
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("response is not a docx: %v", err)
	}
	var document string
	for _, f := range reader.File {
		if f.Name != "word/document.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		document = string(data)
	}
	if document == "" {
		t.Fatal("docx has no word/document.xml")
	}
	for _, want := range []string{"雾港", "第1章 图纸"} {
		if !strings.Contains(document, want) {
			t.Errorf("document.xml missing %q", want)
		}
	}
	if strings.Contains(document, `w:pStyle w:val="Heading2"`) {
		t.Error("chapters must be first-level headings")
	}
}

// 超过一册时返回 zip，里面是每个都能独立打开的 .docx。
func TestExportDocxRouteZipsFilesWhenSplit(t *testing.T) {
	root, _, err := books.CreateDemoBook(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := exportTestServer(t, root, books.DemoBookID)

	// 示例书 3 章，按每册 1 章导出应得到 3 个 docx。
	res, err := http.Get(server.URL + "/api/books/" + books.DemoBookID + "/export/docx?perFile=1")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("export: %d %s", res.StatusCode, raw)
	}
	if ct := res.Header.Get("Content-Type"); !strings.Contains(ct, "zip") {
		t.Fatalf("unexpected content type %q", ct)
	}
	if cd := res.Header.Get("Content-Disposition"); !strings.Contains(cd, ".zip") || !strings.Contains(cd, "filename*=UTF-8''") {
		t.Fatalf("unexpected content disposition %q", cd)
	}
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("response is not a zip: %v", err)
	}
	var names []string
	for _, f := range reader.File {
		names = append(names, f.Name)
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := zip.NewReader(bytes.NewReader(data), int64(len(data))); err != nil {
			t.Errorf("entry %q is not a docx: %v", f.Name, err)
		}
	}
	if len(names) != 3 {
		t.Fatalf("expected 3 docx entries, got %v", names)
	}
	for _, want := range []string{"（第1-1章）.docx", "（第2-2章）.docx", "（第3-3章）.docx"} {
		if !strings.Contains(strings.Join(names, ","), want) {
			t.Errorf("missing entry %q in %v", want, names)
		}
	}
}

func TestExportDocxRouteRejectsBookWithoutProse(t *testing.T) {
	lib := t.TempDir()
	root, err := books.CreateBookScaffold(lib, "empty-book", "空书", "悬疑")
	if err != nil {
		t.Fatal(err)
	}
	server := exportTestServer(t, root, "empty-book")

	res, err := http.Get(server.URL + "/api/books/empty-book/export/docx")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusUnprocessableEntity {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("expected 422, got %d %s", res.StatusCode, raw)
	}
}
