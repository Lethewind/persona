# Bookshelf (书架)

[简体中文](README.zh-CN.md) · [Installation](../../docs/installation.md) · [Development](../../docs/development.md) · [Manifest](persona-extension.json)

Read the local e-books (`.epub`, `.txt`) kept on the hub's machine in the Persona apps. The extension lists the books in a folder, shows each book's chapters, pages through the text and remembers where you left off. On the web, the book you are reading can stay open in the side panel while you work elsewhere. It needs no account and no network access, and it never changes or deletes a book that is already in the folder.

| Contribution | Placement | What it does |
| --- | --- | --- |
| `shelf` (书架 / Bookshelf) | `nav_page` | The shelf, a book's pages and its table of contents; **Import books** takes `.epub` and `.txt` files. |
| `reader` (阅读 / Reader) | `side_panel` | The same books laid out for a narrow column beside any page of Persona on the web and the desktop app. |
| `reading` (正在读 / Reading now) | `overview_card` | The book read last, its chapter and how far you are. |

The pages are drawn in Chinese or English, following the app's language; book titles and text are shown as they are.

## Requirements

- Persona v0.19.0 (build `202612142114`) or later: the side panel (`side_panel`) and file uploads (`upload`) need it, and an older hub refuses the manifest (`engines.persona: ">=202612142114"`).
- The books folder must be readable by the extension program on the hub's machine. The official market runs extensions with the sandbox off. A package installed from a local file starts sandboxed, and on Linux the sandbox hides the home directory, so a folder such as `~/Books` cannot be read until you turn the sandbox off for this extension:

  ```sh
  personad extension sandbox bookshelf off
  ```

  The program only reads the books folder, writes new files into it when you import, and keeps its own progress file in the extension's data directory.

## Using it

### The shelf

- Books being read come first, most recent first, with the chapter and the percentage read; a **Continue** button at the top opens the most recent one where you left off. Unread books follow, by title.
- At most 250 books are listed (the folder is scanned for up to 2000).

### Reading

- The **Previous / Next** bar sits above the text in the same place on every page, so it does not move with the length of the page.
- **Next** at the end of a chapter goes on to the first page of the next chapter; **Previous** at the start of a chapter goes back to the last page of the previous one. At either end of the book the app says so, and the last page ends with "The end".
- Under the bar: the chapter title with a **Contents** link, the text, and where you are (`Page 3 of 16 in this chapter · 5% of the book`; in the side panel, `3/16 · 5%`).
- Pages are filled line by line: a long paragraph is split across pages (at a full stop or a comma where possible) and short paragraphs share a page, so every page except a chapter's last takes the same number of lines. Chinese paragraphs are indented two characters; the continuation of a split paragraph is not.

### Contents

- At the top: **Continue reading**, **Previous chapter**, **Next chapter** and the shelf. The chapter being read is marked **Reading** with the page you are on; tap a chapter to open it at its start.
- **Page length**: **Less text** and **More text** change the page by 4 lines (from 8 to 40), and **Default** goes back to the setting. The full page and the side panel each keep their own choice, which survives restarts. After a change the page holding the same text opens, so you do not lose your place.

### The side panel

On Persona for the web or desktop, open the side panel from the shelf page's top right corner, or search for the reader with ⌘K. The panel stays open across conversations and pages. It opens on the book read last, at the latest position (also when you read further on the full page), with 24 lines of about 30 characters to a page by default, which fills a panel about 480 × 800 px. Its shelf has the same **Import books** button.

### Importing books

**Import books**, at the bottom of the shelf page and of the side panel's shelf, takes up to 10 `.epub` or `.txt` files of at most 200 MB each from your computer and puts them in the root of the books folder, creating the folder if needed. A file never replaces a book of the same name: it is saved as `Name (2).epub` instead. Apps without file upload say to use Persona on the web.

### The overview card

The card shows the book read last, its chapter and progress. On apps with UI version 3 or later, tapping the row opens the book where you left off; otherwise the card opens the shelf.

### Progress

Every page turn saves the chapter and the character offset in it to `progress.json` in the extension's data directory, so a changed page length, layout (full page or side panel) or version opens on the page holding the same text. A book is known by its path in the folder.

## Settings

Change these in **Settings › Extensions › Bookshelf**:

| Setting | Default | Meaning |
| --- | --- | --- |
| `books_dir` | `~/Books` | The folder of books on the hub's machine, subfolders included (folders starting with `.` are skipped). `~` is the hub user's home directory. |
| `page_chars` | `600` | About how many characters a full page holds, from 200 to 1500. A CJK character takes one cell and a Latin letter half of one. |
| `panel_lines` | `24` | Lines to a page in the side panel, from 8 to 40. |

**Less text / More text** on the contents page take precedence over both page-length settings until you tap **Default**.

## Formats

- `.epub`: chapters follow the EPUB 3 navigation document or the EPUB 2 NCX, including entries that point into a file (`#anchor`). Without a table of contents, each file with a heading starts a chapter.
- `.txt`: UTF-8 (with or without a BOM), UTF-16 with a BOM, and GBK / GB18030 are detected. Chapters start at Chinese headings (第X章, 回, 节, 卷, 篇, 序章, 楔子, 后记 and the like) and at `CHAPTER I` style headings; without headings the text is split into parts of about 12,000 characters. Hard-wrapped lines (Project Gutenberg style) are joined into paragraphs, and an `Author:` or `作者：` line in the first 40 lines gives the author.

## Limits

- No PDF, MOBI / AZW3 or DRM-protected EPUB. Images in an EPUB are not shown (their alt text is), and tables and notes are plain text.
- Text is laid out by each app's native components: font size, line spacing and page-turn style follow the app. There are no bookmarks, search or highlights.
- Declarative views (Persona v0.19.0) have no keyboard shortcuts, no tapping the text to turn a page, no primary button style and no pinned bottom bar. The hub says that a page is in the side panel but not how wide it is, so characters per line are estimated; a very wide or narrow panel changes the page height a little.
- A renamed or moved book counts as a new one and starts from the beginning. Books are at most 200 MB each.
- Only books on the hub's machine can be read, not books stored on a phone.
- Labels the parser makes up for books without them (front matter before the first chapter, numbered parts of a text without headings, image placeholders) are in Chinese.

## Development

Run from the repository root:

```sh
go -C extensions/bookshelf test ./...
scripts/package.sh bookshelf
python3 -I extensions/bookshelf/scripts/make-samples.py <folder>   # two public-domain sample books (GBK TXT, EPUB 3)
```

The tests use synthetic books and fake folders and check every view against the SDK's view validation. An opt-in end-to-end test builds the program and pages through a real folder over the process protocol in two processes sharing one data directory:

```sh
BOOKSHELF_E2E_DIR=<folder of books> go -C extensions/bookshelf test -run E2E -v .
```
