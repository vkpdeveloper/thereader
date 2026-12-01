# PDF Extractor

A standalone, server-side Go library for converting PDF bytes into a structured
reading document, Markdown with assets, or a reflowable EPUB. The module is
independent of The Reader backend. Its library, CLI and HTTP adapter use **only
the Go standard library**. No existing PDF parser/extractor, OCR engine, model,
subprocess or network service is used by the extraction engine.

Version 0.2 adds embedded font outlines and real-document regressions. It is not a claim of universal 99% accuracy or sub-millisecond
latency. The measured results, corpus, versions and limitations live in
[the PDF evaluation](../../eval/pdf/README.md) and the
[1,508-page real-document follow-up](../../eval/pdf/real-world/README.md). Particularly complex, scanned,
encrypted or badly encoded files do not have the same coverage as digital books.

## Use as a library

```go
import (
    "context"
    "os"
    "time"

    pdf "github.com/vkpdeveloper/thereader/packages/pdf_go"
)

data, err := os.ReadFile("book.pdf") // handle err
ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
defer cancel()
doc, err := pdf.Extract(data, pdf.Options{Context: ctx}) // handle err
// doc.Pages[n].Blocks is the primary representation, not a Markdown parse.
markdown := doc.Markdown
epub, err := pdf.EPUB(doc) // handle err
_ = markdown
_ = epub
```

Use `Options.Limits` to lower input, object, page, stream, operation, span, image or generated-asset
limits. `KeepArtifacts` retains marked artifacts and repeated margin text.
`NoImageAssets` is for callers that only need text: raster images are checked
but not decoded, so the same image blocks appear, but they get no asset.
Independent calls are safe to run concurrently. A call does not retain the input
after its returned document is released. JPEG assets may reference the input
buffer, so treat the input as immutable while using the document.

`Document` contains title, author, subject, keywords, language, creator, creation
date, source SHA-256, outlines, pages, blocks, assets, warnings and measured
extraction duration. PDF Info metadata takes precedence over XMP fallbacks.
Dates remain in source form. Language defaults to `en` when absent; it is not
inferred from the words.

Blocks include headings with levels, paragraphs with styled/link runs, list
items, code with language hints, semantic table cells, images and positioned math.
`Block.Table` stores zero-based cell anchors, row/column spans, header roles and
source rectangles; `Rows` remains a compatibility text grid with empty covered
positions. Complex tables export as HTML in Markdown because pipe tables cannot
represent merged cells. EPUB preserves the same spans and header associations.
Reference, index, caption and footnote roles remain on blocks. Each block has a
top-left bounding box in PDF points and belongs to a numbered source page.
Image bytes have deterministic relative names in `Assets` (`[]byte`, base64 when
marshaled as JSON). `WriteAssets` accepts a caller-supplied storage function.
The reading representation is intentionally not a facsimile of the original PDF.

`Complete` means no *known* unsupported feature was encountered. It does **not**
mean the layout, reading order or text is 100% accurate. `Warnings` identify the
page and feature needing review. Malformed object graphs, encryption,
cancellation and exhausted limits fail the call. Unsupported content streams
can produce partial output with explicit warnings. Scan images are retained in
JSON/Markdown and flagged `NeedsOCR`; no text is invented for them.

## Command line

```sh
cd packages/pdf_go
go build -o /tmp/pdf ./cmd/pdf
/tmp/pdf -format json book.pdf
/tmp/pdf -out output/book.md book.pdf    # writes output/assets/* too
/tmp/pdf -format epub -out book.epub book.pdf
/tmp/pdf -format text book.pdf
/tmp/pdf -repeat 6 -format json -out book.json book.pdf
```

`-format text` sets `NoImageAssets`, since its output never references assets,
and skips blocks with no text (such as images).
The CLI also raises the Go GC target (`GOGC=400`) unless `GOGC` is set, which
suits one extraction per process.

Repeat timings include parse, stream decoding, Unicode recovery, layout,
images and Markdown. Input file I/O, CLI startup, JSON serialization and EPUB
compression are outside that timer. They are not upload latency measurements.
Markdown sent to stdout still references relative assets; use `-out` to save them.

## How extraction works

1. **Objects.** A bounded lexer reads PDF names, escaped and hex strings,
   numbers, arrays, dictionaries and references. The final cross-reference
   table/stream is followed through incremental revisions, newest entries first.
   Objects and object streams are resolved lazily, with cycle and depth checks.
   Stream lengths come from PDF objects, never a regex over binary image data.
2. **Streams and fonts.** Flate, LZW (both EarlyChange variants), ASCII85,
   ASCIIHex and RunLength filters are decoded with a cumulative byte budget.
   PNG predictors and 8-bit TIFF prediction are handled. ToUnicode bfchar and
   bfrange maps recover simple/CID font glyphs; Standard, WinAnsi, MacRoman and
   Encoding Differences provide simple-font fallbacks. ActualText overrides
   visual glyph sequences. A missing CID Unicode map is reported, not guessed.
3. **Positioned content.** The interpreter applies graphics/text matrices,
   page rotation, spacing, kerning arrays, nested Form XObjects, marked content,
   artifact tags and link annotations. MCID structure roles and figure alt text
   inform the block classifier. Raster images and supported inline images are
   extracted; supported vector paths become SVG assets.
4. **Mathematical geometry.** A bounded interpreter reads embedded CFF/Type 2,
   Type 1, TrueType glyf and path/monochrome bitmap Type 3 font programs. It emits the original
   glyph outlines and text matrices as SVG, including fraction rules and scripts.
   Glyphs are cached per font and deduplicated within each asset. No PostScript,
   TrueType hinting bytecode or external font program is executed. Named CFF charset/encoding (including partial ToUnicode fallback), CID charset,
   FDSelect/subroutines, Type 1 encryption/encoding and TrueType simple/composite
   outlines are read directly. Unsupported outlines use Unicode fallback with
   a warning. Adobe's licensed Glyph List is reference **data**, not extraction
   code; see [its provenance](data/README.md).
5. **Reading cleanup.** Overprinted duplicate text is removed; repeated small
   margin text and page numbers are filtered across pages. Prominent chapter
   titles are protected. Baselines group spans into lines; repeated gutters
   infer two-column order around full-width headings. Aligned short cells and
   rulings identify tables. Repeated body columns, partial header rules and
   vertically centered row labels recover merged headers and grouped rows.
   Wrapped headers join within rule bands; numbered algorithms preserve their
   steps and indentation as code blocks. Paragraphs rejoin, ligatures normalize and
   discretionary soft hyphens disappear. Visible line-end hyphens join only when the solid spelling occurs elsewhere
   on the page and no explicit compound spelling contradicts it. Other visible
   hyphens remain. Monospaced/tagged code retains blank
   lines and indentation; recognizable syntax supplies a language hint.
6. **Export.** Markdown and escaped XHTML are emitted from those same blocks.
   EPUB includes metadata, a navigation document, source-page anchors, code
   classes, tables and local images. ZIP bytes are deterministic; `mimetype`
   is the first, uncompressed entry. Partial reading editions start with
   extraction notes. The original PDF is not stored by the converter.

## Scanned pages with an OCR text layer

Many scanned PDFs carry an invisible OCR text layer (text render mode 3) over a
page-sized image. That layer is extracted as-is, misreadings included. Before
margin cleanup, `ocrlayer.go` tidies it, touching only invisible text on pages
with an image covering most of the page. Visible text and digital PDFs are
never changed.

- **Specks:** stray marks read as text are dropped: a lone "c", oversized
  "l"/"I"/"1", and punctuation of abnormal size, made only of dots and tildes,
  or alone on its own line. A side margin without side notes keeps only its
  line letters A-H ("·F" becomes "F"); anything else of one or two letters or
  digits there is dirt or the page edge. Removing specks also stops them from
  scrambling the reading order.
- **Words:** a rare word (8 or fewer uses) is corrected from evidence in the
  same document. It becomes a word at least 3 times as frequent (and used 3 or
  more times) that one known OCR confusion ("rn"/"m", "b"/"h", "li"/"h",
  "/"/"l", ...) turns it into; failing that, a word 5 times as frequent one
  letter away; failing that, a word 10 times as frequent two confusions away
  ("tl1e", "cou11"). A word used at most twice that the document cannot vouch
  for becomes the far more common listed word one confusion away
  ("evidcnce"). Punctuation and capitalization are kept.
- **Misspelled words** (`ocrspell.go`): a word the document uses at most once
  and that is not a word ("ho11se", "accordtngly") is compared with the words
  a few edits away in a lexicon of 832 born-digital Supreme Court reports.
  Each candidate scores how often the corpus has it next to the neighbouring
  words, minus the cost of its misread, learned from scanned reports ("rn"
  read for "m" is cheap, "q" for "w" is not). It replaces the word only if it
  beats the word itself, scored by how word-like its letters are, so names and
  real words missing from the lexicon stay.
- **Wrong short words:** a short real word read for another ("of he court",
  "bad" for "had", "m" for "in") is respelled when both neighbouring words
  make the other word more likely, after paying for the misread. A speck
  inside a word is read as the letter it hides ("v.as", "Kera/a", "Monda!")
  when that gives a more common word.
- **Word lists:** `data/ocr-words.txt` (8,360 words, 69 KB, most frequent
  first) holds the common words of these law reports. Only unlisted words get
  the one-letter, two-confusion and word-list corrections.
  `data/ocr-confusable-words.txt` (521 words, 2.5 KB) lists real words one
  confusion away from another real word ("bill" and "hill"); the confusion
  rule never rewrites them. The spelling model's files are described in
  [data/README.md](data/README.md).
- **Numbers** (`ocrnum.go`): digits read as letters and letters read as
  digits are repaired from their surroundings: section numbers with letter
  suffixes ("80J", "113A"), witness and exhibit labels ("PWl" to "PW1",
  "Ex.Pl" to "Ex.P1"), "No." and its number, citation volumes and years
  split in pieces ("[20" "16]"), "011" for "on", and footnote marks. The
  layer sets each word in a standard font stretched to its width, so the gap
  between two words, measured with the real Times and Helvetica widths, tells
  whether the print has a space there ("15" "(1)" is "15(1)").
- **Split and joined words** (`ocrsplit.go`): glued words split ("ofthe",
  "clearthatthe", "MMDRAct", "involved.in") into corpus words when that
  reading is much more likely than one unknown word, and dates and citations
  get the spaces the reports print ("JULY13,2016", "11S.C.R.509"). Two pieces
  join when the document or the corpus knows the whole word ("govern ment",
  "ST ATE").
- **Small rules:** "\Vas" becomes "Was"; "(I)", "I SCR", "No. I",
  "April I, 1958" and the volume in "[1978] I S.C.C." get the digit 1; "sec"
  between numbers is "SCC" (neighbors are the words beside a word on its line,
  not the ones before it in the content stream); common
  misread abbreviations are fixed ("uls" to "u/s", "Mis." to "M/s."); the "I"
  of "A.I.R." and "IPC" read as "A.LR.", "!PC" or "lPC" comes back. A middle
  dot ending a line is the hyphen old OCR misread ("appli·"), unless the word
  is complete and does not continue on the next line; elsewhere it is dropped.
- **Layer noise:** the misread ones among the margin line letters A-H ("8",
  "0", "I", "o") are dropped; a digit cut off as a stroke ("I 951") or a year
  split after its century ("20 16") is joined; words whose boxes touch after
  punctuation ("125/-" and "per") keep their space.
- **Page images** (`Options.ReadPixels`, CLI `-read-pixels`, off by default):
  each scan's JBIG2 image is decoded (`jbig2.go` reads the generic regions
  page scans use) and doubtful words are reread from it. A scanned book
  prints the same words many times in the same type, so the images of words
  the layer reads reliably are templates for the doubtful ones. Word spaces
  the image shows are put back. It decodes every scanned page, so it is about
  ten times slower.

On 2,999 scanned law-report pages (1,000 PDFs, 1950-2016) scored against a
page-by-page reference transcription, extraction scores WER 2.30, WER with
case and punctuation 4.22 and word F1 98.09 (pdftotext: 5.54, 9.52, 96.14;
Tesseract re-reading the images: 2.82, 5.70, 98.25); with `ReadPixels`, 2.22,
4.16 and 98.16. Rules, thresholds and the data learned from scans were built
on half of the PDFs (WER 2.32); on the other half WER is 2.27, and on 750
pages of 250 further PDFs that played no part in building it, 2.36
(Tesseract 2.76). Tesseract is still ahead on the 1995 and 2016 volumes,
where most remaining errors are letters the layer misread ("h" and "b", "f"
and "r") and words it lost. The repair is about 40% of a scanned page's
extraction time; one process per PDF, the CLI extracts scanned PDFs at about
85% of pdftotext's speed on x86-64 Linux and with less CPU than pdftotext on
Apple silicon.

## Coverage boundaries

- **Supported:** classic and stream xrefs, object streams, incremental updates,
  inherited page resources, nested forms, common text operators/encodings,
  Unicode CMaps, UTF-16 metadata, links, tagged roles/ActualText, headings,
  paragraphs, ruled/aligned tables with common merged headers and row groups,
  lists, code, references/index text,
  JPEG, T.4/T.6 CCITT fax images, raw gray/RGB/CMYK/indexed images with
  supported bit depths, grayscale/CMYK/ICC indexed palettes, PNG export,
  1/2/4/8/16-bit and JPEG soft masks (including resampling), JPEG Decode arrays, basic vector
  paths and supported inline images. Plain JPEGs keep their original bytes;
  masks or Decode mappings cause conversion to PNG.
- **Heuristics:** reading order, paragraph breaks, heading levels, untagged
  tables, captions/footnotes and code languages. Math blocks retain a linear text alternative and source box alongside an SVG
  asset with `representation: "positioned"`. Inline math runs carry an asset and
  baseline-relative size; text scripts use `sup`/`sub`. These preserve appearance,
  not mathematical semantics. LaTeX/MathML are not reconstructed.
- **Reported gaps:** OCR, encrypted PDFs, missing/unusual font maps, vertical
  writing, nested/irregular tables, non-Identity CID encodings, JPEG 2000,
  JBIG2 images (decoded only to reread scans with `ReadPixels`) and CCITT uncompressed extension mode, uncommon inline-image filters, some masks/color spaces,
  clipping and shading, optional layers, form values, non-link annotations
  and embedded attachments. Named/internal destinations are not all resolved.
  CFF ExpertEncoding, CFF2/OpenType containers, point-matched TrueType composites,
  and colored/resource-dependent Type 3 glyph outlines remain unsupported.
  Bitmap glyph appearance can be retained while its Unicode remains unknown.
  A small test corpus cannot establish accuracy across arbitrary books.

The engine never executes JavaScript, launch actions or embedded files. It does
not access external resources referenced by a PDF. EPUB text/metadata are XML
escaped and only HTTP(S)/mailto links are retained.

Default limits: 64 MiB input, 256 MiB decoded data, 200,000 objects, 10,000 pages,
5,000,000 content/font operations, 2,000,000 spans, 20,000,000 pixels per image
and 128 MiB of generated assets plus cached glyph outlines.
Limits are resource guards, not a proof that every malformed PDF is harmless.
Run the HTTP service in an isolated process/container with a memory/CPU limit.

## HTTP service and The Reader

```sh
go run ./cmd/pdfserver                       # 127.0.0.1:8091
curl --data-binary @book.pdf -H 'Content-Type: application/pdf' \
  'http://127.0.0.1:8091/v1/pdf/extract?format=epub' -o book.epub
```

`format=json` (default), `markdown` and `epub` are supported. The service bounds
request size, concurrency (2 by default), read/write timeouts and extraction
duration. It returns `X-PDF-Pages`, `X-PDF-Warnings` and `Server-Timing`.
An image-only document returns `422 PDF_NEEDS_OCR` when EPUB is requested.

For production, build the provided Dockerfile. Set `PDF_LISTEN=0.0.0.0:8091`, a
strong `PDF_EXTRACTOR_TOKEN` and optionally `PDF_CONCURRENCY`. Binding beyond
loopback without a token is refused. Put TLS and rate/access controls in front
of the service. Set the Worker variable `PDF_EXTRACTOR_URL` to that HTTPS
origin and the Worker secret `PDF_EXTRACTOR_TOKEN` to the same token. Neither
value is shipped in the browser. The Worker only relays to its configured
service and refuses redirects; an unconfigured Worker returns an actionable 503.

For local development, place `PDF_EXTRACTOR_URL=http://127.0.0.1:8091` in
`apps/api/.dev.vars` and run the normal Worker and Vite dev servers. The web and
Flutter file pickers accept PDF, submit it to `/v1/pdf/extract`, validate the
returned EPUB, and reuse the existing checksum, upload, sync, offline storage,
navigation, typography, highlighting and code-rendering paths. Positioned math
is explicitly marked so the shared web/mobile enhancer never guesses TeX from
its linear alt text. Display formulas scale with reader text; monochrome math
uses the reader dark-mode ink treatment. Conversion needs
a network connection; reading the saved result does not.

## Tests

```sh
go test ./...
go test -race ./...
go test -fuzz=FuzzExtract -fuzztime=30s -parallel=2
go test -run '^$' -bench BenchmarkExtract -benchmem
```

Tests cover byte-level syntax, Unicode/ActualText, filter prediction,
cross-reference and object streams, incremental updates, bounds/cancellation,
chapter preservation, inline images, code/asset/table output, deterministic EPUB,
unsafe markup and the HTTP contract. `testdata/reading.pdf` is original material
generated by `eval/pdf/scripts/corpus.py` using a separate PDF writer.

## Version 0.3 evidence

The [coverage report](../../eval/pdf/coverage-v03/README.md) records corrected
author-HTML table checks, selected visual math checks, a pinned 1,403-PDF
independent benchmark, modern competitors and limitations. These measurements
do not establish universal 99% accuracy or market leadership.
