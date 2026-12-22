package main

import (
	"fmt"
	"strings"
)

// The pages' own words in the app's languages, chosen by the locale the hub passes with each request: zh-Hans for a
// Chinese locale and for an empty one (the hub's own default), English for any other. What the books say (titles,
// chapter names, text) is shown as it is.

type texts struct {
	shelf, refresh, backToShelf                      string
	noBooks, emptyShelf, unreadable                  string
	dirNote, noDir                                   string // the folder
	unread, recent, listedOf, continueBook           string
	noDirTitle, cannotOpen, bookGone, bookGoneDetail string
	cannotOpenBook, noText                           string // with the book's title
	prev, next, toc, theEnd                          string
	pageFoot, panelFoot                              string
	reading, chapterPages, tocRange                  string
	earlier, later, continueReading                  string
	chPrev, chNext                                   string
	less, more, byDefault, length                    string
	wholePage, sidePanel, lengthFoot                 string
	lastPage, firstPage, longest, shortest           string
	lastChapter, firstChapter, notSaved, linesNow    string
	cardNoDir, cardBooks, cardNotStarted, cardRead   string
	importBooks, importWhere, imported, notImported  string
	notBook, tooLarge, tooManyNames                  string
	listSep, clauseSep                               string
	// title is a book's title as the text around it quotes it.
	title func(string) string
	// failed is a file that did not come in, with why.
	failed func(name, why string) string
}

var zhHans = &texts{
	shelf: "书架", refresh: "刷新", backToShelf: "回书架",
	noBooks: "还没有书", emptyShelf: "书架是空的", unreadable: "读不了书的文件夹",
	dirNote: "书放在 hub 所在机器的 %s（含子文件夹），支持 .epub 和 .txt；文件夹可在扩展设置里改。",
	noDir: "找不到文件夹 %s。在 hub 所在机器上建好这个文件夹并放进 .epub / .txt，或在 设置 › 扩展 › 书架 里改「书的文件夹」。" +
		"文件夹确实存在却仍看不到时，是扩展在沙箱里看不到主目录：在 hub 机器上运行 personad extension sandbox bookshelf off。",
	unread: "未读", recent: "最近在读", listedOf: "共 %d 本，这里列前 %d 本。", continueBook: "继续读%s",
	noDirTitle: "找不到书的文件夹", cannotOpen: "打不开", bookGone: "找不到这本书",
	bookGoneDetail: "它可能被移走或改名了（书按在文件夹里的路径认）。",
	cannotOpenBook: "打不开%s", noText: "%s没有正文",
	prev: "上一页", next: "下一页", toc: "目录", theEnd: "全书完",
	pageFoot: "本章 %d/%d 页 · 全书 %s", panelFoot: "%d/%d · %s",
	reading: "在读", chapterPages: "%d/%d 页", tocRange: "目录（第 %d–%d 章，共 %d）",
	earlier: "前面的章节", later: "后面的章节", continueReading: "继续读",
	chPrev: "上一章", chNext: "下一章",
	less: "字少一点", more: "字多一点", byDefault: "默认", length: "页长",
	wholePage: "整页", sidePanel: "右侧栏", lengthFoot: "%s每页 %d 行，约 %d 字（默认 %d 行）。",
	lastPage: "全书完，已经是最后一页", firstPage: "已经是第一页", longest: "已经是最长", shortest: "已经是最短",
	lastChapter: "已经是最后一章", firstChapter: "已经是第一章", notSaved: "没存下来：", linesNow: "每页 %d 行",
	cardNoDir: "找不到书的文件夹 %s", cardBooks: "共 %d 本书", cardNotStarted: "书架上有 %d 本书，还没开始读。", cardRead: "读到",
	importBooks: "导入书", importWhere: "在 Persona 网页版的书架页或右侧栏点「导入书」，选择 .epub 或 .txt 文件",
	imported: "导入了 %d 本：%s", notImported: "没导入：%s",
	notBook: "只能导入 .epub 和 .txt", tooLarge: "超过 %d MB", tooManyNames: "同名的书太多了",
	listSep: "、", clauseSep: "；",
	title:  func(s string) string { return "《" + s + "》" },
	failed: func(name, why string) string { return name + "（" + why + "）" },
}

var english = &texts{
	shelf: "Bookshelf", refresh: "Refresh", backToShelf: "Back to shelf",
	noBooks: "No books yet", emptyShelf: "The shelf is empty", unreadable: "Cannot read the books folder",
	dirNote: "Books are read from %s on the hub's machine, subfolders included (.epub and .txt). Change the folder in the extension's settings.",
	noDir: "Folder %s not found. Create it on the hub's machine and put .epub or .txt files in it, or change Books folder in Settings › Extensions › Bookshelf. " +
		"If the folder exists and still cannot be seen, the extension's sandbox hides the home directory: run personad extension sandbox bookshelf off on the hub's machine.",
	unread: "Unread", recent: "Reading", listedOf: "%d books; the first %d are listed here. ", continueBook: "Continue %s",
	noDirTitle: "Books folder not found", cannotOpen: "Cannot open", bookGone: "Book not found",
	bookGoneDetail: "It may have been moved or renamed (a book is known by its path in the folder).",
	cannotOpenBook: "Cannot open %s", noText: "%s has no text",
	prev: "Previous", next: "Next", toc: "Contents", theEnd: "The end",
	pageFoot: "Page %d of %d in this chapter · %s of the book", panelFoot: "%d/%d · %s",
	reading: "Reading", chapterPages: "Page %d of %d", tocRange: "Contents (chapters %d–%d of %d)",
	earlier: "Earlier chapters", later: "Later chapters", continueReading: "Continue reading",
	chPrev: "Previous chapter", chNext: "Next chapter",
	less: "Less text", more: "More text", byDefault: "Default", length: "Page length",
	wholePage: "Full page", sidePanel: "Side panel", lengthFoot: "%s: %d lines a page, about %d characters (default %d lines).",
	lastPage: "The end: this is the last page", firstPage: "This is the first page", longest: "Already the longest", shortest: "Already the shortest",
	lastChapter: "This is the last chapter", firstChapter: "This is the first chapter", notSaved: "Not saved: ", linesNow: "%d lines a page",
	cardNoDir: "Books folder %s not found", cardBooks: "%d books", cardNotStarted: "%d books on the shelf, none started yet.", cardRead: "Read",
	importBooks: "Import books", importWhere: "Open the Bookshelf page or the side panel in Persona on the web, tap Import books and choose .epub or .txt files",
	imported: "Imported %d: %s", notImported: "Not imported: %s",
	notBook: "only .epub and .txt can be imported", tooLarge: "larger than %d MB", tooManyNames: "too many books with the same name",
	listSep: ", ", clauseSep: "; ",
	title:  func(s string) string { return s },
	failed: func(name, why string) string { return name + " (" + why + ")" },
}

// textsFor is the words for a locale: Chinese for zh-* and for none, English for any other.
func textsFor(locale string) *texts {
	l := strings.ToLower(strings.TrimSpace(locale))
	if l == "" || l == "zh" || strings.HasPrefix(l, "zh-") || strings.HasPrefix(l, "zh_") {
		return zhHans
	}
	return english
}

// importError is why a file did not come in, in the reader's words when it is one of the import's own reasons.
func (t *texts) importError(err error) string {
	switch e := err.(type) {
	case *tooLargeError:
		return fmt.Sprintf(t.tooLarge, e.mb)
	}
	switch err {
	case errNotBook:
		return t.notBook
	case errTooManyNames:
		return t.tooManyNames
	}
	return err.Error()
}
