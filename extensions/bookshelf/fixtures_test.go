package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// makeEPUB3 builds an EPUB 3 whose nav points at two files, the second holding two chapters (by anchor).
func makeEPUB3(t testing.TB) []byte {
	t.Helper()
	files := map[string]string{
		"mimetype":               "application/epub+zip",
		"META-INF/container.xml": `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`,
		"OEBPS/content.opf": `<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="id">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:identifier id="id">x</dc:identifier><dc:title>古文三篇</dc:title><dc:creator>佚名</dc:creator><dc:language>zh</dc:language><meta property="dcterms:modified">2026-01-01T00:00:00Z</meta><meta name="cover" content="c"></meta></metadata>
<manifest>
<item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
<item id="cover" href="text/cover.xhtml" media-type="application/xhtml+xml"/>
<item id="c1" href="text/c1.xhtml" media-type="application/xhtml+xml"/>
<item id="c2" href="text/c%202.xhtml" media-type="application/xhtml+xml"/>
<item id="css" href="style.css" media-type="text/css"/>
</manifest>
<spine><itemref idref="cover"/><itemref idref="c1"/><itemref idref="c2"/></spine>
</package>`,
		"OEBPS/nav.xhtml": `<?xml version="1.0" encoding="utf-8"?><html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"><head><title>目录</title></head><body>
<nav epub:type="landmarks"><ol><li><a href="text/cover.xhtml">封面</a></li></ol></nav>
<nav epub:type="toc"><h1>目录</h1><ol>
<li><a href="text/c1.xhtml">桃花源记</a></li>
<li><a href="text/c%202.xhtml#a">爱莲说</a><ol><li><a href="text/c%202.xhtml#b">陋室铭</a></li></ol></li>
</ol></nav></body></html>`,
		"OEBPS/text/cover.xhtml": `<html xmlns="http://www.w3.org/1999/xhtml"><head><title>封面</title><style>p{}</style></head><body><img src="c.jpg" alt="cover"/></body></html>`,
		"OEBPS/text/c1.xhtml": `<?xml version="1.0" encoding="utf-8"?><html xmlns="http://www.w3.org/1999/xhtml"><head><title>t</title></head><body>
<h1>桃花源记</h1><p>晋太元中，武陵人捕鱼为业。缘溪行，
忘路之远近。</p><p>忽逢桃花林&amp;夹岸数百步&nbsp;中无杂树。</p><script>var x = "不要";</script></body></html>`,
		"OEBPS/text/c 2.xhtml": `<html xmlns="http://www.w3.org/1999/xhtml"><body><h2 id="a">爱莲说</h2><p>水陆草木之花，可爱者甚蕃。</p>
<h2 id="b">陋室铭</h2><p>山不在高，有仙则名。<br>水不在深，有龙则灵。</p></body></html>`,
		"OEBPS/style.css": `p{}`,
	}
	return zipOf(t, files)
}

// makeEPUB2 builds an EPUB 2 with only an NCX, the OPF at the root.
func makeEPUB2(t testing.TB) []byte {
	t.Helper()
	files := map[string]string{
		"mimetype":               "application/epub+zip",
		"META-INF/container.xml": `<container xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="book.opf"/></rootfiles></container>`,
		"book.opf": `<package xmlns="http://www.idpf.org/2007/opf" version="2.0"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Tiny Tales</dc:title><dc:creator>A. Writer</dc:creator></metadata>
<manifest><item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/><item id="a" href="a.html" media-type="application/xhtml+xml"/><item id="b" href="b.html" media-type="application/xhtml+xml"/></manifest>
<spine toc="ncx"><itemref idref="a"/><itemref idref="b"/></spine></package>`,
		"toc.ncx": `<ncx xmlns="http://www.daisy.org/z3986/2005/ncx/"><navMap>
<navPoint id="n1" playOrder="1"><navLabel><text>The Fox</text></navLabel><content src="a.html"/></navPoint>
<navPoint id="n2" playOrder="2"><navLabel><text>The Crow</text></navLabel><content src="b.html"/></navPoint>
</navMap></ncx>`,
		"a.html": `<html><body><p>A fox saw   some grapes.</p><p>They were sour.</body></html>`,
		"b.html": `<html><body><p>A crow had cheese.</p></body></html>`,
	}
	return zipOf(t, files)
}

func zipOf(t testing.TB, files map[string]string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	// mimetype first, stored
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte(files["mimetype"]))
	for name, body := range files {
		if name == "mimetype" {
			continue
		}
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// zhNovel is a Chinese text with chapter headings, long enough to take several pages a chapter.
func zhNovel(chapters, parasPer int) string {
	var b strings.Builder
	b.WriteString("书名：测试小说\n作者：张三\n\n")
	for c := 1; c <= chapters; c++ {
		fmt.Fprintf(&b, "第%s章 风起\n", []string{"零", "一", "二", "三", "四", "五", "六", "七", "八", "九", "十"}[c%11])
		for p := 0; p < parasPer; p++ {
			fmt.Fprintf(&b, "　　这是第%d章的第%d段。天色渐晚，山路崎岖，行人匆匆而过，远处传来钟声。他停下脚步，回头望去，只见云雾缭绕。\n", c, p+1)
		}
	}
	return b.String()
}

func gbk(t testing.TB, s string) []byte {
	t.Helper()
	out, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return out
}
