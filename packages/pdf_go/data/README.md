# Adobe Glyph List reference data

`glyphlist.txt` is copied byte-for-byte from Adobe's AGL repository, commit
`0276763a3cdf204a1badc283d90f5bc7ac13130d`:
https://github.com/adobe-type-tools/agl-aglfn/blob/0276763a3cdf204a1badc283d90f5bc7ac13130d/glyphlist.txt

SHA-256: `a3b2f61ced9f3644cc0d4ecde5c59df34ca286c689d9484a43a710a81c466789`.

The complete BSD 3-Clause copyright, conditions and disclaimer are retained at
the top of the file and embedded with the data in library binaries. This is a
glyph-name-to-Unicode reference table, not a parser or extraction library.
The Go PDF and font-program parsers are implemented in this package. Extra TeX
glyph aliases live separately in `glyphlist.go`.

## CFF reference tables

`cff-*.txt` contains the standard strings, Expert/ExpertSubset charsets and
StandardEncoding defined in Adobe Technical Note 5176, appendices A–C:
https://adobe-type-tools.github.io/font-tech-notes/pdfs/5176.CFF.pdf

These format tables were exported from the corresponding constants in
FontTools 4.66.1 (`cffLib` and `encodings.StandardEncoding`). The MIT license
is retained in `FONTTOOLS-LICENSE` and embedded alongside the tables. No
FontTools parsing or outline implementation is included or used at runtime.
The bounded Go charset/encoding reader is implemented in `cff_names.go`.

## OCR confusable words

`ocr-confusable-words.txt` (521 words, 2,509 bytes) is used by `ocrlayer.go`.
Each entry is a real word that one OCR confusion from `ocrConfusions` turns
into another real word ("bill" and "hill"), so the frequency-based correction
must never rewrite it. It was generated from the reference transcriptions of
the development half of the scanned-page benchmark (PDFs at even positions in
sorted order): every alphabetic word seen in at least 2 of those PDFs whose
confusion variant is also such a word. The other half was kept for evaluation.

## OCR common words

`ocr-words.txt` (8,360 words, 70,550 bytes) is used by `ocrlayer.go`. It
lists, one per line and most frequent first, every alphabetic lower-case word
of the development-half reference transcriptions (the same PDFs as above) that
appears in at least 2 of those PDFs. A word's line number is its rank. Words
seen in only one PDF were left out: they include names and misprints, and
keeping them (18,363 words, 171 KB) improved the held-out half only slightly.

## OCR letter trigrams

`ocr-trigrams.txt` (4,408 trigrams, 17,632 bytes) is used by `ocrspell.go`. A
trigram is three consecutive letters of a lower-case alphabetic word padded
with `_` at both ends (`_th`, `the`, `he_`). The file lists every trigram that
occurs at least 5 times in the development-half reference transcriptions (the
same PDFs as above), one per line. A rare word holding a trigram that is not
listed (`govlrnment`: `ovl`, `vlr`) looks garbled.
