# Open items

## Deferred by design — do not start until the workflow is bedded in

- **Browser admin UI for `sttpack review`** (local HTTP on 127.0.0.1, HTML/JS
  embedded with //go:embed, audio + segment list, click timestamp to seek,
  pause → focus segment, diff preview + confirm, save → WriteAtomic + verify).
  The Vim path stays as `--vim`. Build against the CSV contracts in
  Triage-Sheet.md and Corrections-Sheet.md; collect edge cases from the
  current batch first.
- **Summariser prompt rule** (sharedRules: never substitute a better-known name
  or compound, never invent a title) + `PromptVersion` bump to `abstract-v10`.
  Gate on `___104` and keep v9 if not clearly better.
- **Release rebuild for portability**: whisper with `GGML_NATIVE=OFF` and
  AVX2/FMA/F16C, Go `-ldflags "-s -w"`, code signing. Test on a non-AVX2 PC.
- **Two-phase web upload** (transcripts first, abstracts later): publisher
  needs an update path, not only create. (Owner: web chat.)
- **`data\corrections.txt` as source of truth** vs the runtime copy in `dist\`
  (build step copies data → dist), or change the default path.
- **Duplicate-audio catalogue check** — `Andrew Fellows___1162`/`___1164`
  look identical; also `50/51`, `59/61`, `100/101`.

## Go module work — next

- `sttpack slim` — project `stt-pack/1` → `stt-slim/1` (`<stem>.slim.json`),
  per the agreed schema. Needed by the web chat.
- `sttpack extract --format all` — write every derived format in one call.
- `sttpack index --dir DIR --out FILE` — rebuild `transcripts.index.jsonl`
  from the packs.
- `sttpack triage --dir DIR` — port `build-triage.ps1` to Go (loops, decisions
  carry-forward, status/audio, row numbering).
- `sttpack corrections-sheet --dir DIR` — port `build-corrections-sheet.ps1`
  to Go.
