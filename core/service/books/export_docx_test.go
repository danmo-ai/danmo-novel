package books

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danmo-ai/danmo-novel/core/domain"
)

func exportFixture() domain.BookSnapshot {
	return domain.BookSnapshot{
		Summary: domain.BookSummary{Title: "雾港", Genre: "悬疑"},
		Volumes: []domain.VolumeInfo{{Volume: 1, FileName: "v01.md"}},
		Units: []domain.UnitInfo{
			{UnitID: "v01-U1", Volume: 1, Index: 1, ProseRaw: "## 第1章 图纸\n\n雾从防波堤外面压进来。\n\n林岸把图纸摊开。\n\n---\n\n## 第2章 下潜\n\n水下没有光。"},
			{UnitID: "v01-U2", Volume: 1, Index: 2, ProseRaw: "## 第3章 上浮\n\n他在通道口停了八秒。"},
		},
		Files: map[string]string{
			"outline/volumes/v01.md": "# 卷纲 · v01\n- schema_version: 1\n- title: 第一卷 · 舱单\n",
		},
	}
}

func docxFiles(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("docx is not a zip: %v", err)
	}
	files := map[string][]byte{}
	for _, f := range reader.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[f.Name] = raw
	}
	return files
}

func docxPart(t *testing.T, data []byte, name string) []byte {
	t.Helper()
	files := docxFiles(t, data)
	part, ok := files[name]
	if !ok {
		t.Fatalf("docx missing %s", name)
	}
	return part
}

// 卷名/卷号不进成书文件：卷是生产结构，不是排版层级；每章都是一级标题。
func TestBuildBookDOCXIncludesChaptersAsH1(t *testing.T) {
	data, err := BuildBookDOCX(exportFixture())
	if err != nil {
		t.Fatalf("BuildBookDOCX: %v", err)
	}
	files := docxFiles(t, data)
	for _, required := range []string{"[Content_Types].xml", "_rels/.rels", "word/document.xml", "word/styles.xml", "docProps/core.xml"} {
		if _, ok := files[required]; !ok {
			t.Fatalf("docx missing %s", required)
		}
	}

	doc := string(files["word/document.xml"])
	for _, want := range []string{"雾港", "第1章 图纸", "第2章 下潜", "第3章 上浮", "水下没有光。"} {
		if !strings.Contains(doc, want) {
			t.Errorf("document.xml missing %q\n%s", want, doc)
		}
	}
	// 卷名不进成书文件：卷是生产结构，不是排版层级。
	for _, unwanted := range []string{"舱单", "第1卷", "第一卷"} {
		if strings.Contains(doc, unwanted) {
			t.Errorf("document.xml should not contain volume heading %q", unwanted)
		}
	}
	// 每章都是一级标题。
	if got, want := strings.Count(doc, `w:pStyle w:val="Heading1"`), 3; got != want {
		t.Errorf("expected %d Heading1 chapter titles, got %d", want, got)
	}
	if strings.Contains(doc, `w:pStyle w:val="Heading2"`) {
		t.Error("chapters must not be rendered as Heading2")
	}
	if a, b := strings.Index(doc, "第1章 图纸"), strings.Index(doc, "第2章 下潜"); a < 0 || b < 0 || a >= b {
		t.Errorf("chapters are not in reading order: first=%d second=%d", a, b)
	}
	if a, b := strings.Index(doc, "第2章 下潜"), strings.Index(doc, "第3章 上浮"); a < 0 || b < 0 || a >= b {
		t.Errorf("chapters spanning units are not in reading order: first=%d second=%d", a, b)
	}

	decoder := xml.NewDecoder(strings.NewReader(doc))
	for {
		if _, err := decoder.Token(); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("document.xml is not well-formed: %v", err)
		}
	}
}

// 正文文件在但读不出来（iCloud 占位文件）时整本拒绝，不导出缺章的 Word。
func TestBuildBookDOCXRejectsUnreadableProse(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "units"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "units", "v01-U2.md"), []byte("## 第2章 乙\n\n正文。"), 0o644); err != nil {
		t.Fatal(err)
	}
	// v01-U1 的文件在盘上，但 LoadBook 没能读出内容（iCloud 占位文件的真实表现）。
	if err := os.WriteFile(filepath.Join(root, "units", "v01-U1.md"), []byte("## 第1章 甲\n\n正文。"), 0o644); err != nil {
		t.Fatal(err)
	}
	snap := domain.BookSnapshot{
		Summary: domain.BookSummary{Title: "半本地书", RootPath: root},
		Units: []domain.UnitInfo{
			{UnitID: "v01-U1", Volume: 1, Index: 1, ProsePath: "units/v01-U1.md"},
			{UnitID: "v01-U2", Volume: 1, Index: 2, ProsePath: "units/v01-U2.md", ProseRaw: "## 第2章 乙\n\n正文。"},
		},
	}
	_, err := BuildBookDOCX(snap)
	var unreadable *UnreadableProseError
	if !errors.As(err, &unreadable) {
		t.Fatalf("expected UnreadableProseError, got %v", err)
	}
	if len(unreadable.Units) != 1 || unreadable.Units[0] != "v01-U1" {
		t.Fatalf("unexpected unreadable units: %v", unreadable.Units)
	}
	if !strings.Contains(err.Error(), "v01-U1") {
		t.Errorf("error should name the unreadable unit: %v", err)
	}
}

// 一章一个 H1：分册后每册仍按一级标题列出自己的章。
func TestBuildBookDOCXFilesSplitsEvery200Chapters(t *testing.T) {
	snap := manyChaptersSnapshot(450)
	files, err := BuildBookDOCXFiles(snap, DefaultChaptersPerFile)
	if err != nil {
		t.Fatalf("BuildBookDOCXFiles: %v", err)
	}
	if len(files) != 3 {
		t.Fatalf("450 chapters at 200 per file should yield 3 files, got %d", len(files))
	}
	for i, want := range []string{"长篇（第1-200章）.docx", "长篇（第201-400章）.docx", "长篇（第401-450章）.docx"} {
		if files[i].Name != want {
			t.Errorf("file %d name = %q, want %q", i, files[i].Name, want)
		}
	}
	// 每册只装自己的章，且首尾章号接得上，不从头重数。
	for i, wantCount := range []int{200, 200, 50} {
		doc := string(docxPart(t, files[i].Data, "word/document.xml"))
		if got := strings.Count(doc, `w:pStyle w:val="Heading1"`); got != wantCount {
			t.Errorf("file %d has %d chapters, want %d", i, got, wantCount)
		}
	}
	first := string(docxPart(t, files[0].Data, "word/document.xml"))
	last := string(docxPart(t, files[2].Data, "word/document.xml"))
	if !strings.Contains(first, "第1章") || strings.Contains(first, "第201章") {
		t.Error("first file should hold chapters 1-200 only")
	}
	if !strings.Contains(last, "第401章") || !strings.Contains(last, "第450章") || strings.Contains(last, "第200章") {
		t.Error("last file should hold chapters 401-450 only")
	}
}

// 不超过一册时仍是单个 .docx，文件名不带章范围。
func TestBuildBookDOCXFilesKeepsSmallBookInOneFile(t *testing.T) {
	files, err := BuildBookDOCXFiles(exportFixture(), DefaultChaptersPerFile)
	if err != nil {
		t.Fatalf("BuildBookDOCXFiles: %v", err)
	}
	if len(files) != 1 || files[0].Name != "雾港.docx" {
		t.Fatalf("unexpected files: %+v", files)
	}
}

// 分册打成的 zip 里每个条目都是能独立打开的 docx。
func TestZipDOCXFilesProducesReadableDocxEntries(t *testing.T) {
	files, err := BuildBookDOCXFiles(manyChaptersSnapshot(3), 1)
	if err != nil {
		t.Fatalf("BuildBookDOCXFiles: %v", err)
	}
	archive, err := ZipDOCXFiles(files)
	if err != nil {
		t.Fatalf("ZipDOCXFiles: %v", err)
	}
	entries := docxFiles(t, archive)
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries, got %d: %v", len(entries), entries)
	}
	for name, data := range entries {
		if !strings.HasSuffix(name, ".docx") {
			t.Errorf("unexpected entry %q", name)
		}
		if _, err := zip.NewReader(bytes.NewReader(data), int64(len(data))); err != nil {
			t.Errorf("entry %q is not a docx: %v", name, err)
		}
	}
}

// manyChaptersSnapshot 造一本 chapters 章的纯数据书稿，用来验证分册。
func manyChaptersSnapshot(chapters int) domain.BookSnapshot {
	var b strings.Builder
	for n := 1; n <= chapters; n++ {
		fmt.Fprintf(&b, "## 第%d章 标题%d\n\n第%d章的正文。\n\n", n, n, n)
	}
	return domain.BookSnapshot{
		Summary: domain.BookSummary{Title: "长篇"},
		Units:   []domain.UnitInfo{{UnitID: "v01-U1", Volume: 1, Index: 1, ProseRaw: b.String()}},
	}
}

// 书名里的路径字符不能出现在文件名里。
func TestExportFileStemSanitizesTitle(t *testing.T) {
	if got := ExportFileStem(` 雾港/夜航:v2 `); got != "雾港 夜航 v2" {
		t.Errorf("unexpected stem %q", got)
	}
	if got := ExportFileStem("   "); got != "book" {
		t.Errorf("empty title should fall back to book, got %q", got)
	}
}

func TestBuildBookDOCXWithoutProseIsRejected(t *testing.T) {
	snap := exportFixture()
	for i := range snap.Units {
		snap.Units[i].ProseRaw = ""
	}
	if _, err := BuildBookDOCX(snap); !errors.Is(err, ErrNoExportableProse) {
		t.Fatalf("expected ErrNoExportableProse, got %v", err)
	}
}

func TestParseProseChaptersMirrorsWriter(t *testing.T) {
	raw := "## 第1章\n\n甲。\n\n乙。\n\n---\n\n## 第2章 标题\n\n丙。"
	chapters := ParseProseChapters(raw)
	if len(chapters) != 2 {
		t.Fatalf("expected 2 chapters, got %d: %+v", len(chapters), chapters)
	}
	if chapters[0].Heading() != "第1章" || len(chapters[0].Paragraphs) != 2 {
		t.Fatalf("unexpected first chapter: %+v", chapters[0])
	}
	if chapters[1].Heading() != "第2章 标题" || chapters[1].Paragraphs[0] != "丙。" {
		t.Fatalf("unexpected second chapter: %+v", chapters[1])
	}
}

// H1 是作者手改稿件常见的起章写法：`# 章名` 也要拆成一章。
func TestParseProseChaptersSplitsOnH1Titles(t *testing.T) {
	raw := "# 图纸\n\n雾压进来。\n\n# 下潜\n\n水下没有光。"
	chapters := ParseProseChapters(raw)
	if len(chapters) != 2 {
		t.Fatalf("expected 2 H1 chapters, got %d: %+v", len(chapters), chapters)
	}
	if chapters[0].Title != "图纸" || chapters[1].Title != "下潜" {
		t.Fatalf("unexpected titles: %+v", chapters)
	}
	if chapters[0].Number != 0 {
		t.Fatalf("H1 titles carry no chapter number, got %d", chapters[0].Number)
	}
}

// H1 带章号与 H2 混排时，以带章号的标题为准，且按一级标题输出。
func TestParseProseChaptersAcceptsNumberedH1(t *testing.T) {
	raw := "# 第7章 夹层\n\n甲。\n\n## 第8章 上浮\n\n乙。"
	chapters := ParseProseChapters(raw)
	if len(chapters) != 2 || chapters[0].Heading() != "第7章 夹层" || chapters[1].Heading() != "第8章 上浮" {
		t.Fatalf("unexpected chapters: %+v", chapters)
	}
}

// 缺号的章按阅读顺序补号，保证 Word 里每章都有连续编号。
func TestBuildBookDOCXNumbersUnnumberedH1Chapters(t *testing.T) {
	snap := domain.BookSnapshot{
		Summary: domain.BookSummary{Title: "无号书"},
		Units: []domain.UnitInfo{
			{UnitID: "v01-U1", Volume: 1, Index: 1, ProseRaw: "## 第1章 起\n\n甲。"},
			{UnitID: "v01-U2", Volume: 1, Index: 2, ProseRaw: "# 承\n\n乙。\n\n# 转\n\n丙。"},
		},
	}
	data, err := BuildBookDOCX(snap)
	if err != nil {
		t.Fatalf("BuildBookDOCX: %v", err)
	}
	doc := string(docxPart(t, data, "word/document.xml"))
	for _, want := range []string{"第1章 起", "第2章 承", "第3章 转"} {
		if !strings.Contains(doc, want) {
			t.Errorf("document.xml missing %q\n%s", want, doc)
		}
	}
}

// 书名不是章：有 `# 书名` 但正文用 `## 第N章` 时，书名不能变成第一章。
func TestParseProseChaptersIgnoresLeadingH1BookTitle(t *testing.T) {
	raw := "# 雾港\n\n## 第1章 图纸\n\n甲。"
	chapters := ParseProseChapters(raw)
	if len(chapters) != 1 || chapters[0].Heading() != "第1章 图纸" {
		t.Fatalf("book title must not become a chapter: %+v", chapters)
	}
}

// 完全没有标题的正文不能被静默丢弃：整篇按一章导出。
func TestParseProseChaptersKeepsHeadinglessProse(t *testing.T) {
	chapters := ParseProseChapters("第一段。\n\n第二段。\n\n---\n\n第三段。")
	if len(chapters) != 1 {
		t.Fatalf("expected one headingless chapter, got %d: %+v", len(chapters), chapters)
	}
	if len(chapters[0].Paragraphs) != 3 {
		t.Fatalf("expected separators to be dropped, got %v", chapters[0].Paragraphs)
	}

	snap := domain.BookSnapshot{
		Summary: domain.BookSummary{Title: "无题书"},
		Units:   []domain.UnitInfo{{UnitID: "v01-U1", Volume: 1, Index: 1, ProseRaw: "第一段。"}},
	}
	data, err := BuildBookDOCX(snap)
	if err != nil {
		t.Fatalf("BuildBookDOCX: %v", err)
	}
	if doc := string(docxPart(t, data, "word/document.xml")); !strings.Contains(doc, "第1章") {
		t.Errorf("headingless prose should still get a chapter heading\n%s", doc)
	}
}
