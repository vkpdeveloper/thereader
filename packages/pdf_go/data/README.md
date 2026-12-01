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

## OCR spelling model

`ocrspell.go` corrects misread words with five files. Four come from the text
of 832 born-digital Supreme Court reports (571 from 2020, 261 from 2026),
none of which is in the scanned-page benchmark. Before counting, line-end
hyphens are joined and each whitespace token is taken as its letters, lower
case, when the rest of it is punctuation. Tokens holding digits or inner
punctuation end the run of neighbouring words, as does punctuation after a
word. The corpus has 7,454,490 such words.

- `ocr-lexicon.txt` (35,251 words, 549,290 bytes): every word seen at least
  twice, as `word count` lines with six-digit counts, sorted by length, then
  alphabetically, so the words of one length are fixed-width records. The
  header line holds the corpus size and the number of words of each length.
- `ocr-bigrams.txt` (36,504 pairs, 347,591 bytes): every pair of neighbouring
  words seen at least 20 times. For each lexicon word in lexicon order, the
  words seen right after it, as sorted `word count` lines.
- `ocr-lexicon.bin` (496,866 bytes): an index of the lexicon, little-endian.
  Per word, a uint64 letter set (bit c for each letter it has, bit 32+c for
  each it has twice or more). Per word length, its word numbers ordered by last
  letter, then word (uint16). Per word and one past the last, where its lines
  start in `ocr-bigrams.txt` (uint32). Per word length, where its words with
  each first letter start, then the same in last-letter order (27 uint16 each).
- `ocr-letters.txt` (21,141 bytes): letter trigram costs over the corpus word
  types, each type counted once. Line 27a+b is for the two letters before a
  position (`^` for before the word, then a-z) and holds one byte per next
  letter a-z, the word end and anything else: 33 plus four times
  -ln((n + 0.1) / (context + 3)), capped at 126.

`ocr-confusions.txt` (933 rules, 8,382 bytes) is learned from the development
half of the scanned-page benchmark (the same PDFs as above). Each alphabetic
reference word that the PDFs' own OCR text layer misreads by at most 3 edits
and 2 letters of length is aligned letter by letter with the misread. Runs of differences of up to two
characters per side are counted, and each run seen at least twice becomes a
`true<TAB>read<TAB>cost` line, the cost being -ln P(read | true) in nats with
one decimal: the run count over how often the reference has the true letters
(over the reference letter count for an inserted character).

`ocr-realwords.txt` (499 words, 811 pairs, 8,042 bytes) lists the short real
words the scanner makes of other words. For every lexicon word of at most 3
letters, it holds the lexicon words seen at least 1,000 times that are one
edit away (any two-letter word for a one-letter word), whose misread as the
word costs under 10 nats as `ocrChannel.cost` works it out from
`ocr-confusions.txt`, and whose prior odds, ln count(candidate) - cost - ln
count(word), are at least -6: `word cand cost cand cost ...` lines, costs
with one decimal, sorted by word. It is derived from the lexicon and
`ocr-confusions.txt` only, so it inherits the latter's use of the development
half.
