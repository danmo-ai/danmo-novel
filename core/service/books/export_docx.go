package books

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/danmo-ai/danmo-novel/core/domain"
)

// ErrNoExportableProse 表示整本书还没有任何已落盘正文。
//
// 导出 Word 是「把已经定稿/成稿的正文装订起来」，不是把细纲和设定倒进文档。
// 没有正文时生成一个空壳文档只会让作者以为导出的书丢了，所以直接拒绝。
var ErrNoExportableProse = errors.New("这本书还没有可导出的正文，请先完成至少一个单元的正文")

// UnreadableProseError 表示某些单元的正文文件存在但读不出来（典型情况是
// iCloud 占位文件尚未下载到本机）。
//
// 这种情况必须拦下：LoadBook 会静默跳过读不出的文件，若照样导出，作者会拿到
// 一本"少了几章"的 Word，还以为那就是全书。
type UnreadableProseError struct {
	Units []string
}

func (e *UnreadableProseError) Error() string {
	const shown = 3
	units := e.Units
	list := strings.Join(units, "、")
	if len(units) > shown {
		list = strings.Join(units[:shown], "、") + fmt.Sprintf(" 等 %d 个单元", len(units))
	}
	return "以下单元的正文暂时读不出来，可能是还没从 iCloud 下载到本机：" + list
}

var (
	// 章标题：一级或二级标题都认，章号可有可无（有无由调用方决定是否补齐）。
	numberedChapterHeadingRe = regexp.MustCompile(`^#{1,2}\s*第\s*(\d+)\s*章\s*[:：]?\s*(.*)$`)
	plainH1HeadingRe         = regexp.MustCompile(`^#\s+(\S.*)$`)
	proseParagraphBreakRe    = regexp.MustCompile(`\n[ \t]*\n+`)
)

// ProseChapter 是正文文件里的一章：章号、章名与段落。
//
// Number 为 0 表示原文标题里没有章号（例如只用 `# 图纸` 起章）。这类章在装订时
// 会按顺序补号，Word 里每一章仍是一级标题且编号连续。
type ProseChapter struct {
	Number     int
	Title      string
	Paragraphs []string
}

// Heading 返回 Word 里使用的一级标题文本（第N章 + 空格 + 章名）。
func (c ProseChapter) Heading() string {
	title := strings.TrimSpace(c.Title)
	if c.Number <= 0 {
		return title
	}
	if title == "" {
		return fmt.Sprintf("第%d章", c.Number)
	}
	return fmt.Sprintf("第%d章 %s", c.Number, title)
}

// ParseProseChapters 把 units/<id>.md 的正文拆成章节。
//
// 拆分口径：先找带章号的标题（`# 第N章 …` 或 `## 第N章 …`，两种层级都认，因为
// 作者手改过的稿子常把章提到一级标题）；整篇都没有带章号的标题时，退回按一级
// 标题（`# …`）起章，章号留空由装订阶段顺序补齐。`---` 只是分隔线。
//
// 这样「按一级标题拆分」对 `# 章名` 的书成立，对既有 `## 第N章` 的书也不会
// 导出成空文档。
func ParseProseChapters(raw string) []ProseChapter {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(raw, "\n")

	// 先判断这篇正文用哪种起章写法：有带章号的就以它为准，避免把 `# 书名`
	// 之类的标题误当成第一章。
	numbered := false
	for _, line := range lines {
		if numberedChapterHeadingRe.MatchString(line) {
			numbered = true
			break
		}
	}
	chapterHeading := func(line string) (*ProseChapter, bool) {
		if numbered {
			if m := numberedChapterHeadingRe.FindStringSubmatch(line); m != nil {
				number, _ := strconv.Atoi(m[1])
				return &ProseChapter{Number: number, Title: strings.TrimSpace(m[2])}, true
			}
			return nil, false
		}
		if m := plainH1HeadingRe.FindStringSubmatch(line); m != nil {
			return &ProseChapter{Title: strings.TrimSpace(m[1])}, true
		}
		return nil, false
	}

	var out []ProseChapter
	var cur *ProseChapter
	var body []string

	flush := func() {
		if cur == nil {
			return
		}
		cur.Paragraphs = splitProseParagraphs(strings.Join(body, "\n"))
		out = append(out, *cur)
		cur = nil
		body = nil
	}

	for _, line := range lines {
		if heading, ok := chapterHeading(line); ok {
			flush()
			cur = heading
			continue
		}
		if cur == nil {
			continue
		}
		if strings.TrimSpace(line) == "---" {
			continue
		}
		body = append(body, line)
	}
	flush()
	// 整篇没有任何标题：不能让它静默消失，整段正文按一章装订（章号由装订阶段补）。
	if len(out) == 0 {
		paragraphs := make([]string, 0)
		for _, p := range splitProseParagraphs(raw) {
			if p != "---" {
				paragraphs = append(paragraphs, p)
			}
		}
		if len(paragraphs) > 0 {
			out = append(out, ProseChapter{Paragraphs: paragraphs})
		}
	}
	return out
}

// splitProseParagraphs 按空行切段；段内单个换行保留为 Word 的软换行。
func splitProseParagraphs(body string) []string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	blocks := proseParagraphBreakRe.Split(body, -1)
	out := make([]string, 0, len(blocks))
	for _, block := range blocks {
		if p := strings.TrimSpace(block); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// DefaultChaptersPerFile 是分册导出的默认每册章数。
//
// 上千章装进一个 Word，打开、滚动和导航都会变慢，导出的文件也不便分发；按 200
// 章切一册，既能一个文件读完一大段剧情，也不会把阅读器拖死。
const DefaultChaptersPerFile = 200

// DOCXFile 是分册导出中的一册：文件名与 .docx 内容。
type DOCXFile struct {
	Name string
	Data []byte
}

// BuildBookDOCX 把整本书的正文装订成一个 .docx：标题页 + 每一章的一级标题。
//
// 只读已落盘的 units/*.md 正文；细纲、设定、审校意见都不进这个文件。章节按单元
// 顺序（卷、序号）平铺，不插卷标题：导出的 Word 是「按 H1 拆分章节」的正文合集，
// 卷属于生产结构，不是成书的排版层级。
func BuildBookDOCX(snap domain.BookSnapshot) ([]byte, error) {
	chapters, err := collectExportChapters(snap)
	if err != nil {
		return nil, err
	}
	if len(chapters) == 0 {
		return nil, ErrNoExportableProse
	}
	return buildDOCX(exportTitle(snap), strings.TrimSpace(snap.Summary.Genre), chapters)
}

// BuildBookDOCXFiles 把整本书按每册 chaptersPerFile 章切分。
//
// 返回顺序即阅读顺序；章数不超一册时就是整本。章号沿用正文里的编号，跨册连续，
// 不会因为分册而从 1 重新数。chaptersPerFile <= 0 时取 DefaultChaptersPerFile。
func BuildBookDOCXFiles(snap domain.BookSnapshot, chaptersPerFile int) ([]DOCXFile, error) {
	chapters, err := collectExportChapters(snap)
	if err != nil {
		return nil, err
	}
	if len(chapters) == 0 {
		return nil, ErrNoExportableProse
	}
	if chaptersPerFile <= 0 {
		chaptersPerFile = DefaultChaptersPerFile
	}
	title, genre := exportTitle(snap), strings.TrimSpace(snap.Summary.Genre)
	stem := ExportFileStem(title)

	if len(chapters) <= chaptersPerFile {
		data, err := buildDOCX(title, genre, chapters)
		if err != nil {
			return nil, err
		}
		return []DOCXFile{{Name: stem + ".docx", Data: data}}, nil
	}

	files := make([]DOCXFile, 0, (len(chapters)+chaptersPerFile-1)/chaptersPerFile)
	for start := 0; start < len(chapters); start += chaptersPerFile {
		end := start + chaptersPerFile
		if end > len(chapters) {
			end = len(chapters)
		}
		batch := chapters[start:end]
		data, err := buildDOCX(title, genre, batch)
		if err != nil {
			return nil, err
		}
		files = append(files, DOCXFile{
			Name: fmt.Sprintf("%s（第%d-%d章）.docx", stem, batch[0].Number, batch[len(batch)-1].Number),
			Data: data,
		})
	}
	return files, nil
}

// ZipDOCXFiles 把分册打包成一个 zip，册名即压缩包内的文件名（摊平，不建目录）。
func ZipDOCXFiles(files []DOCXFile) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		w, err := zw.Create(f.Name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(f.Data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ExportFileStem 把书名变成安全的文件名主干（不含扩展名）。
//
// 书名是作者自由输入的，可能带路径分隔符或控制字符；这些字符直接拼进文件名会
// 破坏 Content-Disposition，落盘时也会被当成路径。
func ExportFileStem(title string) string {
	name := strings.Map(func(r rune) rune {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, strings.TrimSpace(title))
	name = strings.TrimSpace(name)
	name = strings.TrimRight(name, ". ")
	if name == "" {
		name = "book"
	}
	return name
}

func exportTitle(snap domain.BookSnapshot) string {
	if title := strings.TrimSpace(snap.Summary.Title); title != "" {
		return title
	}
	return "未命名"
}

func buildDOCX(title, genre string, chapters []ProseChapter) ([]byte, error) {
	document := renderDocumentXML(title, genre, chapters)
	coreProps := renderCorePropsXML(title)

	parts := []struct {
		name string
		data []byte
	}{
		{"[Content_Types].xml", []byte(contentTypesXML)},
		{"_rels/.rels", []byte(packageRelsXML)},
		{"docProps/core.xml", []byte(coreProps)},
		{"docProps/app.xml", []byte(appPropsXML)},
		{"word/document.xml", []byte(document)},
		{"word/styles.xml", []byte(stylesXML)},
		{"word/_rels/document.xml.rels", []byte(documentRelsXML)},
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, part := range parts {
		w, err := zw.Create(part.name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(part.data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// collectExportChapters 按阅读顺序收集全书正文。
//
// snap.Units 已按卷、单元序号排好序，这里保持该顺序而不按章号重排：章号可能重复
// 或缺失，单元顺序才是作者实际的写作与阅读顺序。缺号的章按上一章接续补号。
func collectExportChapters(snap domain.BookSnapshot) ([]ProseChapter, error) {
	out := []ProseChapter{}
	var unreadable []string
	for _, unit := range snap.Units {
		if strings.TrimSpace(unit.ProseRaw) == "" {
			// 正文为空可能是"还没写"，也可能是"文件在但读不出来"。后者若被
			// 当成没写，导出就会静默少章；用 Stat 区分，读不出来就整本拒绝。
			if snap.Summary.RootPath != "" && unit.ProsePath != "" {
				path := filepath.Join(snap.Summary.RootPath, filepath.FromSlash(unit.ProsePath))
				if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Size() > 0 {
					unreadable = append(unreadable, unit.UnitID)
				}
			}
			continue
		}
		out = append(out, ParseProseChapters(unit.ProseRaw)...)
	}
	if len(unreadable) > 0 {
		return nil, &UnreadableProseError{Units: unreadable}
	}
	for i := range out {
		if out[i].Number > 0 {
			continue
		}
		// 章号必须连续：接上一篇已编号的章，第一篇从 1 开始。
		prev := 0
		if i > 0 {
			prev = out[i-1].Number
		}
		out[i].Number = prev + 1
	}
	return out, nil
}

func renderDocumentXML(title, genre string, chapters []ProseChapter) string {
	var b strings.Builder
	b.WriteString(xml.Header)
	b.WriteString(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">`)
	b.WriteString("<w:body>")

	b.WriteString(docxParagraph("Title", title, "center"))
	if genre != "" {
		b.WriteString(docxParagraph("Subtitle", genre, "center"))
	}
	b.WriteString(docxPageBreak())

	// 每章一个一级标题：Word 的导航窗格/自动目录按章列出，卷名已去掉。
	for _, ch := range chapters {
		b.WriteString(docxParagraph("Heading1", ch.Heading(), ""))
		for _, p := range ch.Paragraphs {
			b.WriteString(docxParagraph("Normal", p, ""))
		}
	}

	b.WriteString(sectionPropertiesXML)
	b.WriteString("</w:body></w:document>")
	return b.String()
}

func docxParagraph(style, text, align string) string {
	var b strings.Builder
	b.WriteString("<w:p><w:pPr>")
	if style != "" {
		fmt.Fprintf(&b, `<w:pStyle w:val="%s"/>`, style)
	}
	if align != "" {
		fmt.Fprintf(&b, `<w:jc w:val="%s"/>`, align)
	}
	b.WriteString("</w:pPr>")
	b.WriteString(docxRun(text))
	b.WriteString("</w:p>")
	return b.String()
}

func docxRun(text string) string {
	if text == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("<w:r>")
	for i, line := range strings.Split(text, "\n") {
		if i > 0 {
			b.WriteString("<w:br/>")
		}
		if line == "" {
			continue
		}
		b.WriteString(`<w:t xml:space="preserve">`)
		b.WriteString(xmlEscape(line))
		b.WriteString("</w:t>")
	}
	b.WriteString("</w:r>")
	return b.String()
}

func docxPageBreak() string {
	return `<w:p><w:r><w:br w:type="page"/></w:r></w:p>`
}

func xmlEscape(text string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(text))
	return b.String()
}

func renderCorePropsXML(title string) string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" ` +
		`xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" ` +
		`xmlns:dcmitype="http://purl.org/dc/dcmitype/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
		`<dc:title>` + xmlEscape(title) + `</dc:title>` +
		`<dc:creator>Danmo Novel</dc:creator>` +
		`<cp:lastModifiedBy>Danmo Novel</cp:lastModifiedBy>` +
		`</cp:coreProperties>`
}

const contentTypesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>
  <Override PartName="/word/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml"/>
  <Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>
  <Override PartName="/docProps/app.xml" ContentType="application/vnd.openxmlformats-officedocument.extended-properties+xml"/>
</Types>`

const packageRelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>
  <Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/extended-properties" Target="docProps/app.xml"/>
</Relationships>`

const documentRelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>
</Relationships>`

const appPropsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties" xmlns:vt="http://schemas.openxmlformats.org/officeDocument/2006/docPropsVTypes">
  <Application>Danmo Novel</Application>
</Properties>`

const sectionPropertiesXML = `<w:sectPr>
  <w:pgSz w:w="11906" w:h="16838"/>
  <w:pgMar w:top="1440" w:right="1440" w:bottom="1440" w:left="1440" w:header="708" w:footer="708" w:gutter="0"/>
</w:sectPr>`

const stylesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:styles xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:docDefaults>
    <w:rPrDefault>
      <w:rPr>
        <w:rFonts w:ascii="Times New Roman" w:eastAsia="SimSun" w:hAnsi="Times New Roman"/>
        <w:sz w:val="24"/>
        <w:szCs w:val="24"/>
      </w:rPr>
    </w:rPrDefault>
    <w:pPrDefault>
      <w:pPr>
        <w:spacing w:line="360" w:lineRule="auto"/>
      </w:pPr>
    </w:pPrDefault>
  </w:docDefaults>
  <w:style w:type="paragraph" w:default="1" w:styleId="Normal">
    <w:name w:val="Normal"/>
    <w:qFormat/>
    <w:pPr>
      <w:ind w:firstLineChars="200" w:firstLine="480"/>
      <w:jc w:val="both"/>
    </w:pPr>
  </w:style>
  <w:style w:type="paragraph" w:styleId="Title">
    <w:name w:val="Title"/>
    <w:basedOn w:val="Normal"/>
    <w:next w:val="Normal"/>
    <w:qFormat/>
    <w:pPr>
      <w:spacing w:before="2400" w:after="480"/>
      <w:ind w:firstLine="0" w:firstLineChars="0"/>
      <w:jc w:val="center"/>
    </w:pPr>
    <w:rPr>
      <w:rFonts w:ascii="Times New Roman" w:eastAsia="SimSun" w:hAnsi="Times New Roman"/>
      <w:b/>
      <w:sz w:val="52"/>
      <w:szCs w:val="52"/>
    </w:rPr>
  </w:style>
  <w:style w:type="paragraph" w:styleId="Subtitle">
    <w:name w:val="Subtitle"/>
    <w:basedOn w:val="Normal"/>
    <w:next w:val="Normal"/>
    <w:qFormat/>
    <w:pPr>
      <w:ind w:firstLine="0" w:firstLineChars="0"/>
      <w:jc w:val="center"/>
    </w:pPr>
    <w:rPr>
      <w:color w:val="666666"/>
      <w:sz w:val="28"/>
      <w:szCs w:val="28"/>
    </w:rPr>
  </w:style>
  <w:style w:type="paragraph" w:styleId="Heading1">
    <w:name w:val="heading 1"/>
    <w:basedOn w:val="Normal"/>
    <w:next w:val="Normal"/>
    <w:qFormat/>
    <w:pPr>
      <w:keepNext/>
      <w:spacing w:before="720" w:after="360"/>
      <w:ind w:firstLine="0" w:firstLineChars="0"/>
      <w:jc w:val="center"/>
      <w:outlineLvl w:val="0"/>
    </w:pPr>
    <w:rPr>
      <w:b/>
      <w:sz w:val="36"/>
      <w:szCs w:val="36"/>
    </w:rPr>
  </w:style>
</w:styles>`
