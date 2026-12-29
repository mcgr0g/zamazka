---
name: zamazka-snapshot
description: Context-efficient triage of zamazka diagnostic snapshots (`snapshot-*.json`) for anime, series, and movies. Use when a user attaches or shares a `snapshot-*.json` file from zamazka Web UI to pick a temporary pattern, diagnose conflicts/unrecognized media, or suggest `config.toml` strategy/extras updates.
---

# zamazka-snapshot

Analyze `snapshot-*.json` diagnostic snapshots exported by `zamazka` Web UI without wasting context on long repetitive file lists.

## 1. Context-Efficient Reading

First inspect the top of the file (lines 1–200):

- **v2 snapshots (`"schema_version": 2`):**
  - Everything needed for diagnosis is at the top: `state`, `common_root`, `plan_unavailable_reason`, `warnings`, `conflicts`, `errors`, `missing_episodes`, `rules` (including `placeholders` and `pattern_notes`), `voice_groups`, `subtitle_groups`, `poster_file`, `fonts` (collapsed `count` + `directories`), and `directory_samples`.
  - Paths in `poster_file`, `directory_samples`, and `files` are relative to `common_root`.
  - `directory_samples` groups files by `(dir, role, ext)` sorted by role priority (`unrecognized` first, then `main`/`skip`, tracks, `extra`, other). Groups with `count > 3` contain the first 2 and last 1 filename (`truncated: true`).
  - **Do NOT read the bottom `files` array** unless a `truncated: true` group hides a specific anomaly (e.g., mixed naming schemes or suspicious outliers). If you must inspect `files`, filter with targeted code/grep rather than reading thousands of lines.
- **Legacy v1 snapshots (no `schema_version`, `files` comes first):**
  - Do NOT read the entire file in sequential chunks.
  - Read the tail (~200 lines) for `rules`, `warnings`, `conflicts`, `plan_unavailable_reason`, and `extra_files`.
  - For file structure, inspect only a small sample per directory (if shell access permits, group by directory/extension with `python3` or `jq`).

## 2. zamazka Pattern & Placeholder Rules

Use `rules.placeholders` and `rules.pattern_notes` from the snapshot as the primary reference. Remember how `TranslatePattern` compiles masks:

- Matching runs **case-insensitively** (`(?i)^...`) against the **filename only** (no directory path), except `folder_pattern` which matches the common root folder.
- All regex metacharacters outside placeholders are escaped via `regexp.QuoteMeta`.
- Trailing `.*$` is appended automatically (no need to include file extension).
- `%t` (`title`) is **non-greedy** (`.+?`); `%*` (wildcard) is **greedy** (`.*`).
- `%s` (`season`) matches `\d+`; `%y` (`year`) matches `\d{4}`.
- `%e` (`episode`) matches `(\d+)(?:v\d+)?` so revision suffixes like `08v2` work without polluting the episode number.
- `%v` (`version`) and `%g` (`group`) are **greedy** (`.+`).
- Extracted `title` and `version` normalize `.`, `_`, and `-` to spaces.

**Anchor `%e` with delimiters:** prefer patterns like `[%*] %t %e [%*]` over `[%*] %t %e %*`. An unanchored `%e` can misparse titles containing numbers (for example, `Mob Psycho 100 01 [BDRip]` would match `episode = 100` under `[%*] %t %e %*`, whereas `[%*] %t %e [%*]` correctly yields `title = "Mob Psycho 100"`, `episode = "01"`).

Verify candidate masks against both the episode samples AND bonus/non-episode samples (e.g., `SP`, `OP`, `ED`, `NC`, `Creditless`) as well as numeric-title edge cases.

## 3. Configuration & UI Rules

- **Strategy priority:** `strategies` are evaluated top-to-bottom; the first matching strategy wins. Always advise adding broader fallback strategies (like `[%*] %t %e [%*]`) **at the end** of `[[anime_parser.strategies]]` / `[[serial_parser.strategies]]`, after stricter patterns.
- **Extras replacement semantics:** when `[anime_parser.extras]` is explicitly defined in `config.toml`, it **replaces** the built-in default lists completely (no merging). Always copy all desired existing entries from `rules.extras` when suggesting new `directories` or `markers`.
- **Missing season in filenames:** if the pattern has no `%s` placeholder, remind the user to enter the **Season** field in Web UI (otherwise the enrichment plan cannot be built).
- **Title override:** if the user already picked a title via external lookup, remind them it overrides `%t` extracted from filenames.
- **Partial assembly:** unrecognized bonus folders (e.g., `OVA/`, `OAD/`, `PV/`) put the analysis into `«Нестыковки»` (`conflicts`) but do **not** block partial assembly (`«Применить частичную сборку»`) when the main episodes are recognized.

## 4. Concise Response Structure

Keep the answer direct and actionable:

1. **Immediate UI input:** temporary pattern, season (if not in pattern), and note on title/recalculate.
2. **Bonus / conflict outcome:** what goes into `extra`, what stays unrecognized, and whether partial assembly works right away.
3. **Optional `config.toml` snippet:** exact strategy placement (at the end) and/or full `[anime_parser.extras]` block copying existing entries from `rules.extras`.
