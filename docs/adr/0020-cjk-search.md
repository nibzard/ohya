# 0020: CJK search

Status: accepted, 2026-11-29 (T157). The owner accepted the recommendation;
migration 013 implements it.

## Context

`events_fts` tokenizes with `porter unicode61`
([migration 012](../../internal/store/migrations/012_fts_porter.sql)).
`unicode61` has no word dictionary, so a run of Chinese or Japanese
characters is one token and a search for a word inside the run finds
nothing. Korean is space-separated and already works. The sessions study
(2026-11-27) ships a two-character side index for this.

## Spike (F2a)

20,000 synthetic documents: English paragraphs from this repository, and
20 percent with Japanese, Chinese, or Korean sentences added. Python 3 with
SQLite 3.45.1. The script is in `/notes/2026-11-27-cjk-search-spike.md`.

| Index | Size | Two-character CJK word | Three or more characters | Single character |
|---|---|---|---|---|
| `porter unicode61` (today) | 9.0 MB | no match | no match for Japanese and Chinese | no match |
| `trigram` over all text | 24.1 MB | no match (needs three characters) | exact | no match |
| Bigram side table, CJK runs only | 1.5 MB | exact | exact (phrase of bigrams) | no match inside a run |

The trigram index grows the whole index 2.7 times, because it indexes
English too. It also drops stemming and cannot answer two-character
Japanese and Chinese words, which are the common length. The bigram table
holds only CJK runs, so its size follows the CJK content.

## Decision

Adopt a bigram side table. Do not adopt trigram.

- **Index:** `event_cjk` stores the bigram string of each event that has a
  CJK run. `events_cjk_fts` is an external-content FTS5 table over it with
  the `unicode61` tokenizer. Runs are separated by the token `zz`, so a
  phrase query never crosses two runs. Hangul is excluded; it has spaces
  and `events_fts` already matches it.
- **Derivation:** the Go function `store.CJKBigrams` is registered as the
  SQL function `cjk_bigrams` on every connection the store opens, so the
  insert trigger, the migration backfill, `ReDerive`, and the agent's query
  all call one definition.
- **Query:** `MATCH '"' || cjk_bigrams('word') || '"'`, as in the recipe in
  `DB.md` and the skill. The search command and the menu bar use the bigram
  index for a single Chinese or Japanese term when the hub has the index.
  English and FTS5 expressions stay on `events_fts`.
- **Maintenance cost:** a database must be written through ohya, because
  the insert trigger calls the registered function. The delete trigger and
  the doctor snapshot use plain SQL. `ReDerive` rebuilds the table.

## Consequences

- Migration 013 scans every event once. The measured time is in `DB.md`.
- The `doctor --deep` snapshot also runs the FTS5 integrity check on
  `events_cjk_fts`.
- A single character inside a longer run is not searchable. Unigrams would
  fix that and enlarge the index.
- The corpus evidence of demand is unmeasured. The owner decided without it.
- No sync or authorization state changes.
